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
  let latest = null, drawing = false, wasDown = false, timer = 0, inFlight = false, again = false;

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
    inFlight = true;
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
    inFlight = false;
    // An answer asked for a look while this one was out: take it now.
    timer = setTimeout(poll, again ? 0 : EVERY);
    again = false;
  }
  // Look now rather than at the next tick, without ever running two loops:
  // a look already out is asked to go again as soon as it lands.
  const pollNow = () => { if (inFlight) { again = true; return; } clearTimeout(timer); poll(); };

  api.status("live");
  timer = setTimeout(poll, EVERY);

  // Answering, when the server was started with --answer: a box under each
  // open wait on the viewer's own user: facts. The panel is redrawn whenever
  // a snapshot lands, so what was typed is kept per fact and put back.
  const me = document.currentScript && document.currentScript.dataset.answerAs;
  const token = document.currentScript && document.currentScript.dataset.token;
  if (!me || !token || !api.onPanel) return;
  const drafts = new Map();
  // Answered here, but the snapshot saying so has not been drawn yet: show the
  // answer at once rather than a box that is about to go away.
  const sent = new Map();
  const mine = fact => fact.startsWith(me + ":");
  const el = (tag, cls, text) => { const e = document.createElement(tag); if (cls) e.className = cls; if (text) e.textContent = text; return e; };

  function settle(w, fact, a) {
    w.classList.add(a.declining ? "no" : "met");
    w.querySelector("code").textContent = (a.declining ? "✗ " : "✓ ") + fact;
    w.querySelector(".answer")?.remove();
    const said = el("div", "said" + (a.declining ? " no" : ""), (a.declining ? "you declined: " : "you answered") + (a.text ? (a.declining ? "" : ": ") + a.text : "") + (a.woke ? ` · woke ${a.woke}` : ""));
    w.appendChild(said);
  }
  api.onPanel((it, panel) => {
    if (it) for (const w of it.waits || []) if (w.met || w.declined) sent.delete(w.fact);
    if (!it) return;
    for (const w of panel.querySelectorAll(".w[data-open='1']")) {
      const fact = w.dataset.fact;
      if (!mine(fact)) continue;
      if (sent.has(fact)) { settle(w, fact, sent.get(fact)); continue; }
      const box = el("div", "answer");
      const ta = el("textarea"); ta.rows = 2; ta.placeholder = "a note, sent with a yes or a no (a no needs one)";
      const was = drafts.get(fact);
      ta.value = was ? was.text : "";
      // Focus is remembered from the box itself, not from typing: a box clicked
      // but empty must come back focused too. A redraw removes the box, which
      // fires blur; only a blur that leaves the box on the page means the
      // person moved on, so it is judged once the redraw is done.
      const keep = () => drafts.set(fact, { text: ta.value, focus: document.activeElement === ta, at: ta.selectionStart });
      ta.oninput = () => { keep(); label(); }; ta.onfocus = keep; ta.onselect = keep; ta.onkeyup = keep;
      ta.onblur = () => setTimeout(() => { if (ta.isConnected) { const d = drafts.get(fact); if (d) d.focus = false; } }, 0);
      const yes = el("button", "yes", "yes"), no = el("button", "no", "no"), msg = el("span", "msg");
      // The titles below never show on a phone, so the button itself says the
      // note goes along with a yes.
      const label = () => { yes.textContent = ta.value.trim() ? "yes, with note" : "yes"; };
      label();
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
          sent.set(fact, { declining, text, woke: (body.woken || []).length });
          // A list can show one question under several items: settle every copy.
          for (const o of panel.querySelectorAll(".w[data-open='1']")) if (o.dataset.fact === fact) settle(o, fact, sent.get(fact));
          // Going down a list, the next box below takes the focus.
          const next = [...panel.querySelectorAll(".answer textarea")].find(t => w.compareDocumentPosition(t) & Node.DOCUMENT_POSITION_FOLLOWING);
          if (next) next.focus();
          pollNow();
        } catch (e) {
          msg.className = "msg err"; msg.textContent = e.message; yes.disabled = no.disabled = false;
        }
      };
      yes.onclick = () => send(false); no.onclick = () => send(true);
      ta.onkeydown = ev => { if (ev.key === "Enter" && (ev.metaKey || ev.ctrlKey)) { ev.preventDefault(); send(false); } };
      const row = el("div", "row"); row.append(yes, no, msg);
      box.append(ta, row); w.appendChild(box);
      if (was && was.focus) { const at = was.at ?? ta.value.length; ta.focus(); ta.setSelectionRange(at, at); }
    }
  });
})();
