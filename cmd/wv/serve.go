package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mparrett/weft/internal/weave"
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
	// answerAs is set only by --answer: the person this server answers for.
	// Then, and only then, POST /answer writes the log: a yes or a no to one
	// of that person's own user: facts, as them. token, a fresh secret per
	// run that only the served page carries, is what keeps another site in
	// the same browser from posting there: the Host check cannot, since a
	// cross-site form post arrives with this server's own Host.
	answerAs, token string
	// whois is set only by --whois, for answering off loopback: tailnet login
	// to the person ("user:<handle>") a request from it answers as. Who sent a
	// request is asked of tailscaled (lookup) by its remote address, so nothing
	// the client sends names it. A login not in the map gets a read-only page.
	whois  map[string]string
	lookup func(ctx context.Context, remote string) (login string, err error)
	// host is the listener's own IP and dnsName this machine's MagicDNS name
	// (no trailing dot): the only Host values whois mode accepts.
	host, dnsName string
	mu            sync.Mutex
	known         map[string]whoisSeen
}

// whoisSeen is a cached lookup: a phone's page polls every few seconds, and
// each lookup is a process.
type whoisSeen struct {
	login string
	at    time.Time
}

const whoisFor = time.Minute

// answerer is the person a request may answer as, or "" if none.
func (s *boardServer) answerer(r *http.Request) string {
	if s.whois == nil {
		return s.answerAs
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	s.mu.Lock()
	seen, ok := s.known[ip]
	s.mu.Unlock()
	if !ok || time.Since(seen.at) > whoisFor {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		login, err := s.lookup(ctx, r.RemoteAddr)
		if err != nil {
			// Not cached: a failed lookup (tailscaled restarting) is retried next time.
			return ""
		}
		seen = whoisSeen{login: login, at: time.Now()}
		s.mu.Lock()
		s.known[ip] = seen
		s.mu.Unlock()
	}
	return s.whois[strings.ToLower(seen.login)]
}

// tailscaleWhois asks tailscaled who is at remote (ip:port).
func tailscaleWhois(ctx context.Context, remote string) (string, error) {
	out, err := exec.CommandContext(ctx, "tailscale", "whois", "--json", remote).Output()
	if err != nil {
		return "", err
	}
	var who struct {
		Node struct {
			Tags       []string `json:"Tags"`
			Addresses  []string `json:"Addresses"`
			AllowedIPs []string `json:"AllowedIPs"`
		} `json:"Node"`
		UserProfile struct {
			LoginName string `json:"LoginName"`
		} `json:"UserProfile"`
	}
	if err := json.Unmarshal(out, &who); err != nil {
		return "", err
	}
	// A tagged device is a server, not a person, whatever user it was set up by.
	if len(who.Node.Tags) > 0 || who.UserProfile.LoginName == "" {
		return "", errors.New("not a person's device")
	}
	// Identity is per device. A device that routes for others (a subnet
	// router, an exit node) passes their traffic as its own, under its
	// owner's login, so it names no one.
	own := map[string]bool{}
	for _, a := range who.Node.Addresses {
		own[a] = true
	}
	for _, a := range who.Node.AllowedIPs {
		if !own[a] {
			return "", errors.New("a device that routes for others")
		}
	}
	return who.UserProfile.LoginName, nil
}

// tailnetHost reports whether a request's Host is this machine's tailnet IP
// or its full MagicDNS name. A page on any other name that has re-pointed
// itself at this address (DNS rebinding) must not read the board, or it could
// read the token and answer as whoever's browser it runs in. That rules out
// bare machine names too: a network's search domain can resolve one to a
// name an attacker controls, and other *.ts.net names belong to other tailnets.
func tailnetHost(hostport, ip, dnsName string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if a := net.ParseIP(host); a != nil {
		return a.String() == ip
	}
	return host != "" && host == dnsName
}

// tailscaleSelf asks tailscaled for this machine's MagicDNS name.
func tailscaleSelf() (string, error) {
	out, err := exec.Command("tailscale", "status", "--json").Output()
	if err != nil {
		return "", err
	}
	var st struct {
		Self struct {
			DNSName string `json:"DNSName"`
		} `json:"Self"`
	}
	if err := json.Unmarshal(out, &st); err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSuffix(st.Self.DNSName, ".")), nil
}

// parseWhois reads --whois LOGIN=HANDLE values into login -> "user:<handle>".
func parseWhois(pairs []string) (map[string]string, error) {
	m := map[string]string{}
	for _, p := range pairs {
		login, handle, ok := strings.Cut(p, "=")
		login, handle = strings.ToLower(strings.TrimSpace(login)), strings.TrimPrefix(strings.TrimSpace(handle), "user:")
		if f := weave.ParseFact("user:" + handle + ":x"); !ok || login == "" || handle == "" || f.Kind != weave.KindUser || f.Handle != handle {
			return nil, fmt.Errorf("--whois %q: want LOGIN=HANDLE, e.g. alex@example.com=alex", p)
		}
		m[login] = "user:" + handle
	}
	return m, nil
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
	if s.whois != nil && !tailnetHost(r.Host, s.host, s.dnsName) {
		http.Error(w, "this board answers only on its tailnet names", http.StatusForbidden)
		return
	}
	if r.URL.Path == "/answer" && (s.answerAs != "" || s.whois != nil) {
		s.answer(w, r)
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
	// for board.json, and their only image is the inline favicon; nothing
	// else is allowed to load.
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self' 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; img-src data:")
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
			[]byte(`<script src="live.js" data-etag="`+tagAttr+`"`+s.answerAttrs(s.answerer(r))+`></script>`+"\n</body>"), 1)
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
func runServe(e *env, addr string, since time.Duration, answer bool, whois map[string]string) int {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(e.stderr, "wv board: %v\n", err)
		return exitUsage
	}
	tcp, _ := ln.Addr().(*net.TCPAddr)
	bs := &boardServer{e: e, since: since, loopback: tcp != nil && tcp.IP.IsLoopback()}
	if tcp != nil {
		bs.host = tcp.IP.String()
	}
	if whois != nil {
		// Off loopback, each answerer is whoever tailscaled says sent the request.
		if bs.loopback || tcp == nil || tcp.IP.IsUnspecified() {
			_ = ln.Close()
			fmt.Fprintln(e.stderr, "wv board: --whois is for answering off loopback: give --addr your tailnet IP and a port")
			return exitUsage
		}
		if _, err := exec.LookPath("tailscale"); err != nil {
			_ = ln.Close()
			fmt.Fprintln(e.stderr, "wv board: --whois needs the tailscale command, to ask who sent each answer")
			return exitUsage
		}
		name, err := tailscaleSelf()
		if err != nil {
			_ = ln.Close()
			fmt.Fprintf(e.stderr, "wv board: --whois could not ask tailscale for this machine's name: %v\n", err)
			return exitUsage
		}
		bs.dnsName, bs.whois, bs.lookup, bs.known = name, whois, tailscaleWhois, map[string]whoisSeen{}
	}
	if answer {
		// Anyone who can reach a non-loopback listener could answer as you,
		// unless --whois says who each of them is.
		if !bs.loopback && whois == nil {
			_ = ln.Close()
			fmt.Fprintln(e.stderr, "wv board: --answer serves only on a loopback address, or on your tailnet with --whois LOGIN=HANDLE")
			return exitUsage
		}
	}
	if answer && whois == nil {
		dir, _, err := resolveHome()
		if err != nil {
			_ = ln.Close()
			return fail(e, exitStore, false, err)
		}
		who, _ := resolveActor(dir)
		if !strings.HasPrefix(who, "user:") {
			_ = ln.Close()
			fmt.Fprintf(e.stderr, "wv board: --answer answers as you, and you are %s, not a person; run it as WEAVE_ACTOR=user:<you>\n", who)
			return exitUsage
		}
		bs.answerAs = who
	}
	if answer {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			_ = ln.Close()
			return fail(e, exitStore, false, err)
		}
		bs.token = hex.EncodeToString(raw[:])
	}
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

// answerAttrs hands the page what its answer buttons need, only to someone
// who may answer: whose facts they may answer, and the token.
func (s *boardServer) answerAttrs(who string) string {
	if who == "" {
		return ""
	}
	return ` data-answer-as="` + html.EscapeString(who) + `" data-token="` + s.token + `"`
}

// answer is POST /answer: {"fact", "text", "no"}, the board's form of
// `wv answer`. It answers only the server's own person's facts, as them.
func (s *boardServer) answer(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Type", "application/json")
	reply := func(code int, v any) { w.WriteHeader(code); _ = json.NewEncoder(w).Encode(v) }
	refuse := func(code int, msg string) { reply(code, map[string]string{"error": msg}) }
	if r.Method != http.MethodPost {
		h.Set("Allow", "POST")
		refuse(http.StatusMethodNotAllowed, "POST only")
		return
	}
	// The token travels in a header, so a plain cross-site form cannot send
	// it; a page that could is not this one, and the Origin says so.
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Weave-Token")), []byte(s.token)) != 1 {
		// Almost always a tab opened before the board was restarted: each run
		// makes a new token, so say what fixes it.
		refuse(http.StatusForbidden, "this page is from an earlier run of the board: reload it, then answer again")
		return
	}
	if o := r.Header.Get("Origin"); o != "" && o != "http://"+r.Host {
		refuse(http.StatusForbidden, "cross-origin answer refused")
		return
	}
	var req struct {
		Fact string `json:"fact"`
		Text string `json:"text"`
		No   bool   `json:"no"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
		refuse(http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	fact, text := strings.TrimSpace(req.Fact), strings.TrimSpace(req.Text)
	if req.No && text == "" {
		refuse(http.StatusBadRequest, "a no needs the reason: whoever asked has only that to go on")
		return
	}
	if err := weave.ValidateFact(fact); err != nil {
		refuse(http.StatusBadRequest, err.Error())
		return
	}
	who := s.answerer(r)
	if who == "" {
		refuse(http.StatusForbidden, "this board does not know who you are: answering needs a tailnet login it was given with --whois")
		return
	}
	if p := weave.ParseFact(fact); p.Kind != weave.KindUser || "user:"+p.Handle != who {
		refuse(http.StatusForbidden, fmt.Sprintf("%s is not %s's to answer", fact, who))
		return
	}
	sto, _, err := openStore()
	if err != nil {
		refuse(http.StatusInternalServerError, err.Error())
		return
	}
	now := s.e.now()
	st, before, already, err := recordAnswer(s.e, sto, fact, text, req.No, "", who, now)
	if err != nil {
		// Only what the log's rules refuse is the caller's conflict; a store
		// that cannot be written is the server's failure.
		code := http.StatusInternalServerError
		var rej *rejected
		if errors.As(err, &rej) {
			code = http.StatusConflict
		}
		refuse(code, err.Error())
		return
	}
	reply(http.StatusOK, map[string]any{"fact": fact, "written": !already, "woken": wokenJSON(st, before, now)})
}
