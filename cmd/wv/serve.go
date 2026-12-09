package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// liveScript turns the lanes page into a live one. It is a separate file, and
// only the server links it in, so the pages `wv board` writes stay files that
// load nothing and can send nothing (TestBoardTemplates).
//
//go:embed live.js
var liveScript string

// serveObserveTick is how often the server offers the GitHub adapter a look.
// observe itself skips facts looked at within the freshness window, so this
// only bounds how late a due look can be.
const serveObserveTick = 30 * time.Second

// boardServer answers the lanes page, the plain page and the snapshot, built
// fresh from the log on every request: lease expiry and time: facts change
// what is true without anything being written, so there is nothing to watch.
// No request writes the log. The adapter's looks run on their own tick
// (runServe), off the request path, so a dead network slows no request; like
// the look ahead of any wv command, a look that finds a change records it.
type boardServer struct {
	e     *env
	since time.Duration
	// loopback means the listener is on a loopback address, so only a loopback
	// Host is accepted: a web page elsewhere that rebinds its own name to
	// 127.0.0.1 must not be able to read the board.
	loopback bool
}

// snapshot builds the board and its ETag. The tag hashes the snapshot with
// "at" and "since" (at minus the window) left out, so a poll that finds nothing new is told so, and the page
// only animates when something moved.
func (s *boardServer) snapshot() (boardJSON, string, error) {
	sto, _, err := openStore()
	if err != nil {
		return boardJSON{}, "", err
	}
	st, err := s.e.foldState(sto.Fold)
	if err != nil {
		return boardJSON{}, "", err
	}
	b := buildBoard(st, s.e.now(), s.since)
	at, since := b.At, b.Since
	b.At, b.Since = "", ""
	raw, err := json.Marshal(b)
	if err != nil {
		return boardJSON{}, "", err
	}
	b.At, b.Since = at, since
	sum := sha256.Sum256(raw)
	return b, `"` + hex.EncodeToString(sum[:12]) + `"`, nil
}

func (s *boardServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.loopback && !loopbackHost(r.Host) {
		http.Error(w, "this board answers only on localhost", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "the board is read-only", http.StatusMethodNotAllowed)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	// The pages' only script is inline (plus live.js), their only request is
	// for board.json; nothing else is allowed to load.
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'")
	switch r.URL.Path {
	case "/live.js":
		h.Set("Content-Type", "text/javascript; charset=utf-8")
		_, _ = w.Write([]byte(liveScript))
		return
	case "/", "/board.json", "/plain":
	default:
		http.NotFound(w, r)
		return
	}
	b, tag, err := s.snapshot()
	if err != nil {
		http.Error(w, "wv: "+err.Error(), http.StatusInternalServerError)
		return
	}
	switch r.URL.Path {
	case "/board.json":
		h.Set("ETag", tag)
		if match := r.Header.Get("If-None-Match"); match != "" && match == tag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		h.Set("Content-Type", "application/json")
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(b)
	case "/plain":
		page, err := renderBoard(boardTemplate, b)
		if err != nil {
			http.Error(w, "wv: "+err.Error(), http.StatusInternalServerError)
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	default:
		page, err := renderBoard(lanesTemplate, b)
		if err != nil {
			http.Error(w, "wv: "+err.Error(), http.StatusInternalServerError)
			return
		}
		// The tag of the embedded snapshot rides along, so the first poll does
		// not replay what the page already shows.
		tagAttr := html.EscapeString(tag)
		page = bytes.Replace(page, []byte("</body>"),
			[]byte(`<script src="live.js" data-etag="`+tagAttr+`"></script>`+"\n</body>"), 1)
		h.Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	}
}

// loopbackHost reports whether a request's Host names this machine.
func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// runServe serves the board on addr until interrupted.
func runServe(e *env, addr string, since time.Duration) int {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(e.stderr, "wv board: %v\n", err)
		return exitUsage
	}
	tcp, _ := ln.Addr().(*net.TCPAddr)
	bs := &boardServer{e: e, since: since, loopback: tcp != nil && tcp.IP.IsLoopback()}
	// A store that cannot be read fails here, once, rather than on every poll.
	if _, _, err := bs.snapshot(); err != nil {
		_ = ln.Close()
		return fail(e, exitStore, false, err)
	}
	srv := &http.Server{
		Handler:           bs,
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		t := time.NewTicker(serveObserveTick)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				// As ahead of a command: a failed look leaves facts "not yet".
				_, _ = e.observe(false)
			}
		}
	}()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()

	host := ln.Addr().String()
	if tcp != nil && tcp.IP.IsLoopback() {
		host = fmt.Sprintf("localhost:%d", tcp.Port)
	}
	fmt.Fprintf(e.stdout, "serving the board at http://%s/ (plain: /plain, data: /board.json); Ctrl-C stops\n", host)
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fmt.Fprintf(e.stderr, "wv board: %v\n", err)
		return exitStore
	}
	return exitOK
}
