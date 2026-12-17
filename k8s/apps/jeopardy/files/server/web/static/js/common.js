// Shared by every page: the WebSocket, toasts, media and drawings.
import { html, useEffect, useRef, useState } from "/static/vendor/htm-preact.js";

/**
 * A WebSocket that reconnects forever. The server pushes the page's whole
 * view after every change, so a reconnect needs no catching up.
 *
 * onState(state, receivedAt) runs for every push; onMessage(msg) for
 * everything else (events, replies). onOpen(conn) runs on each (re)connect.
 */
export class Connection {
  constructor(path, { onState, onMessage, onOpen, onStatus }) {
    this.path = path;
    this.onState = onState;
    this.onMessage = onMessage || (() => {});
    this.onOpen = onOpen || (() => {});
    this.onStatus = onStatus || (() => {});
    this.ref = 0;
    this.pending = new Map();
    this.backoff = 250;
    this.lastHeard = 0;
    this.connect();
    // A phone that slept or changed networks often keeps a dead socket that
    // never errors; the server pings every 2s, so silence means reconnect.
    setInterval(() => {
      if (this.ws && this.ws.readyState === WebSocket.OPEN && performance.now() - this.lastHeard > 6000) {
        this.ws.close();
      }
    }, 1000);
    document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "visible" && (!this.ws || this.ws.readyState > WebSocket.OPEN)) {
        this.reconnectNow();
      }
    });
    window.addEventListener("online", () => this.reconnectNow());
  }

  connect() {
    const proto = location.protocol === "https:" ? "wss:" : "ws:";
    const ws = new WebSocket(`${proto}//${location.host}${this.path}`);
    this.ws = ws;
    this.onStatus("connecting");
    ws.onopen = () => {
      this.backoff = 250;
      this.lastHeard = performance.now();
      this.onStatus("open");
      this.onOpen(this);
    };
    ws.onmessage = (ev) => {
      const at = performance.now();
      this.lastHeard = at;
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch {
        return;
      }
      if (msg.type === "ping") {
        this.raw({ type: "pong", id: msg.id });
        return;
      }
      if (msg.type === "state") {
        this.onState(msg.state, at);
        return;
      }
      if (msg.ref && this.pending.has(msg.ref)) {
        this.pending.get(msg.ref)(msg);
        this.pending.delete(msg.ref);
      }
      this.onMessage(msg);
    };
    ws.onclose = () => {
      if (this.ws !== ws) return;
      this.onStatus("closed");
      for (const resolve of this.pending.values()) resolve({ type: "error", text: "Connection lost; try again." });
      this.pending.clear();
      clearTimeout(this.timer);
      this.timer = setTimeout(() => this.connect(), this.backoff);
      this.backoff = Math.min(this.backoff * 2, 4000);
    };
  }

  reconnectNow() {
    clearTimeout(this.timer);
    this.backoff = 250;
    if (this.ws) {
      const old = this.ws;
      this.ws = null;
      old.onclose = null;
      old.close();
    }
    this.connect();
  }

  get open() {
    return this.ws && this.ws.readyState === WebSocket.OPEN;
  }

  raw(msg) {
    if (this.open) this.ws.send(JSON.stringify(msg));
  }

  /** Sends an action; resolves with the server's reply. */
  send(msg) {
    const ref = ++this.ref;
    return new Promise((resolve) => {
      if (!this.open) {
        resolve({ type: "error", text: "Not connected; reconnecting…" });
        return;
      }
      this.pending.set(ref, resolve);
      this.ws.send(JSON.stringify({ ...msg, ref }));
      setTimeout(() => {
        if (this.pending.has(ref)) {
          this.pending.delete(ref);
          resolve({ type: "error", text: "No answer from the server; try again." });
        }
      }, 8000);
    });
  }
}

// --- Toasts --------------------------------------------------------------------

let toastListener = null;
export function toast(text, kind = "info") {
  if (toastListener) toastListener({ text, kind, id: Math.random() });
}

export function Toasts() {
  const [items, setItems] = useState([]);
  useEffect(() => {
    toastListener = (t) => {
      setItems((xs) => [...xs.slice(-2), t]);
      setTimeout(() => setItems((xs) => xs.filter((x) => x !== t)), t.kind === "error" ? 5000 : 3000);
    };
    return () => (toastListener = null);
  }, []);
  return html`<div class="toast-wrap" aria-live="polite">
    ${items.map((t) => html`<div class="toast ${t.kind}" key=${t.id}>${t.text}</div>`)}
  </div>`;
}

/** Shows an error reply as a toast; returns whether the action worked. */
export function ok(reply) {
  if (reply.type === "error") {
    toast(reply.text, "error");
    return false;
  }
  return true;
}

export function ConnBanner({ status }) {
  if (status === "open" || status === undefined) return null;
  return html`<div class="conn-banner">Reconnecting…</div>`;
}

// --- Media ------------------------------------------------------------------------

/**
 * An uploaded image, video or audio file. Video plays with sound only where
 * `sound` is set (the TV); phones get it muted with controls.
 */
export function Media({ media, sound, autoplay, onEnded, className = "", controls }) {
  if (!media) return null;
  if (media.kind === "image") {
    return html`<img class="media ${className}" src=${media.url} alt="" draggable="false" />`;
  }
  if (media.kind === "audio") {
    return html`<audio class="media ${className}" src=${media.url} controls=${controls ?? true} autoplay=${autoplay} onEnded=${onEnded}></audio>`;
  }
  return html`<video
    class="media ${className}"
    src=${media.url}
    playsinline
    preload="auto"
    muted=${!sound}
    autoplay=${autoplay}
    controls=${controls ?? !sound}
    onEnded=${onEnded}
  ></video>`;
}

// --- Drawings ---------------------------------------------------------------------

const W = 1000;
const H = 562;

/** Points are x,y pairs on a 0..1000 grid in both directions. */
export function strokePath(points) {
  let d = "";
  for (let i = 0; i < points.length; i += 2) {
    const x = (points[i] / 1000) * W;
    const y = (points[i + 1] / 1000) * H;
    d += `${i === 0 ? "M" : "L"}${x.toFixed(1)} ${y.toFixed(1)}`;
  }
  if (points.length === 2) d += "l0.1 0";
  return d;
}

export function DrawingView({ strokes, className = "" }) {
  return html`<svg class="drawing ${className}" viewBox="0 0 ${W} ${H}" preserveAspectRatio="xMidYMid meet">
    ${(strokes || []).map(
      (s) =>
        html`<path key=${s.id} d=${strokePath(s.points)} fill="none" stroke="#fff" stroke-width="9" stroke-linecap="round" stroke-linejoin="round" />`,
    )}
  </svg>`;
}

// --- Time -------------------------------------------------------------------------

/** Turns a "ms remaining when sent" into a local deadline and ticks. */
export function useCountdown(remainingMs, receivedAt) {
  const [now, setNow] = useState(performance.now());
  const deadline = remainingMs ? receivedAt + remainingMs : 0;
  useEffect(() => {
    if (!deadline) return;
    let raf;
    const tick = () => {
      setNow(performance.now());
      if (performance.now() < deadline) raf = requestAnimationFrame(tick);
    };
    raf = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(raf);
  }, [deadline]);
  if (!deadline) return null;
  return Math.max(0, deadline - now);
}

/** Keeps the screen on while the page is visible, where supported. */
export function useWakeLock(enabled = true) {
  const lock = useRef(null);
  useEffect(() => {
    if (!enabled || !("wakeLock" in navigator)) return;
    const take = async () => {
      try {
        if (document.visibilityState === "visible") lock.current = await navigator.wakeLock.request("screen");
      } catch {
        /* low battery or not allowed */
      }
    };
    take();
    document.addEventListener("visibilitychange", take);
    return () => {
      document.removeEventListener("visibilitychange", take);
      lock.current?.release?.();
    };
  }, [enabled]);
}

export function money(n) {
  const s = Math.abs(n).toLocaleString("en-US");
  return n < 0 ? `-$${s}` : `$${s}`;
}

export function scoreClass(n) {
  return n < 0 ? "neg" : "";
}

/** Sorted copy, best first. */
export function standings(teams) {
  return [...teams].sort((a, b) => b.score - a.score);
}

export function Board({ board, onSquare, renderSquare, fillKey, revealing }) {
  if (!board) return null;
  const cols = board.categories.length || 1;
  const rows = Math.max(0, ...board.categories.map((c) => c.squares.length));
  const cells = [];
  board.categories.forEach((c, ci) => {
    cells.push(html`<div
      class="cell cat ${c.revealed ? "" : "hidden-cat"} ${revealing === ci ? "revealing" : ""}"
      style="grid-column:${ci + 1};grid-row:1"
      key=${"c" + ci}
    >
      <span>${c.revealed ? c.name : ""}</span>
    </div>`);
    c.squares.forEach((sq, qi) => {
      const delay = fillKey ? (((ci * 7 + qi * 13) % 17) / 17) * 1.2 : 0;
      cells.push(html`<div
        class="cell sq ${sq.played ? "played" : ""} ${sq.active ? "active" : ""} ${fillKey ? "filling" : ""}"
        style="grid-column:${ci + 1};grid-row:${qi + 2};--delay:${delay}s;${onSquare ? "cursor:pointer" : ""}"
        key=${sq.id + (fillKey || "")}
        onClick=${onSquare ? () => onSquare(sq, ci, qi) : undefined}
      >
        ${renderSquare ? renderSquare(sq, ci, qi) : html`<span class="value">${money(sq.value)}</span>`}
      </div>`);
    });
  });
  return html`<div class="board" style="--cols:${cols};grid-template-rows:1.15fr repeat(${rows}, 1fr)">${cells}</div>`;
}
