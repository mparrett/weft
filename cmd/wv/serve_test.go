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
	// The favicon is a data: URI, so the policy has to let data: images in
	// or the tab shows the default icon and the console a violation.
	if !strings.Contains(page.Body.String(), `<link rel="icon" href="data:image/svg+xml,`) ||
		!strings.Contains(page.Header().Get("Content-Security-Policy"), "img-src data:") {
		t.Error("the page's inline favicon and the policy's img-src are out of step")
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

// TestServeAnswer: with --answer the page carries a token, and POST /answer
// takes a yes or a no only with that token, only from the page's own origin,
// and only for the server's own person's facts.
func TestServeAnswer(t *testing.T) {
	scratch(t)
	r := newRunner(t)
	asked := r.id("Pricing page", "--wait", "user:alex:pricing")
	r.id("Cache table", "--wait", "user:alex:drop")
	r.id("Not alex's", "--wait", "user:sam:ok")
	s := serveRunner(t, r)

	if w := post(t, s, "/answer", "", `{"fact":"user:alex:pricing"}`, nil); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST without --answer: %d, want 405", w.Code)
	}
	if strings.Contains(get(t, s, "/", nil).Body.String(), "data-token") {
		t.Error("a board served without --answer carries a token")
	}

	s.answerAs, s.token = "user:alex", "t0k"
	if !strings.Contains(get(t, s, "/", nil).Body.String(), `data-answer-as="user:alex" data-token="t0k"`) {
		t.Fatal("the page does not carry who it answers for and the token")
	}
	for _, c := range []struct {
		name, token, body string
		hdr               map[string]string
		want              int
	}{
		{"no token", "", `{"fact":"user:alex:pricing"}`, nil, http.StatusForbidden},
		{"wrong token", "nope", `{"fact":"user:alex:pricing"}`, nil, http.StatusForbidden},
		{"other origin", "t0k", `{"fact":"user:alex:pricing"}`, map[string]string{"Origin": "http://evil.example"}, http.StatusForbidden},
		{"someone else's fact", "t0k", `{"fact":"user:sam:ok"}`, nil, http.StatusForbidden},
		{"not a person's fact", "t0k", `{"fact":"pr:acme/site#1:merged"}`, nil, http.StatusForbidden},
		{"no without a reason", "t0k", `{"fact":"user:alex:drop","no":true}`, nil, http.StatusBadRequest},
	} {
		if w := post(t, s, "/answer", c.token, c.body, c.hdr); w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body.String(), c.want)
		}
	}
	if it := r.item(asked); it.State != "waiting" {
		t.Fatalf("a refused answer moved %s to %s", asked, it.State)
	}

	w := post(t, s, "/answer", "t0k", `{"fact":"user:alex:pricing","text":"ship it"}`, map[string]string{"Origin": "http://localhost"})
	var got struct {
		Written bool       `json:"written"`
		Woken   []itemJSON `json:"woken"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || !got.Written || len(got.Woken) != 1 {
		t.Fatalf("yes: %d %s", w.Code, w.Body.String())
	}
	if it := r.item(asked); it.State != "doing" || it.Waits[0].Settled == nil || it.Waits[0].Settled.Answer != "ship it" {
		t.Errorf("after yes: %+v", it)
	}
	if w := post(t, s, "/answer", "t0k", `{"fact":"user:alex:drop","no":true,"text":"not yet"}`, nil); w.Code != http.StatusOK {
		t.Errorf("no: %d %s", w.Code, w.Body.String())
	}
}

func post(t *testing.T, h http.Handler, path, token, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://localhost"+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("X-Weave-Token", token)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}
