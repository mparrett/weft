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
  let latest = null, drawing = false, wasDown = false;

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
    setTimeout(poll, EVERY);
  }

  api.status("live");
  setTimeout(poll, EVERY);
})();
