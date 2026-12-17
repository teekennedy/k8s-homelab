// The contestant's phone: join, pick a team, buzz, wager and draw.
import { html, render, useEffect, useRef, useState } from "/static/vendor/htm-preact.js";
import {
  Board,
  ConnBanner,
  Connection,
  DrawingView,
  Media,
  Toasts,
  money,
  ok,
  scoreClass,
  standings,
  strokePath,
  toast,
  useCountdown,
  useWakeLock,
} from "/static/js/common.js";

const TOKEN_KEY = "jeopardy.token";

function App() {
  const [state, setState] = useState(null);
  const [stateAt, setStateAt] = useState(0);
  const [status, setStatus] = useState("connecting");
  const [welcomed, setWelcomed] = useState(false);
  const conn = useRef(null);
  // When this phone first saw each opening of the buzzers, for reaction times.
  const openSeen = useRef(new Map());

  useEffect(() => {
    conn.current = new Connection("/ws", {
      onOpen: (c) => {
        setWelcomed(false);
        c.raw({ type: "hello", token: localStorage.getItem(TOKEN_KEY) || "" });
      },
      onState: (s, at) => {
        const c = s.clue;
        if (c && c.buzzersOpen && !openSeen.current.has(c.openSeq)) {
          openSeen.current.set(c.openSeq, at);
          if (openSeen.current.size > 50) openSeen.current.delete(openSeen.current.keys().next().value);
        }
        setState(s);
        setStateAt(at);
      },
      onMessage: (m) => {
        if (m.type === "welcome") {
          if (!m.playerId) localStorage.removeItem(TOKEN_KEY);
          setWelcomed(true);
        } else if (m.type === "signedOut") {
          localStorage.removeItem(TOKEN_KEY);
          toast(m.text, "error");
        } else if (m.type === "toast") {
          toast(m.text, m.kind === "early" ? "error" : "info");
          if (m.kind === "early") navigator.vibrate?.([60, 40, 60]);
        }
      },
      onStatus: setStatus,
    });
  }, []);

  useWakeLock(true);

  let body;
  if (!state || !welcomed) {
    body = html`<div class="screen center"><p class="logo hero">Jeopardy!</p><p class="muted">Connecting…</p></div>`;
  } else if (!state.me) {
    body = html`<${Join} conn=${conn.current} title=${state.title} />`;
  } else {
    body = html`<${Game} state=${state} stateAt=${stateAt} conn=${conn.current} openSeen=${openSeen.current} />`;
  }
  return html`<${ConnBanner} status=${status} />${body}<${Toasts} />`;
}

// --- Joining ---------------------------------------------------------------------

function Join({ conn, title }) {
  const [name, setName] = useState("");
  const [taken, setTaken] = useState(null);
  const [busy, setBusy] = useState(false);

  const finish = (r) => {
    if (r.type === "token") {
      localStorage.setItem(TOKEN_KEY, r.token);
      return true;
    }
    return false;
  };
  const submit = async (e) => {
    e.preventDefault();
    setBusy(true);
    const r = await conn.send({ type: "join", name });
    setBusy(false);
    if (r.type === "nameTaken") setTaken(r.name);
    else if (!finish(r)) ok(r);
  };
  const claim = async () => {
    setBusy(true);
    const r = await conn.send({ type: "claim", name: taken });
    setBusy(false);
    if (!finish(r)) ok(r);
    setTaken(null);
  };

  return html`<div class="screen stack join">
    <p class="logo hero center">${title || "Jeopardy!"}</p>
    <form class="card stack" onSubmit=${submit}>
      <label><span>Your name</span>
        <input type="text" value=${name} onInput=${(e) => setName(e.target.value)} maxlength="24" autocomplete="nickname" autofocus required />
      </label>
      <button class="btn gold big" disabled=${busy || !name.trim()}>Join the game</button>
    </form>
    <p class="muted small center">Your phone is your buzzer. Keep this page open.</p>
    ${taken &&
    html`<div class="modal-back">
      <div class="card modal stack">
        <h2>Is that you?</h2>
        <p><b>${taken}</b> is already playing. If you started on another phone or browser, continue as ${taken} here. The other one will be signed out.</p>
        <button class="btn gold" onClick=${claim} disabled=${busy}>Yes, I'm ${taken}</button>
        <button class="btn ghost" onClick=${() => setTaken(null)}>No, pick another name</button>
      </div>
    </div>`}
  </div>`;
}

function TeamPicker({ state, conn, onDone }) {
  const [name, setName] = useState("");
  const myTeam = state.me.teamId;
  const canCreate = !state.teamsLocked && state.teams.length < state.maxTeams;
  const canSwitch = !state.teamsLocked || !myTeam;
  const join = async (id) => {
    if (ok(await conn.send({ type: "joinTeam", teamId: id }))) onDone?.();
  };
  const create = async (e) => {
    e.preventDefault();
    if (ok(await conn.send({ type: "createTeam", name }))) {
      setName("");
      onDone?.();
    }
  };
  return html`<div class="stack">
    <h2 class="board-font section-title">Pick a team</h2>
    ${state.teams.length === 0 && html`<p class="muted">No teams yet. Start one!</p>`}
    ${state.teams.map(
      (t) => html`<div class="card team-row ${t.id === myTeam ? "mine" : ""}" key=${t.id}>
        <div class="grow">
          <div class="team-name">${t.name}</div>
          <div class="small muted">${t.members.map((m) => m.name).join(", ") || "Nobody yet"}</div>
        </div>
        ${t.id === myTeam
          ? html`<span class="pill gold">Your team</span>`
          : html`<button class="btn" disabled=${!canSwitch} onClick=${() => join(t.id)}>Join</button>`}
      </div>`,
    )}
    ${canCreate
      ? html`<form class="card stack" onSubmit=${create}>
          <label><span>New team (${state.teams.length} of ${state.maxTeams})</span>
            <input type="text" value=${name} onInput=${(e) => setName(e.target.value)} maxlength="24" required />
          </label>
          <button class="btn gold" disabled=${!name.trim()}>Create team</button>
        </form>`
      : html`<p class="small muted center">
          ${state.teamsLocked ? "The presenters have locked the teams." : `All ${state.maxTeams} teams exist; join one.`}
        </p>`}
    ${onDone && myTeam && html`<button class="btn ghost" onClick=${onDone}>Back</button>`}
  </div>`;
}

// --- The game -------------------------------------------------------------------------

function Game({ state, stateAt, conn, openSeen }) {
  const [picking, setPicking] = useState(false);
  const [showScores, setShowScores] = useState(false);
  const me = state.me;
  const team = state.teams.find((t) => t.id === me.teamId);

  if (!team || picking) {
    return html`<div class="screen stack">
      <header class="topbar"><span>Hi, <b>${me.name}</b></span></header>
      <${TeamPicker} state=${state} conn=${conn} onDone=${team ? () => setPicking(false) : null} />
      <button class="btn ghost small" onClick=${() => signOut(conn)}>Not ${me.name}? Sign out</button>
    </div>`;
  }

  let main;
  if (state.clue) main = html`<${CluePanel} state=${state} stateAt=${stateAt} conn=${conn} openSeen=${openSeen} team=${team} />`;
  else if (state.screen === "final" && state.final) main = html`<${FinalPanel} state=${state} stateAt=${stateAt} conn=${conn} team=${team} />`;
  else if (state.screen === "board" && state.board) main = html`<div class="mini-board"><${Board} board=${state.board} /></div>`;
  else if (state.screen === "results") main = html`<${Results} state=${state} />`;
  else
    main = html`<div class="stack center lobby">
      <p class="logo hero">${state.title || "Jeopardy!"}</p>
      <p>You're on <b>${team.name}</b> with ${team.members.filter((m) => m.id !== me.id).map((m) => m.name).join(", ") || "nobody else yet"}.</p>
      <p class="muted">Waiting for the game to start…</p>
      ${!state.teamsLocked && html`<button class="btn" onClick=${() => setPicking(true)}>Change team</button>`}
    </div>`;

  return html`<div class="screen game">
    <header class="topbar" onClick=${() => setShowScores(!showScores)}>
      <span class="grow"><b>${me.name}</b> · ${team.name}${team.control ? " ★" : ""}</span>
      <span class="value score ${scoreClass(team.score)}">${money(team.score)}</span>
    </header>
    ${showScores && html`<${Scores} state=${state} onClose=${() => setShowScores(false)} conn=${conn} />`}
    <main class="main">${main}</main>
  </div>`;
}

async function signOut(conn) {
  if (!confirm("Sign out on this phone? You can claim your name again later.")) return;
  localStorage.removeItem(TOKEN_KEY);
  conn.raw({ type: "signOut" });
}

function Scores({ state, onClose, conn }) {
  return html`<div class="scores-sheet card stack">
    ${standings(state.teams).map(
      (t) => html`<div class="row" key=${t.id}>
        <span class="grow">${t.name}${t.control ? " ★" : ""} <span class="small muted">${t.members.map((m) => m.name).join(", ")}</span></span>
        <span class="value ${scoreClass(t.score)}">${money(t.score)}</span>
      </div>`,
    )}
    <div class="row">
      <button class="btn small ghost" onClick=${onClose}>Close</button>
      <span class="grow"></span>
      <button class="btn small ghost" onClick=${() => signOut(conn)}>Sign out</button>
    </div>
  </div>`;
}

function Results({ state }) {
  return html`<div class="stack center">
    <p class="logo hero">Final scores</p>
    ${standings(state.teams).map(
      (t, i) => html`<div class="card row" key=${t.id}>
        <span class="board-font place">${i + 1}</span>
        <span class="grow team-name">${t.name}</span>
        <span class="value big-score ${scoreClass(t.score)}">${money(t.score)}</span>
      </div>`,
    )}
  </div>`;
}

// --- Clue and buzzer -------------------------------------------------------------------

function ClueBody({ clue }) {
  return html`<div class="clue-card">
    <div class="clue-meta board-font">${clue.category} · <span class="value">${money(clue.value)}</span></div>
    ${clue.text && html`<p class="clue-font clue-text">${clue.text}</p>`}
    <${Media} media=${clue.media} />
    ${clue.example &&
    html`<div class="example">
      <div class="small muted">Example ${clue.example.index + 1} of ${clue.example.count}</div>
      ${clue.example.text && html`<p class="clue-font clue-text">${clue.example.text}</p>`}
      <${Media} media=${clue.example.media} />
    </div>`}
    ${clue.answer && html`<div class="answer"><span class="small muted">Correct response</span><p class="clue-font">${clue.answer}</p></div>`}
  </div>`;
}

function CluePanel({ state, stateAt, conn, openSeen, team }) {
  const clue = state.clue;
  if (clue.stage === "dailyDouble") {
    const mine = clue.ddTeam && clue.ddTeam.id === team.id;
    return html`<div class="stack center dd">
      <p class="logo dd-title">Daily Double!</p>
      <p class="board-font">${clue.category}</p>
      ${!clue.ddTeam && html`<p class="muted">The presenters are picking the team…</p>`}
      ${clue.ddTeam && !mine && html`<p><b>${clue.ddTeam.name}</b> is playing it.</p>`}
      ${mine && html`<${Wager} conn=${conn} type="ddWager" max=${state.ddMax} label="Your team's wager" />`}
    </div>`;
  }
  return html`<div class="clue-panel">
    <${ClueBody} clue=${clue} />
    ${clue.ddWager != null && html`<p class="center small">Daily Double for ${clue.ddTeam?.name}: <b>${money(clue.ddWager)}</b></p>`}
    <${Buzzer} state=${state} stateAt=${stateAt} conn=${conn} openSeen=${openSeen} />
  </div>`;
}

const BUZZER_TEXT = {
  noTeam: "Pick a team to play",
  idle: "Waiting for a clue",
  closed: "Wait for it…",
  open: "BUZZ!",
  answering: "Your team is answering!",
  lockedOut: "Your team is out on this one",
  otherAnswering: "",
  done: "Clue over",
  dailyDouble: "Daily Double",
};

function Buzzer({ state, stateAt, conn, openSeen }) {
  const b = state.buzzer || { state: "idle" };
  const clue = state.clue;
  const [flash, setFlash] = useState(null);
  const penaltyLeft = useCountdown(b.state === "penalty" ? b.penaltyMs : 0, stateAt);
  // The server doesn't push when a penalty runs out; the phone counts it down.
  const st = b.state === "penalty" && penaltyLeft === 0 ? (clue?.buzzersOpen ? "open" : "closed") : b.state;
  const sendable = ["open", "closed", "penalty"].includes(st);

  const press = async (e) => {
    e.preventDefault();
    if (!sendable) return;
    navigator.vibrate?.(25);
    const open = clue && clue.buzzersOpen ? clue.openSeq : -1;
    const seen = openSeen.get(open);
    const reactionMs = open >= 0 && seen != null ? performance.now() - seen : -1;
    setFlash("pressed");
    const r = await conn.send({ type: "buzz", openSeq: open, reactionMs });
    setFlash(r.result || null);
    setTimeout(() => setFlash(null), 600);
  };

  let text = BUZZER_TEXT[st] ?? "";
  if (st === "queued") text = clue.phase === "settling" ? "Buzzed in…" : `In line: #${b.position + (clue.answering ? 1 : 0)}`;
  if (st === "otherAnswering") text = `${clue.answering?.name || clue.ddTeam?.name || "Another team"} is answering`;
  if (st === "penalty") text = `Too early! ${((penaltyLeft ?? 0) / 1000).toFixed(1)}s`;

  return html`<button
    class="buzzer st-${st} ${flash ? "flash-" + flash : ""}"
    onPointerDown=${press}
    onContextMenu=${(e) => e.preventDefault()}
    aria-label="Buzzer"
  >
    <span>${text}</span>
    ${st === "closed" && html`<small>Buzzing before the lights come on locks you out briefly</small>`}
  </button>`;
}

function Wager({ conn, type, max, label, current }) {
  const [v, setV] = useState(current ?? "");
  const submit = async (e) => {
    e.preventDefault();
    const amount = parseInt(v, 10);
    if (Number.isNaN(amount)) return;
    if (ok(await conn.send({ type, amount }))) toast(`Wager set: ${money(amount)}`);
  };
  return html`<form class="card stack wager" onSubmit=${submit}>
    <label><span>${label} (up to ${money(max)})</span>
      <input type="number" inputmode="numeric" min="0" max=${max} step="1" value=${v} onInput=${(e) => setV(e.target.value)} required />
    </label>
    <div class="row">
      ${[0, Math.floor(max / 2), max].map((x) => html`<button type="button" class="btn small ghost grow" onClick=${() => setV(String(x))}>${money(x)}</button>`)}
    </div>
    <button class="btn gold">Lock in wager</button>
  </form>`;
}

// --- Final Jeopardy ---------------------------------------------------------------------

function FinalPanel({ state, stateAt, conn, team }) {
  const f = state.final;
  const mine = f.mine;
  const left = useCountdown(f.deadlineMs, stateAt);
  if (f.phase === "intro") return html`<div class="center stack"><p class="logo hero">Final Jeopardy!</p></div>`;
  return html`<div class="stack final">
    <p class="logo center final-title">Final Jeopardy!</p>
    <div class="board-font center final-cat">${f.category}</div>
    ${f.text && html`<p class="clue-font clue-text center">${f.text}</p>`}
    <${Media} media=${f.media} />
    ${left != null && html`<div class="timer"><div style="width:${(left / f.totalMs) * 100}%"></div></div>`}
    ${mine &&
    f.phase === "category" &&
    html`<${Wager} conn=${conn} type="finalWager" max=${mine.maxWager} label="${team.name}'s wager" current=${mine.wagerSet ? mine.wager : ""} />`}
    ${mine && mine.wagerSet && f.phase !== "category" && html`<p class="center">Your team wagered <b>${money(mine.wager)}</b></p>`}
    ${mine && mine.wagerSet && f.phase === "category" && html`<p class="center small muted">Locked in: ${money(mine.wager)}. Any teammate can change it until the clue.</p>`}
    ${mine && f.phase === "clue" && html`<${DrawPad} strokes=${mine.strokes} conn=${conn} />`}
    ${mine &&
    (f.phase === "locked" || f.phase === "reveal") &&
    html`<p class="center small muted">Responses are locked.</p>
      <${DrawingView} strokes=${mine.strokes} />`}
    ${mine?.outcome && html`<p class="center big ${mine.outcome === "correct" ? "good" : "bad"}">${mine.outcome === "correct" ? "Correct!" : "Not quite."}</p>`}
    ${f.answer && html`<div class="answer"><span class="small muted">Correct response</span><p class="clue-font">${f.answer}</p></div>`}
  </div>`;
}

/**
 * The team's shared drawing pad. Each finished line goes to the server, which
 * sends it to every teammate, the presenters and, at the reveal, the TV.
 */
function DrawPad({ strokes, conn }) {
  const canvas = useRef(null);
  const current = useRef(null);
  const [pending, setPending] = useState([]);

  const redraw = () => {
    const cv = canvas.current;
    if (!cv) return;
    const r = cv.getBoundingClientRect();
    const dpr = window.devicePixelRatio || 1;
    if (cv.width !== Math.round(r.width * dpr)) {
      cv.width = Math.round(r.width * dpr);
      cv.height = Math.round(r.height * dpr);
    }
    const c = cv.getContext("2d");
    c.setTransform(cv.width / 1000, 0, 0, cv.height / 562, 0, 0);
    c.clearRect(0, 0, 1000, 562);
    c.strokeStyle = "#fff";
    c.lineWidth = 9;
    c.lineCap = "round";
    c.lineJoin = "round";
    const all = [...strokes.map((s) => s.points), ...pending, ...(current.current ? [current.current] : [])];
    for (const pts of all) c.stroke(new Path2D(strokePath(pts)));
  };
  useEffect(redraw);
  useEffect(() => {
    window.addEventListener("resize", redraw);
    return () => window.removeEventListener("resize", redraw);
  });

  const point = (e) => {
    const r = canvas.current.getBoundingClientRect();
    const x = Math.round(((e.clientX - r.left) / r.width) * 1000);
    const y = Math.round(((e.clientY - r.top) / r.height) * 1000);
    return [Math.max(0, Math.min(1000, x)), Math.max(0, Math.min(1000, y))];
  };
  const down = (e) => {
    e.preventDefault();
    canvas.current.setPointerCapture(e.pointerId);
    current.current = point(e);
    redraw();
  };
  const move = (e) => {
    if (!current.current) return;
    const pts = current.current;
    const coalesced = e.getCoalescedEvents?.() || [];
    for (const ev of coalesced.length ? coalesced : [e]) {
      const [x, y] = point(ev);
      const lx = pts[pts.length - 2];
      const ly = pts[pts.length - 1];
      if (Math.abs(x - lx) + Math.abs(y - ly) >= 4 && pts.length < 4000) pts.push(x, y);
    }
    redraw();
  };
  const up = async () => {
    const pts = current.current;
    current.current = null;
    if (!pts) return;
    setPending((p) => [...p, pts]);
    const r = await conn.send({ type: "stroke", points: pts });
    setPending((p) => p.filter((x) => x !== pts));
    ok(r);
  };

  return html`<div class="stack">
    <canvas class="drawing" ref=${canvas} onPointerDown=${down} onPointerMove=${move} onPointerUp=${up} onPointerCancel=${up}></canvas>
    <div class="row">
      <button class="btn small grow" onClick=${async () => ok(await conn.send({ type: "undoStroke" }))}>Undo my last line</button>
      <button class="btn small red" onClick=${async () => confirm("Erase your team's whole response?") && ok(await conn.send({ type: "clearDrawing" }))}>
        Clear
      </button>
    </div>
    <p class="small muted center">Write your response. Your whole team shares this pad.</p>
  </div>`;
}

render(html`<${App} />`, document.getElementById("app"));
