// Live mode for the lanes page, linked in only by `wv board --serve`.
//
// Polls board.json and hands each new snapshot to the page, which animates
// from what it shows to it. The server answers 304 when nothing moved, so a
// quiet board costs one small request per poll. If several snapshots arrive
// while one is still animating, only the newest is drawn next.
(() => {
  const api = window.weaveLanes;
  if (!api) return;
  const EVERY = 2000;
  let etag = document.currentScript && document.currentScript.dataset.etag || null;
  let latest = null, drawing = false, wasDown = false, timer = 0;

  async function drain() {
    if (drawing) return;
    drawing = true;
    try {
      while (latest) { const next = latest; latest = null; await api.advance(next); }
    } finally {
      drawing = false;
    }
  }

  async function poll() {
    try {
      const r = await fetch("board.json", { cache: "no-store", headers: etag ? { "If-None-Match": etag } : {} });
      if (r.status === 200) {
        etag = r.headers.get("ETag");
        latest = await r.json();
        drain();
      } else if (r.status !== 304) {
        throw new Error("HTTP " + r.status);
      }
      api.status(wasDown ? "live · reconnected" : "live");
      wasDown = false;
    } catch (_) {
      wasDown = true;
      api.status("live · the server is not answering; retrying");
    }
    timer = setTimeout(poll, EVERY);
  }
  // Look now rather than at the next tick, without starting a second loop.
  const pollNow = () => { clearTimeout(timer); poll(); };

  api.status("live");
  timer = setTimeout(poll, EVERY);

  // Answering, when the server was started with --answer: a box under each
  // open wait on the viewer's own user: facts. The panel is redrawn whenever
  // a snapshot lands, so what was typed is kept per fact and put back.
  const me = document.currentScript && document.currentScript.dataset.answerAs;
  const token = document.currentScript && document.currentScript.dataset.token;
  if (!me || !token || !api.onPanel) return;
  const drafts = new Map();
  const mine = fact => fact.startsWith(me + ":");
  const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text) e.textContent = text; return e; };

  api.onPanel((it, panel) => {
    if (!it) return;
    for (const w of panel.querySelectorAll(".w[data-open='1']")) {
      const fact = w.dataset.fact;
      if (!mine(fact)) continue;
      const box = el("div", "answer");
      const ta = el("textarea"); ta.rows = 2; ta.placeholder = "your answer (a no needs one)";
      const was = drafts.get(fact);
      ta.value = was ? was.text : "";
      ta.oninput = () => drafts.set(fact, { text: ta.value, focus: true });
      ta.onblur = () => { const d = drafts.get(fact); if (d) d.focus = false; };
      const yes = el("button", "yes", "yes"), no = el("button", "no", "no"), msg = el("span", "msg");
      yes.title = "the fact becomes true; what you typed goes to whoever asked (⌘↩)";
      no.title = "decline: the fact stays not true, and the item goes back to its owner with your reason";
      const send = async declining => {
        const text = ta.value.trim();
        if (declining && !text) { msg.className = "msg err"; msg.textContent = "say why not: it is all they have to go on"; ta.focus(); return; }
        yes.disabled = no.disabled = true; msg.className = "msg"; msg.textContent = "sending…";
        try {
          const r = await fetch("answer", { method: "POST", headers: { "Content-Type": "application/json", "X-Weave-Token": token },
                                           body: JSON.stringify({ fact, text, no: declining }) });
          const body = await r.json().catch(() => ({}));
          if (!r.ok) throw new Error(body.error || "HTTP " + r.status);
          drafts.delete(fact);
          const n = (body.woken || []).length;
          msg.textContent = (declining ? "declined" : body.written ? "answered" : "already true") + (n ? ` · woke ${n}` : "");
          pollNow();
        } catch (e) {
          msg.className = "msg err"; msg.textContent = e.message; yes.disabled = no.disabled = false;
        }
      };
      yes.onclick = () => send(false); no.onclick = () => send(true);
      ta.onkeydown = ev => { if (ev.key === "Enter" && (ev.metaKey || ev.ctrlKey)) { ev.preventDefault(); send(false); } };
      const row = el("div", "row"); row.append(yes, no, msg);
      box.append(ta, row); w.appendChild(box);
      if (was && was.focus) { ta.focus(); ta.setSelectionRange(ta.value.length, ta.value.length); }
    }
  });
})();
