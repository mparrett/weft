package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

// serveRunner puts a board server in front of the runner's store and clock.
func serveRunner(t *testing.T, r *runner) *boardServer {
	t.Helper()
	e := &env{stdout: io.Discard, stderr: io.Discard, now: func() time.Time { return r.now() }}
	return &boardServer{e: e, since: defaultBoardSince, loopback: true}
}

func get(t *testing.T, h http.Handler, path string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "http://localhost"+path, nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// The served lanes page links live.js and carries the tag of the snapshot it
// embeds; board.json answers 304 for that tag until something moves.
func TestServeBoard(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	r.id("Pricing page", "--wait", "user:alex:pricing")
	s := serveRunner(t, r)

	page := get(t, s, "/", nil)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "<title>weave lanes</title>") {
		t.Fatalf("/: %d, not the lanes page", page.Code)
	}
	m := regexp.MustCompile(`<script src="live.js" data-etag="&#34;([0-9a-f]+)&#34;"></script>`).FindStringSubmatch(page.Body.String())
	if m == nil {
		t.Fatal("the served page does not link live.js with its snapshot's tag")
	}
	tag := `"` + m[1] + `"`
	if strings.Contains(page.Body.String(), boardMarker) {
		t.Error("the served page still has the marker")
	}

	if w := get(t, s, "/board.json", map[string]string{"If-None-Match": tag}); w.Code != http.StatusNotModified {
		t.Errorf("unchanged board: %d, want 304", w.Code)
	}

	r.id("Release notes", "--wait", "user:alex:pricing")
	w := get(t, s, "/board.json", map[string]string{"If-None-Match": tag})
	if w.Code != http.StatusOK || w.Header().Get("ETag") == tag {
		t.Fatalf("after a write: %d, tag %s", w.Code, w.Header().Get("ETag"))
	}
	var b boardJSON
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || len(b.Lanes) != 1 || len(b.Lanes[0].Items) != 2 {
		t.Errorf("board.json: %v %+v", err, b.Lanes)
	}

	if w := get(t, s, "/plain", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<title>weave board</title>") {
		t.Errorf("/plain: %d", w.Code)
	}
	if w := get(t, s, "/live.js", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `fetch("board.json"`) {
		t.Errorf("/live.js: %d", w.Code)
	}
	if w := get(t, s, "/nope", nil); w.Code != http.StatusNotFound {
		t.Errorf("/nope: %d", w.Code)
	}
}

// A lease running out changes the board with nothing written, so the tag
// must follow the clock and not only the log.
func TestServeBoardFollowsTheClock(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	id := r.id("Update docs")
	r.ok("take", id, "--ttl", "10m")
	s := serveRunner(t, r)
	before := get(t, s, "/board.json", nil).Header().Get("ETag")

	r.at(time.Hour)
	w := get(t, s, "/board.json", map[string]string{"If-None-Match": before})
	if w.Code != http.StatusOK {
		t.Fatalf("after the lease ran out: %d, want 200", w.Code)
	}
	var b boardJSON
	_ = json.Unmarshal(w.Body.Bytes(), &b)
	if len(b.Ready) != 1 || len(b.Doing) != 0 {
		t.Errorf("ready %d, doing %d; want the lapsed item ready", len(b.Ready), len(b.Doing))
	}
}

// Read-only, and on loopback only to a loopback Host: a page elsewhere that
// rebinds its name to 127.0.0.1 gets nothing.
func TestServeBoardRefuses(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	s := serveRunner(t, r)

	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "http://localhost/board.json", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
	for host, want := range map[string]int{
		"evil.example":    http.StatusForbidden,
		"evil.example:80": http.StatusForbidden,
		"localhost:4207":  http.StatusOK,
		"dev07.localhost": http.StatusOK,
		"127.0.0.1:4207":  http.StatusOK,
		"[::1]:4207":      http.StatusOK,
	} {
		req := httptest.NewRequest(http.MethodGet, "/board.json", nil)
		req.Host = host
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("Host %s: %d, want %d", host, w.Code, want)
		}
	}
	if code, _, _ := r.run("board", "--serve", "--json"); code != exitUsage {
		t.Errorf("--serve --json: %d", code)
	}
	if code, _, _ := r.run("board", "--addr", "127.0.0.1:1"); code != exitUsage {
		t.Errorf("--addr without --serve: %d", code)
	}
}
