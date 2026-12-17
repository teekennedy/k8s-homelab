// The TV: the board, the clue on screen, the scores, and all the sound.
import { html, render, useEffect, useRef, useState } from "/static/vendor/htm-preact.js";
import { Board, ConnBanner, Connection, DrawingView, Media, money, scoreClass, standings, useCountdown } from "/static/js/common.js";
import { audioReady, play, stopAll, unlockAudio } from "/static/js/sounds.js";

function App() {
  const [state, setState] = useState(null);
  const [stateAt, setStateAt] = useState(0);
  const [status, setStatus] = useState("connecting");
  const [started, setStarted] = useState(false);
  const [fillKey, setFillKey] = useState(null);
  const latest = useRef(null);

  useEffect(() => {
    new Connection("/ws?role=tv", {
      onState: (s, at) => {
        latest.current = s;
        setState(s);
        setStateAt(at);
      },
      onMessage: (m) => {
        if (m.type === "sound") {
          if (m.sound === "think" || m.sound === "dailyDouble") stopAll();
          play(m.sound, latest.current?.sounds || {});
          if (m.sound === "boardFill") {
            const k = String(Date.now());
            setFillKey(k);
            setTimeout(() => setFillKey((x) => (x === k ? null : x)), 1800);
          }
        } else if (m.type === "reloadTV") {
          location.reload();
        }
      },
      onStatus: setStatus,
    });
  }, []);

  const start = async () => {
    await unlockAudio();
    document.documentElement.requestFullscreen?.().catch(() => {});
    setStarted(true);
  };

  if (!started || !audioReady()) {
    return html`<div class="start" onClick=${start}>
      <p class="logo hero">${state?.title || "Jeopardy!"}</p>
      <button class="btn gold big">Start the TV</button>
      <p class="muted">Turns on the sound and goes full screen.</p>
    </div>`;
  }
  if (!state) return html`<${ConnBanner} status=${status} /><div class="start"><p class="muted">Connecting…</p></div>`;

  let main;
  let showScores = true;
  if (state.clue) main = html`<${ClueScreen} state=${state} stateAt=${stateAt} />`;
  else if (state.screen === "board" && state.board) main = html`<${BoardScreen} state=${state} fillKey=${fillKey} />`;
  else if (state.screen === "final" && state.final) main = html`<${FinalScreen} state=${state} stateAt=${stateAt} />`;
  else if (state.screen === "results") {
    main = html`<${Results} state=${state} />`;
    showScores = false;
  } else {
    main = html`<${Lobby} state=${state} />`;
    showScores = false;
  }
  return html`<${ConnBanner} status=${status} />
    <div class="tv">
      <main class="tv-main">${main}</main>
      ${showScores && html`<${ScoreBar} state=${state} />`}
    </div>`;
}

function Lobby({ state }) {
  return html`<div class="lobby">
    <p class="logo title">${state.title || "Jeopardy!"}</p>
    <div class="join card">
      <img src="/join-qr.svg" alt="" class="qr" />
      <div>
        <p class="board-font join-head">Join on your phone</p>
        <p class="join-url">${location.host}</p>
        <p class="muted">Connect to the Wi-Fi first. Your phone is your buzzer.</p>
      </div>
    </div>
    <div class="lobby-teams">
      ${state.teams.map(
        (t) => html`<div class="card lobby-team" key=${t.id}>
          <div class="board-font lobby-team-name">${t.name}</div>
          ${t.members.map((m) => html`<div key=${m.id}><span class="dot ${m.online ? "on" : ""}"></span> ${m.name}</div>`)}
        </div>`,
      )}
    </div>
  </div>`;
}

function BoardScreen({ state, fillKey }) {
  // Animate a category the moment it is revealed.
  const prev = useRef(null);
  const [revealing, setRevealing] = useState(null);
  useEffect(() => {
    const now = state.board.categories.map((c) => c.revealed);
    const before = prev.current;
    if (before && before.length === now.length) {
      const i = now.findIndex((r, j) => r && !before[j]);
      if (i >= 0) {
        setRevealing(i);
        setTimeout(() => setRevealing(null), 700);
      }
    }
    prev.current = now;
  }, [state.board]);
  return html`<div class="tv-board"><${Board} board=${state.board} fillKey=${fillKey} revealing=${revealing} /></div>`;
}

function textSize(text) {
  const n = (text || "").length;
  if (n > 160) return "s";
  if (n > 90) return "m";
  return "l";
}

function ClueScreen({ state, stateAt }) {
  const c = state.clue;
  const [introDone, setIntroDone] = useState(false);
  useEffect(() => setIntroDone(false), [c.id]);
  const left = useCountdown(c.deadlineMs, stateAt);

  if (c.stage === "dailyDouble") {
    if (c.intro && !introDone) {
      return html`<div class="dd-intro"><${Media} media=${c.intro} sound autoplay controls=${false} onEnded=${() => setIntroDone(true)} /></div>`;
    }
    return html`<div class="dd-splash">
      <p class="logo dd-word">Daily<br />Double</p>
      <p class="board-font dd-cat">${c.category}</p>
      ${c.ddTeam && html`<p class="dd-team">${c.ddTeam.name}</p>`}
    </div>`;
  }

  const ex = c.example;
  const mainText = ex ? ex.text : c.text;
  return html`<div class="clue-screen phase-${c.phase} ${c.phase === "open" ? "lit" : ""}">
    <div class="clue-head board-font">
      <span>${c.category}</span>
      <span class="value">${c.ddWager != null ? `Daily Double · ${money(c.ddWager)}` : money(c.value)}</span>
    </div>
    ${ex && c.text && html`<p class="clue-font prompt">${c.text}</p>`}
    <div class="clue-body">
      ${!ex && c.media && html`<${Media} media=${c.media} sound autoplay className="clue-media" />`}
      ${ex && ex.media && html`<${Media} media=${ex.media} sound autoplay className="clue-media" key=${ex.index} />`}
      ${mainText && html`<p class="clue-font clue-text size-${textSize(mainText)} ${(ex ? ex.media : c.media) ? "with-media" : ""}">${mainText}</p>`}
    </div>
    ${ex && html`<div class="example-count">Example ${ex.index + 1} of ${ex.count}</div>`}
    ${left != null && c.windowMs > 0 && html`<div class="timer"><div style="width:${(left / c.windowMs) * 100}%"></div></div>`}
    <div class="clue-foot">
      ${c.answering && html`<div class="answering"><span class="board-font">${c.answering.name}</span></div>`}
      ${c.phase === "settling" && html`<div class="answering settling board-font">…</div>`}
      ${c.timedOut && !c.answering && html`<div class="board-font timesup">Time's up</div>`}
      ${c.queue.length > 0 && html`<div class="queue">Next: ${c.queue.map((t) => t.name).join(" · ")}</div>`}
      ${c.judgments.length > 0 &&
      html`<div class="judged">
        ${c.judgments.map((j) => html`<span class="pill ${j.outcome === "correct" ? "green" : "red"}">${j.outcome === "correct" ? "✓" : "✗"} ${j.team.name}</span>`)}
      </div>`}
      ${c.answer && html`<div class="tv-answer clue-font">${c.answer}</div>`}
    </div>
  </div>`;
}

function FinalScreen({ state, stateAt }) {
  const f = state.final;
  const left = useCountdown(f.deadlineMs, stateAt);
  if (f.phase === "intro") return html`<div class="dd-splash"><p class="logo dd-word">Final<br />Jeopardy!</p></div>`;
  if (f.phase === "category") {
    return html`<div class="dd-splash">
      <p class="logo final-small">Final Jeopardy!</p>
      <p class="board-font final-cat">${f.category}</p>
      <p class="muted">Teams: lock in your wagers. ${f.teams.filter((t) => t.wagerSet).length} of ${f.teams.length} in.</p>
    </div>`;
  }
  if (f.phase === "reveal" && f.showing) {
    const s = f.showing;
    return html`<div class="final-reveal">
      <div class="board-font final-team">${s.team.name}</div>
      <${DrawingView} strokes=${s.strokes} className="final-drawing" />
      ${s.outcome &&
      html`<div class="final-result ${s.outcome}">
        <span class="board-font">${s.outcome === "correct" ? "Correct" : "Incorrect"}</span>
        <span class="value">${s.outcome === "correct" ? "+" : "−"}${money(s.wager)}</span>
      </div>`}
      ${f.answer && html`<div class="tv-answer clue-font">${f.answer}</div>`}
    </div>`;
  }
  return html`<div class="clue-screen">
    <div class="clue-head board-font"><span>${f.category}</span><span>Final Jeopardy!</span></div>
    <div class="clue-body">
      ${f.media && html`<${Media} media=${f.media} sound autoplay className="clue-media" />`}
      <p class="clue-font clue-text size-${textSize(f.text)}">${f.text}</p>
    </div>
    ${left != null && html`<div class="timer final-timer"><div style="width:${(left / f.totalMs) * 100}%"></div></div>`}
    <div class="clue-foot">
      ${f.phase !== "clue" && html`<div class="board-font timesup">Responses locked</div>`}
      ${f.answer && html`<div class="tv-answer clue-font">${f.answer}</div>`}
    </div>
  </div>`;
}

function Results({ state }) {
  const rows = standings(state.teams);
  return html`<div class="results">
    <p class="logo title">Final scores</p>
    ${rows.map(
      (t, i) => html`<div class="result-row ${i === 0 ? "winner" : ""}" key=${t.id}>
        <span class="board-font place">${i + 1}</span>
        <span class="board-font grow">${t.name}</span>
        <span class="value ${scoreClass(t.score)}">${money(t.score)}</span>
      </div>`,
    )}
  </div>`;
}

function ScoreBar({ state }) {
  const answering = state.clue?.answering?.id;
  return html`<footer class="scorebar" style="--n:${Math.max(state.teams.length, 1)}">
    ${state.teams.map(
      (t) => html`<div class="podium ${answering === t.id ? "on" : ""}" key=${t.id}>
        <div class="value podium-score ${scoreClass(t.score)}">${money(t.score)}</div>
        <div class="podium-name board-font">${t.name}${t.control ? " ★" : ""}</div>
      </div>`,
    )}
  </footer>`;
}

render(html`<${App} />`, document.getElementById("app"));
