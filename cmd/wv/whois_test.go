package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// whoisRunner serves the runner's store as `--answer --whois` on a tailnet
// address would, with tailscaled replaced by a table of remote IP -> login.
func whoisRunner(t *testing.T, r *runner, logins map[string]string) *boardServer {
	t.Helper()
	s := serveRunner(t, r)
	s.loopback, s.host, s.dnsName, s.token = false, "100.64.0.1", "box.tail1234.ts.net", "t0k"
	s.whois = map[string]string{"alex@example.com": "user:alex", "sam@example.com": "user:sam"}
	s.known = map[string]whoisSeen{}
	s.lookup = func(_ context.Context, remote string) (string, error) {
		ip, _, _ := strings.Cut(remote, ":")
		if l, ok := logins[ip]; ok {
			return l, nil
		}
		return "", errors.New("no such peer")
	}
	return s
}

func from(remote, host string, req *http.Request) *http.Request {
	req.RemoteAddr, req.Host = remote, host
	return req
}

// TestServeAnswerByWhois: off loopback, each request answers as the person
// tailscaled names for its address, only for that person's own facts; a
// login the board was not given, or no answer from tailscaled, is read-only.
func TestServeAnswerByWhois(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	alexs := r.id("Pricing page", "--wait", "user:alex:pricing")
	sams := r.id("Cache table", "--wait", "user:sam:drop")
	s := whoisRunner(t, r, map[string]string{
		"100.64.0.2": "Alex@Example.com", // logins match whatever their case
		"100.64.0.3": "sam@example.com",
		"100.64.0.4": "stranger@example.com",
	})
	page := func(remote string) string {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, from(remote, "100.64.0.1:4223", httptest.NewRequest(http.MethodGet, "/", nil)))
		return w.Body.String()
	}
	answer := func(remote, body string) *httptest.ResponseRecorder {
		req := from(remote, "box.tail1234.ts.net", httptest.NewRequest(http.MethodPost, "/answer", strings.NewReader(body)))
		req.Header.Set("X-Weave-Token", "t0k")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}

	if !strings.Contains(page("100.64.0.2:5000"), `data-answer-as="user:alex" data-token="t0k"`) {
		t.Error("alex's page does not answer as alex")
	}
	for _, remote := range []string{"100.64.0.4:5000", "100.64.0.9:5000"} {
		if strings.Contains(page(remote), "data-token") {
			t.Errorf("%s: a page for someone the board does not know carries the token", remote)
		}
		if w := answer(remote, `{"fact":"user:alex:pricing"}`); w.Code != http.StatusForbidden {
			t.Errorf("%s answering: %d, want 403", remote, w.Code)
		}
	}
	if w := answer("100.64.0.2:5000", `{"fact":"user:sam:drop"}`); w.Code != http.StatusForbidden {
		t.Errorf("alex answering sam's fact: %d, want 403", w.Code)
	}
	if w := answer("100.64.0.3:5001", `{"fact":"user:sam:drop","no":true,"text":"not yet"}`); w.Code != http.StatusOK {
		t.Fatalf("sam declining: %d %s", w.Code, w.Body.String())
	}
	if w := answer("100.64.0.2:5002", `{"fact":"user:alex:pricing","text":"ship it"}`); w.Code != http.StatusOK {
		t.Fatalf("alex answering: %d %s", w.Code, w.Body.String())
	}
	if it := r.item(alexs); it.Waits[0].Settled == nil || it.Waits[0].Settled.By != "user:alex" {
		t.Errorf("alex's answer: %+v", it.Waits[0])
	}
	if it := r.item(sams); it.Waits[0].Declined == nil {
		t.Errorf("sam's decline: %+v", it.Waits[0])
	}
}

// Off loopback the board answers only on its tailnet IP and its own full
// MagicDNS name, so a page on another name rebound to this address cannot
// read the token: not a bare name (a search domain can resolve it elsewhere),
// and not another tailnet's *.ts.net name.
func TestWhoisHost(t *testing.T) {
	for host, want := range map[string]bool{
		"100.64.0.1":                true,
		"100.64.0.1:4223":           true,
		"box.tail1234.ts.net":       true,
		"BOX.tail1234.ts.net.:4223": true,
		"box":                       false,
		"wpad:4223":                 false,
		"other.tail9999.ts.net":     false,
		"100.64.0.2":                false,
		"evil.example":              false,
		"":                          false,
	} {
		if got := tailnetHost(host, "100.64.0.1", "box.tail1234.ts.net"); got != want {
			t.Errorf("tailnetHost(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestParseWhois(t *testing.T) {
	m, err := parseWhois([]string{"Alex@Example.com=alex", " sam@example.com = user:sam "})
	if err != nil || m["alex@example.com"] != "user:alex" || m["sam@example.com"] != "user:sam" {
		t.Errorf("parseWhois: %v %v", m, err)
	}
	for _, bad := range []string{"alex", "=alex", "alex@example.com=", "alex@example.com=a:b"} {
		if _, err := parseWhois([]string{bad}); err == nil {
			t.Errorf("parseWhois(%q) took it", bad)
		}
	}
	scratch(t)
	r := newRunner(t)
	for _, args := range [][]string{
		{"board", "--serve", "--whois", "a@b.c=a"},                                      // no --answer
		{"board", "--serve", "--answer", "--whois", "nonsense"},                         // no handle
		{"board", "--serve", "--answer", "--whois", "a@b.c=a", "--addr", "127.0.0.1:0"}, // loopback
	} {
		if code, _, _ := r.run(args...); code != exitUsage {
			t.Errorf("%v: %d, want usage", args, code)
		}
	}
}

// tailscaleWhois reads the login out of `tailscale whois --json`, and refuses
// a tagged device (a server, not a person) and a device that routes for
// others (their traffic arrives as its own).
func TestTailscaleWhois(t *testing.T) {
	dir := t.TempDir()
	fake := `#!/bin/sh
case "$3" in
  100.64.0.2:*) echo '{"Node":{"Tags":null,"Addresses":["100.64.0.2/32"],"AllowedIPs":["100.64.0.2/32"]},"UserProfile":{"LoginName":"alex@example.com"}}' ;;
  100.64.0.5:*) echo '{"Node":{"Tags":["tag:server"]},"UserProfile":{"LoginName":"tagged-devices"}}' ;;
  100.64.0.6:*) echo '{"Node":{"Addresses":["100.64.0.6/32"],"AllowedIPs":["100.64.0.6/32","192.168.1.0/24"]},"UserProfile":{"LoginName":"alex@example.com"}}' ;;
  *) echo 'no such peer' >&2; exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "tailscale"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if login, err := tailscaleWhois(context.Background(), "100.64.0.2:5000"); err != nil || login != "alex@example.com" {
		t.Errorf("a person: %q %v", login, err)
	}
	// a tagged server, a subnet router owned by alex, and no peer at all
	for _, remote := range []string{"100.64.0.5:5000", "100.64.0.6:5000", "100.64.0.9:5000"} {
		if login, err := tailscaleWhois(context.Background(), remote); err == nil {
			t.Errorf("%s: %q, want an error", remote, login)
		}
	}
}
