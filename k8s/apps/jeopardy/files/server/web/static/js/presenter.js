// The presenters' console. Every presenter signed in sees and controls the
// same game; actions name what they act on, so a second presenter's late
// click on the same thing is refused instead of applied twice.
import { html, render, useEffect, useMemo, useRef, useState } from "/static/vendor/htm-preact.js";
import { ConnBanner, Connection, DrawingView, Media, Toasts, money, ok, scoreClass, toast } from "/static/js/common.js";

let conn;
const act = async (msg) => ok(await conn.send(msg));

const TABS = [
  ["game", "Game"],
  ["teams", "Teams & players"],
  ["board", "Board editor"],
  ["media", "Media & sounds"],
  ["settings", "Settings"],
  ["log", "Log"],
];

function App() {
  const [state, setState] = useState(null);
  const [status, setStatus] = useState("connecting");
  const [tab, setTab] = useState(localStorage.getItem("presenter.tab") || "game");
  useEffect(() => {
    conn = new Connection("/presenter/ws", {
      onState: (s) => setState(s),
      onMessage: (m) => m.type === "toast" && toast(m.text),
      onStatus: setStatus,
    });
  }, []);
  useEffect(() => localStorage.setItem("presenter.tab", tab), [tab]);
  if (!state) return html`<${ConnBanner} status=${status} /><p class="pad">Connecting…</p>`;

  return html`<${ConnBanner} status=${status} />
    <header class="p-header">
      <span class="logo p-logo">${state.title || "Jeopardy!"}</span>
      <nav class="tabs">
        ${TABS.map(([id, label]) => html`<button class="tab ${tab === id ? "on" : ""}" onClick=${() => setTab(id)}>${label}</button>`)}
      </nav>
      <span class="grow"></span>
      <span class="small muted">
        <span class="dot ${state.tvs > 0 ? "on" : ""}"></span> ${state.tvs} TV${state.tvs === 1 ? "" : "s"} ·
        ${state.presenters.join(", ")}
      </span>
    </header>
    <div class="pad">
      ${tab === "game" && html`<${GameTab} s=${state} />`}
      ${tab === "teams" && html`<${TeamsTab} s=${state} />`}
      ${tab === "board" && html`<${BoardEditor} s=${state} />`}
      ${tab === "media" && html`<${MediaTab} s=${state} />`}
      ${tab === "settings" && html`<${SettingsTab} s=${state} />`}
      ${tab === "log" && html`<${LogTab} s=${state} />`}
    </div>
    <${Toasts} />`;
}

const teamName = (s, id) => s.teams.find((t) => t.id === id)?.name ?? "?";

// --- Game tab --------------------------------------------------------------------------

function GameTab({ s }) {
  const round = s.rounds[s.currentRound];
  return html`<div class="game-grid">
    <section class="stack">
      <div class="card row">
        ${s.rounds.map(
          (r, i) =>
            html`<button class="btn small ${i === s.currentRound ? "gold" : ""}" disabled=${!!s.active} onClick=${() => act({ type: "setRound", round: i })}>
              ${r.name}
            </button>`,
        )}
        <span class="grow"></span>
        <span class="small muted">TV shows:</span>
        ${[
          ["lobby", "Lobby"],
          ["board", "Board"],
          ["results", "Results"],
        ].map(
          ([id, label]) =>
            html`<button class="btn small ${s.screen === id && !s.active ? "gold" : ""}" disabled=${!!s.active} onClick=${() => act({ type: "setScreen", screen: id })}>
              ${label}
            </button>`,
        )}
      </div>
      ${s.active
        ? html`<${ClueControl} s=${s} />`
        : round?.kind === "final"
          ? html`<${FinalControl} s=${s} />`
          : html`<${BoardControl} s=${s} round=${round} />`}
    </section>
    <aside class="stack">
      <${ScoresPanel} s=${s} />
      <${LedgerPanel} s=${s} />
    </aside>
  </div>`;
}

function BoardControl({ s, round }) {
  if (!round) return html`<p>No rounds; add one in the board editor.</p>`;
  const nextHidden = round.categories.findIndex((c) => !c.revealed);
  const select = (q) => {
    if (q.played && !confirm("That clue was already played. Play it again?")) return;
    act({ type: "selectClue", clueId: q.id });
  };
  return html`<div class="stack">
    <div class="row">
      <button class="btn gold" disabled=${nextHidden < 0} onClick=${() => act({ type: "revealCategory", round: s.currentRound, category: nextHidden, revealed: true })}>
        Reveal next category${nextHidden >= 0 ? `: ${round.categories[nextHidden].name}` : ""}
      </button>
      <button class="btn small ghost" onClick=${() => round.categories.forEach((c, i) => !c.revealed && act({ type: "revealCategory", round: s.currentRound, category: i, revealed: true }))}>
        Reveal all
      </button>
      <span class="grow"></span>
      <button class="btn small ghost" onClick=${() => confirm(`Unplay every clue and hide every category of ${round.name}?`) && act({ type: "resetRound", round: s.currentRound })}>
        Reset round
      </button>
    </div>
    <div class="p-board" style="--cols:${round.categories.length}">
      ${round.categories.map(
        (c, ci) => html`<div class="p-col" key=${c.id}>
          <button
            class="p-cat ${c.revealed ? "on" : ""}"
            title=${c.revealed ? "Hide on the TV" : "Reveal on the TV"}
            onClick=${() => act({ type: "revealCategory", round: s.currentRound, category: ci, revealed: !c.revealed })}
          >
            ${c.name || "(unnamed)"}
            <span class="small">${c.revealed ? "shown" : "hidden"}</span>
          </button>
          ${c.clues.map(
            (q) => html`<div class="p-sq ${q.played ? "played" : ""}" key=${q.id}>
              <button class="p-sq-btn" onClick=${() => select(q)}>
                <span class="value">${money(q.value)}</span>
                <span class="badges">
                  ${q.dailyDouble && html`<span class="pill gold">DD</span>`}
                  ${q.examples?.length > 0 && html`<span class="pill">×${q.examples.length}</span>`}
                  ${(q.mediaId || q.examples?.some((e) => e.mediaId)) && html`<span class="pill">media</span>`}
                </span>
              </button>
              ${q.played && html`<button class="unplay" title="Mark unplayed" onClick=${() => act({ type: "setPlayed", clueId: q.id, revealed: false })}>↺</button>`}
            </div>`,
          )}
        </div>`,
      )}
    </div>
    <p class="small muted">Click a category to show or hide it on the TV. Click a value to put its clue up.</p>
  </div>`;
}

function useLocalToggle(key, def) {
  const [v, setV] = useState(() => (localStorage.getItem(key) ?? String(def)) === "true");
  return [v, (x) => (localStorage.setItem(key, String(x)), setV(x))];
}

function AnswerPreview({ answer }) {
  const [shown, setShown] = useLocalToggle("presenter.showAnswer", false);
  return html`<div class="answer-preview ${shown ? "" : "covered"}" onClick=${() => setShown(!shown)}>
    <span class="small muted">Correct response, only on this screen (click to ${shown ? "hide" : "show"})</span>
    <div class="clue-font">${shown ? answer || "(none)" : "••••••••"}</div>
  </div>`;
}

const PHASE_TEXT = {
  dailyDouble: "Daily Double: pick the team and its wager",
  reading: "Read the clue, then open the buzzers",
  open: "Buzzers open",
  settling: "Buzzes coming in…",
  answering: "Answering",
  done: "Done",
};

function ClueControl({ s }) {
  const c = s.clue;
  const answering = c?.answering;
  const isDD = c?.dailyDouble;

  const reveal = () => {
    if (!c.revealed && c.phase !== "done" && s.eligible > 0) {
      const n = s.eligible;
      if (!confirm(`${n} team${n === 1 ? "" : "s"} could still answer. Reveal the correct response on the TV anyway?`)) return;
    }
    act({ type: "reveal", revealed: !c.revealed });
  };
  const judge = (outcome) => answering && act({ type: "judge", clueId: c.id, teamId: answering.id, outcome });

  useEffect(() => {
    const onKey = (e) => {
      if (!c || e.target.closest("input, textarea, select") || e.metaKey || e.ctrlKey || e.altKey) return;
      const k = e.key.toLowerCase();
      if (k === "b" && !c.buzzersOpen && !answering && c.phase === "reading" && !isDD) act({ type: "openBuzzers", clueId: c.id });
      else if (k === "c" && answering) judge("correct");
      else if (k === "w" && answering) judge("incorrect");
      else return;
      e.preventDefault();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  });

  if (!c) return null;
  return html`<div class="card stack clue-control">
    <div class="row">
      <span class="board-font cc-cat">${c.category}</span>
      <span class="value cc-value">${money(c.value)}</span>
      ${isDD && html`<span class="pill gold">Daily Double${c.ddWager != null ? ` · ${money(c.ddWager)}` : ""}</span>`}
      <span class="grow"></span>
      <span class="pill phase-${c.phase}">${PHASE_TEXT[c.phase] || c.phase}</span>
    </div>
    ${c.text && html`<p class="clue-font cc-text">${c.text}</p>`}
    <${Media} media=${c.media} />
    ${c.example &&
    html`<div class="example-nav row">
      <button class="btn small" disabled=${c.example.index === 0} onClick=${() => act({ type: "setExample", index: c.example.index - 1 })}>‹</button>
      <span>Example ${c.example.index + 1} of ${c.example.count}</span>
      <button class="btn small" disabled=${c.example.index + 1 >= c.example.count} onClick=${() => act({ type: "setExample", index: c.example.index + 1 })}>›</button>
      <span class="small muted grow">A wrong answer moves to the next example by itself.</span>
    </div>
    ${c.example.text && html`<p class="clue-font cc-text">${c.example.text}</p>`}
    <${Media} media=${c.example.media} />`}
    <${AnswerPreview} answer=${c.answer} />

    ${c.stage === "dailyDouble" && html`<${DailyDoubleControl} s=${s} />`}

    ${c.stage !== "dailyDouble" &&
    html`<div class="cc-actions stack">
      ${!answering &&
      c.phase !== "done" &&
      !isDD &&
      (c.buzzersOpen
        ? html`<button class="btn big" onClick=${() => act({ type: "closeBuzzers" })}>Close buzzers</button>`
        : html`<button class="btn gold big" onClick=${() => act({ type: "openBuzzers", clueId: c.id })}>Open buzzers <kbd>B</kbd></button>`)}
      ${c.timedOut && !answering && html`<p class="center">Time's up: nobody buzzed.</p>`}
      ${answering &&
      html`<div class="answering-box">
        <div class="board-font answering-name">${answering.name}</div>
        <div class="row">
          <button class="btn green big grow" onClick=${() => judge("correct")}>✓ Correct <kbd>C</kbd></button>
          <button class="btn red big grow" onClick=${() => judge("incorrect")}>✗ Incorrect <kbd>W</kbd></button>
        </div>
        ${!isDD && html`<button class="btn small ghost" onClick=${() => judge("pass")}>Skip this team without a penalty</button>`}
      </div>`}
      ${c.queue.length > 0 && html`<div><span class="small muted">Up next:</span> ${c.queue.map((t, i) => html`<span class="pill">${i + 1}. ${t.name}</span> `)}</div>`}
      ${c.lockedOut.length > 0 && html`<div><span class="small muted">Out:</span> ${c.lockedOut.map((t) => html`<span class="pill red">${t.name}</span> `)}</div>`}
      ${c.judgments.length > 0 &&
      html`<div class="row">
        <span class="small muted">Judged:</span>
        ${c.judgments.map((j) => html`<span class="pill ${j.outcome === "correct" ? "green" : j.outcome === "pass" ? "" : "red"}">${j.team.name} ${j.outcome}</span>`)}
        <button class="btn small amber" onClick=${() => act({ type: "undo", clueId: c.id })}>Undo last judgment</button>
      </div>`}
    </div>`}

    <div class="row cc-footer">
      <button class="btn ${c.revealed ? "" : "amber"}" onClick=${reveal}>${c.revealed ? "Hide answer on TV" : "Reveal answer on TV"}</button>
      ${!isDD && c.stage === "play" && html`<button class="btn small ghost" onClick=${() => confirm("Forget every buzz on this clue (judged teams stay out)?") && act({ type: "clearBuzzes" })}>Clear buzzes</button>`}
      <span class="grow"></span>
      <button class="btn ghost" onClick=${() => confirm("Put this clue back on the board, unplayed, and undo its scores?") && act({ type: "cancelClue" })}>Cancel clue</button>
      <button class="btn gold" onClick=${() => act({ type: "finishClue" })}>Done → board</button>
    </div>
    <${BuzzLog} s=${s} />
  </div>`;
}

function DailyDoubleControl({ s }) {
  const c = s.clue;
  const [wager, setWager] = useState("");
  return html`<div class="stack dd-control">
    <label><span>Team playing the Daily Double</span>
      <select value=${c.ddTeam?.id || ""} onChange=${(e) => act({ type: "ddTeam", teamId: e.target.value })}>
        <option value="" disabled>Pick a team</option>
        ${s.teams.map((t) => html`<option value=${t.id}>${t.name} (${money(s.scores[t.id] || 0)})</option>`)}
      </select>
    </label>
    ${c.ddTeam &&
    html`<form class="row" onSubmit=${(e) => (e.preventDefault(), act({ type: "ddWager", amount: parseInt(wager, 10) }))}>
      <label class="grow"><span>Wager, up to ${money(s.ddMax)} (their phones can also send it)</span>
        <input type="number" min="0" max=${s.ddMax} value=${wager} onInput=${(e) => setWager(e.target.value)} placeholder=${c.ddWager ?? ""} />
      </label>
      <button class="btn">Set wager</button>
    </form>`}
    <p>Wager: <b>${c.ddWager != null ? money(c.ddWager) : "not yet"}</b></p>
    <button class="btn gold big" disabled=${c.ddWager == null} onClick=${() => act({ type: "ddShow" })}>Show the clue</button>
    <div class="row">
      <button class="btn small ghost" onClick=${() => act({ type: "playSound", slot: "dailyDouble" })}>Replay sound</button>
    </div>
  </div>`;
}

function BuzzLog({ s }) {
  const [open, setOpen] = useState(false);
  if (!s.buzzLog.length) return null;
  return html`<details open=${open} onToggle=${(e) => setOpen(e.target.open)}>
    <summary class="small muted">Buzz log (${s.buzzLog.length})</summary>
    <table class="table small">
      <thead><tr><th>Player</th><th>Team</th><th>Arrived</th><th>Reaction</th><th>Ranked</th><th></th></tr></thead>
      <tbody>
        ${s.buzzLog.map(
          (b) => html`<tr>
            <td>${b.player}</td><td>${b.team}</td>
            <td>${b.rejected ? "" : `${Math.round(b.elapsedMs)} ms`}</td>
            <td>${b.reactionMs >= 0 ? `${Math.round(b.reactionMs)} ms` : "?"}</td>
            <td>${b.rejected ? "" : `${Math.round(b.rankMs)} ms`}</td>
            <td>${b.rejected && html`<span class="pill red">${b.rejected}</span>`}</td>
          </tr>`,
        )}
      </tbody>
    </table>
  </details>`;
}

function ScoresPanel({ s }) {
  const [adj, setAdj] = useState({});
  return html`<div class="card stack">
    <h3>Scores</h3>
    ${s.teams.length === 0 && html`<p class="muted small">No teams yet.</p>`}
    ${s.teams.map((t) => {
      const v = adj[t.id] ?? "";
      const apply = (sign) => {
        const n = parseInt(v, 10);
        if (!n) return;
        act({ type: "adjustScore", teamId: t.id, amount: sign * Math.abs(n), reason: "Manual adjustment" });
        setAdj({ ...adj, [t.id]: "" });
      };
      return html`<div class="score-row" key=${t.id}>
        <div class="row">
          <button class="star ${s.controlTeam === t.id ? "on" : ""}" title="Has control of the board" onClick=${() => act({ type: "setControl", teamId: s.controlTeam === t.id ? "" : t.id })}>★</button>
          <span class="grow team-name">${t.name}</span>
          <span class="value p-score ${scoreClass(s.scores[t.id] || 0)}">${money(s.scores[t.id] || 0)}</span>
        </div>
        <div class="row">
          <input type="number" class="adj" placeholder="Amount" value=${v} onInput=${(e) => setAdj({ ...adj, [t.id]: e.target.value })} />
          <button class="btn small green" onClick=${() => apply(1)}>+</button>
          <button class="btn small red" onClick=${() => apply(-1)}>−</button>
        </div>
      </div>`;
    })}
  </div>`;
}

function LedgerPanel({ s }) {
  const entries = [...(s.ledger || [])].reverse().slice(0, 40);
  if (!entries.length) return null;
  return html`<details class="card">
    <summary>Score history</summary>
    <table class="table small">
      <tbody>
        ${entries.map(
          (e) => html`<tr key=${e.id}>
            <td>${teamName(s, e.teamId)}</td>
            <td class=${e.delta < 0 ? "neg" : ""}>${e.delta > 0 ? "+" : ""}${e.delta}</td>
            <td>${e.reason}</td>
            <td><button class="btn small ghost" title="Remove this entry" onClick=${() => confirm("Remove this score entry?") && act({ type: "deleteEntry", entryId: e.id })}>✕</button></td>
          </tr>`,
        )}
      </tbody>
    </table>
  </details>`;
}

// --- Final Jeopardy --------------------------------------------------------------------

const FINAL_PHASES = [
  ["intro", "Intro"],
  ["category", "Show category · wagers open"],
  ["clue", "Show clue · start timer"],
  ["locked", "Lock responses"],
  ["reveal", "Reveal responses"],
];

function FinalControl({ s }) {
  const f = s.final;
  const round = s.rounds[s.currentRound];
  if (!f || s.screen !== "final") {
    return html`<div class="card stack"><p>Final Jeopardy isn't on the TV.</p><button class="btn gold" onClick=${() => act({ type: "setScreen", screen: "final" })}>Start Final Jeopardy</button></div>`;
  }
  const idx = FINAL_PHASES.findIndex(([p]) => p === f.phase);
  const next = FINAL_PHASES[idx + 1];
  const prev = FINAL_PHASES[idx - 1];
  // The show reveals from the lowest score up.
  const order = [...(s.finalTeams || [])].sort((a, b) => (s.scores[a.team.id] || 0) - (s.scores[b.team.id] || 0));
  return html`<div class="stack">
    <div class="card stack">
      <div class="row">
        <span class="board-font cc-cat">${round.final?.category}</span>
        <span class="grow"></span>
        <span class="pill">${FINAL_PHASES[idx]?.[1]}</span>
      </div>
      <p class="clue-font cc-text">${round.final?.text}</p>
      <${AnswerPreview} answer=${round.final?.answer} />
      <div class="row">
        ${prev && html`<button class="btn ghost" onClick=${() => act({ type: "finalPhase", phase: prev[0] })}>← Back</button>`}
        ${next && html`<button class="btn gold big" onClick=${() => act({ type: "finalPhase", phase: next[0] })}>${next[1]}</button>`}
        <span class="grow"></span>
        <button class="btn ${f.answerRevealed ? "" : "amber"}" onClick=${() => act({ type: "finalReveal", revealed: !f.answerRevealed })}>
          ${f.answerRevealed ? "Hide answer on TV" : "Reveal answer on TV"}
        </button>
        <button class="btn" onClick=${() => act({ type: "setScreen", screen: "results" })}>Show results</button>
      </div>
    </div>
    <div class="final-grid">
      ${order.map((ft) => html`<${FinalTeamCard} s=${s} ft=${ft} f=${f} key=${ft.team.id} />`)}
    </div>
  </div>`;
}

function FinalTeamCard({ s, ft, f }) {
  const [w, setW] = useState("");
  const id = ft.team.id;
  return html`<div class="card stack ${f.showing === id ? "showing" : ""}">
    <div class="row">
      <span class="team-name grow">${ft.team.name}</span>
      <span class="value">${money(s.scores[id] || 0)}</span>
    </div>
    <div class="row small">
      <span class="grow">Wager: <b>${ft.wagerSet ? money(ft.wager) : "none yet"}</b> (max ${money(s.finalMax?.[id] ?? 0)})</span>
      <input type="number" class="adj" min="0" value=${w} onInput=${(e) => setW(e.target.value)} placeholder="Set" />
      <button class="btn small" onClick=${() => w !== "" && act({ type: "finalWager", teamId: id, amount: parseInt(w, 10) }).then(() => setW(""))}>Set</button>
    </div>
    <${DrawingView} strokes=${ft.strokes} />
    ${f.phase === "reveal" &&
    html`<div class="row">
      <button class="btn small" onClick=${() => act({ type: "finalShow", teamId: id })}>Show on TV</button>
      <button class="btn small green" onClick=${() => act({ type: "finalJudge", teamId: id, outcome: "correct" })}>✓</button>
      <button class="btn small red" onClick=${() => act({ type: "finalJudge", teamId: id, outcome: "incorrect" })}>✗</button>
      ${ft.outcome && html`<span class="pill ${ft.outcome === "correct" ? "green" : "red"}">${ft.outcome}</span>
        <button class="btn small ghost" onClick=${() => act({ type: "finalJudge", teamId: id, outcome: "" })}>Undo</button>`}
    </div>`}
  </div>`;
}

// --- Teams & players --------------------------------------------------------------------

function TeamsTab({ s }) {
  const [newTeam, setNewTeam] = useState("");
  const st = s.settings;
  const unassigned = s.players.filter((p) => !p.teamId || !s.teams.some((t) => t.id === p.teamId));
  return html`<div class="stack">
    <div class="card row">
      <label class="row"><span>Teams allowed</span>
        <input type="number" class="adj" min="1" max="24" value=${st.maxTeams} onChange=${(e) => act({ type: "setSettings", settings: { ...st, maxTeams: parseInt(e.target.value, 10) } })} />
      </label>
      <label class="row check">
        <input type="checkbox" checked=${st.teamChangesLocked} onChange=${(e) => act({ type: "setSettings", settings: { ...st, teamChangesLocked: e.target.checked } })} />
        <span>Lock teams (players can't create, leave or switch)</span>
      </label>
      <span class="grow"></span>
      <form class="row" onSubmit=${(e) => (e.preventDefault(), act({ type: "addTeam", name: newTeam }).then((x) => x && setNewTeam("")))}>
        <input type="text" placeholder="New team" value=${newTeam} onInput=${(e) => setNewTeam(e.target.value)} />
        <button class="btn">Add team</button>
      </form>
    </div>
    <div class="teams-grid">
      ${s.teams.map((t) => html`<${TeamCard} s=${s} t=${t} key=${t.id} />`)}
      <div class="card stack">
        <h3>No team</h3>
        ${unassigned.length === 0 && html`<p class="small muted">Everyone has a team.</p>`}
        ${unassigned.map((p) => html`<${PlayerRow} s=${s} p=${p} key=${p.id} />`)}
      </div>
    </div>
  </div>`;
}

function TeamCard({ s, t }) {
  const [into, setInto] = useState("");
  const [keep, setKeep] = useState(true);
  const members = s.players.filter((p) => p.teamId === t.id);
  const rename = () => {
    const n = prompt("Team name", t.name);
    if (n) act({ type: "renameTeam", teamId: t.id, name: n });
  };
  const merge = () => {
    if (!into) return;
    if (confirm(`Move everyone on ${t.name} to ${teamName(s, into)} and delete ${t.name}? ${keep ? "Its score is added." : "Its score is dropped."}`))
      act({ type: "mergeTeams", fromId: t.id, intoId: into, keep });
  };
  return html`<div class="card stack">
    <div class="row">
      <h3 class="grow">${t.name}</h3>
      <span class="value">${money(s.scores[t.id] || 0)}</span>
    </div>
    ${members.length === 0 && html`<p class="small muted">Nobody on this team.</p>`}
    ${members.map((p) => html`<${PlayerRow} s=${s} p=${p} key=${p.id} />`)}
    <details>
      <summary class="small">Team actions</summary>
      <div class="stack">
        <button class="btn small" onClick=${rename}>Rename</button>
        <div class="row">
          <select value=${into} onChange=${(e) => setInto(e.target.value)}>
            <option value="">Merge into…</option>
            ${s.teams.filter((x) => x.id !== t.id).map((x) => html`<option value=${x.id}>${x.name}</option>`)}
          </select>
          <label class="row check small"><input type="checkbox" checked=${keep} onChange=${(e) => setKeep(e.target.checked)} /> add score</label>
          <button class="btn small" disabled=${!into} onClick=${merge}>Merge</button>
        </div>
        <button class="btn small red" onClick=${() => confirm(`Delete ${t.name} and its score? Its players will have no team.`) && act({ type: "deleteTeam", teamId: t.id })}>
          Delete team
        </button>
      </div>
    </details>
  </div>`;
}

function PlayerRow({ s, p }) {
  const [open, setOpen] = useState(false);
  const rename = () => {
    const n = prompt("Player name", p.name);
    if (n) act({ type: "renamePlayer", playerId: p.id, name: n });
  };
  return html`<div class="player-row">
    <div class="row" onClick=${() => setOpen(!open)}>
      <span class="dot ${p.online ? "on" : ""}" title="${p.online} connected"></span>
      <span class="grow">${p.name}</span>
      ${p.devices > 1 && html`<span class="pill" title="Devices that can play as this player">${p.devices} devices</span>`}
      ${p.claimCount > 0 && html`<span class="pill" title="Times the name was claimed from a new device">claimed ${p.claimCount}×</span>`}
      <span class="small muted">${open ? "▴" : "▾"}</span>
    </div>
    ${open &&
    html`<div class="stack player-actions">
      <select value=${p.teamId || ""} onChange=${(e) => act({ type: "movePlayer", playerId: p.id, teamId: e.target.value })}>
        <option value="">No team</option>
        ${s.teams.map((t) => html`<option value=${t.id}>${t.name}</option>`)}
      </select>
      <select value="" onChange=${(e) => e.target.value && confirm(`${p.name} and ${s.players.find((x) => x.id === e.target.value)?.name} are the same person? ${p.name}'s devices will play as the other name.`) && act({ type: "mergePlayers", fromId: p.id, intoId: e.target.value })}>
        <option value="">Same person as…</option>
        ${s.players.filter((x) => x.id !== p.id).map((x) => html`<option value=${x.id}>${x.name}</option>`)}
      </select>
      <div class="row">
        <button class="btn small" onClick=${rename}>Rename</button>
        <button class="btn small" title="They can claim the name again" onClick=${() => confirm(`Sign out all of ${p.name}'s devices?`) && act({ type: "signOutPlayer", playerId: p.id })}>Sign out devices</button>
        <button class="btn small red" onClick=${() => confirm(`Remove ${p.name} from the game?`) && act({ type: "removePlayer", playerId: p.id })}>Remove</button>
      </div>
    </div>`}
  </div>`;
}

// --- Board editor -------------------------------------------------------------------------

const clone = (x) => JSON.parse(JSON.stringify(x));

function stripRuntime(rounds) {
  const r = clone(rounds);
  for (const round of r) for (const c of round.categories || []) {
    delete c.revealed;
    for (const q of c.clues) delete q.played;
  }
  return r;
}

const newClue = (value) => ({ id: "", value, text: "", answer: "", examples: [] });
const newCategory = (values) => ({ id: "", name: "New category", clues: values.map(newClue) });

function BoardEditor({ s }) {
  const serverDoc = useMemo(() => ({ title: s.title, rounds: stripRuntime(s.rounds) }), [s.title, s.rounds]);
  const [draft, setDraft] = useState(() => clone(serverDoc));
  const [dirty, setDirty] = useState(false);
  const [ri, setRi] = useState(0);
  // Follow the server until the first local edit.
  useEffect(() => {
    if (!dirty) setDraft(clone(serverDoc));
  }, [serverDoc]);
  const update = (fn) => {
    const d = clone(draft);
    fn(d);
    setDraft(d);
    setDirty(true);
  };
  const save = async () => {
    if (await act({ type: "setBoard", board: draft })) {
      setDirty(false);
      toast("Board saved.");
    }
  };
  const discard = () => {
    setDraft(clone(serverDoc));
    setDirty(false);
  };
  const importFile = async (e) => {
    const file = e.target.files[0];
    if (!file) return;
    const res = await fetch("/presenter/api/board", { method: "POST", body: await file.text(), headers: { "Content-Type": "application/json" } });
    const body = await res.json();
    if (!res.ok) toast(body.error, "error");
    else {
      setDirty(false);
      toast(body.droppedMedia ? `Imported; ${body.droppedMedia} missing files were dropped.` : "Imported.");
    }
    e.target.value = "";
  };
  const round = draft.rounds[ri] || draft.rounds[0];
  const addRound = (kind) =>
    update((d) => {
      if (kind === "final") d.rounds.push({ id: "", name: "Final Jeopardy!", kind: "final", final: { category: "", text: "", answer: "" } });
      else {
        const n = d.rounds.filter((r) => r.kind !== "final").length + 1;
        const values = [1, 2, 3, 4, 5].map((v) => v * 100 * n);
        const idx = d.rounds.findIndex((r) => r.kind === "final");
        const r = { id: "", name: n === 2 ? "Double Jeopardy!" : `Round ${n}`, kind: "board", categories: Array.from({ length: 6 }, () => newCategory(values)) };
        const at = idx >= 0 ? idx : d.rounds.length;
        d.rounds.splice(at, 0, r);
        setRi(at);
        return;
      }
      setRi(d.rounds.length - 1);
    });

  return html`<div class="stack editor">
    <div class="card row sticky-bar">
      <label class="row"><span>Title</span><input type="text" value=${draft.title} onInput=${(e) => update((d) => (d.title = e.target.value))} /></label>
      <span class="grow"></span>
      ${dirty && html`<span class="pill gold">Unsaved changes</span>`}
      <button class="btn ghost" disabled=${!dirty} onClick=${discard}>Discard</button>
      <button class="btn gold" disabled=${!dirty} onClick=${save}>Save board</button>
      <a class="btn small ghost" href="/presenter/api/board" download>Export</a>
      <label class="btn small ghost">Import<input type="file" accept="application/json" class="hidden" onChange=${importFile} /></label>
    </div>
    <div class="row">
      ${draft.rounds.map((r, i) => html`<button class="btn small ${i === ri ? "gold" : ""}" onClick=${() => setRi(i)}>${r.name}</button>`)}
      <button class="btn small ghost" onClick=${() => addRound("board")}>+ Board round</button>
      ${!draft.rounds.some((r) => r.kind === "final") && html`<button class="btn small ghost" onClick=${() => addRound("final")}>+ Final</button>`}
    </div>
    ${round &&
    html`<div class="card stack">
      <div class="row">
        <label class="grow"><span>Round name</span><input type="text" value=${round.name} onInput=${(e) => update((d) => (d.rounds[ri].name = e.target.value))} /></label>
        <button class="btn small red" disabled=${draft.rounds.length < 2} onClick=${() => confirm(`Delete ${round.name}?`) && (update((d) => d.rounds.splice(ri, 1)), setRi(0))}>
          Delete round
        </button>
      </div>
      ${round.kind === "final"
        ? html`<${FinalEditor} s=${s} f=${round.final} set=${(fn) => update((d) => fn(d.rounds[ri].final))} />`
        : html`<div class="cat-editors">
            ${round.categories.map(
              (c, ci) => html`<${CategoryEditor}
                s=${s}
                c=${c}
                key=${ci}
                set=${(fn) => update((d) => fn(d.rounds[ri].categories[ci]))}
                move=${(dir) => update((d) => { const cs = d.rounds[ri].categories; const j = ci + dir; if (j >= 0 && j < cs.length) [cs[ci], cs[j]] = [cs[j], cs[ci]]; })}
                remove=${() => confirm(`Delete category ${c.name}?`) && update((d) => d.rounds[ri].categories.splice(ci, 1))}
              />`,
            )}
            <button class="btn ghost" onClick=${() => update((d) => d.rounds[ri].categories.push(newCategory((round.categories[0]?.clues || []).map((q) => q.value).length ? round.categories[0].clues.map((q) => q.value) : [100, 200, 300, 400, 500])))}>
              + Category
            </button>
          </div>`}
    </div>`}
  </div>`;
}

function CategoryEditor({ s, c, set, move, remove }) {
  return html`<div class="card cat-editor stack">
    <div class="row">
      <input type="text" class="board-font cat-name" value=${c.name} onInput=${(e) => set((x) => (x.name = e.target.value))} />
      <button class="btn small ghost" title="Move left" onClick=${() => move(-1)}>←</button>
      <button class="btn small ghost" title="Move right" onClick=${() => move(1)}>→</button>
      <button class="btn small red" onClick=${remove}>✕</button>
    </div>
    ${c.clues.map(
      (q, qi) => html`<${ClueEditor}
        s=${s}
        q=${q}
        key=${qi}
        set=${(fn) => set((x) => fn(x.clues[qi]))}
        remove=${() => set((x) => x.clues.splice(qi, 1))}
      />`,
    )}
    <button class="btn small ghost" onClick=${() => set((x) => x.clues.push(newClue((x.clues.at(-1)?.value || 0) + 100)))}>+ Clue</button>
  </div>`;
}

function ClueEditor({ s, q, set, remove }) {
  const [open, setOpen] = useState(false);
  const series = (q.examples || []).length > 0;
  return html`<div class="clue-editor ${open ? "open" : ""}">
    <div class="row" onClick=${() => setOpen(!open)}>
      <span class="value">${money(q.value)}</span>
      <span class="grow ellipsis small">${q.text || html`<i class="muted">empty</i>`}</span>
      ${q.dailyDouble && html`<span class="pill gold">DD</span>`}
      ${series && html`<span class="pill">×${q.examples.length}</span>`}
      <span class="small muted">${open ? "▴" : "▾"}</span>
    </div>
    ${open &&
    html`<div class="stack">
      <div class="row">
        <label><span>Value</span><input type="number" class="adj" value=${q.value} onInput=${(e) => set((x) => (x.value = parseInt(e.target.value, 10) || 0))} /></label>
        <label class="row check"><input type="checkbox" checked=${!!q.dailyDouble} onChange=${(e) => set((x) => (x.dailyDouble = e.target.checked))} /> Daily Double</label>
        <span class="grow"></span>
        <button class="btn small red" onClick=${() => confirm("Delete this clue?") && remove()}>Delete clue</button>
      </div>
      <label><span>${series ? "Prompt shown above every example" : "Clue"}</span>
        <textarea rows="2" value=${q.text} onInput=${(e) => set((x) => (x.text = e.target.value))}></textarea>
      </label>
      <${MediaPicker} s=${s} value=${q.mediaId} onChange=${(id) => set((x) => (x.mediaId = id))} label="Picture, video or sound" />
      ${!series &&
      html`<label><span>Correct response</span>
        <input type="text" value=${q.answer} onInput=${(e) => set((x) => (x.answer = e.target.value))} />
      </label>`}
      ${q.dailyDouble && html`<${MediaPicker} s=${s} value=${q.introMediaId} onChange=${(id) => set((x) => (x.introMediaId = id))} label="Daily Double intro video (plays on the TV first)" />`}
      <div class="examples stack">
        <div class="row">
          <b class="small">Series of examples</b>
          <span class="small muted grow">A wrong answer moves to the next example for the next team, as in "Slop or not?".</span>
          <button class="btn small" onClick=${() => set((x) => (x.examples = [...(x.examples || []), { text: "", answer: "" }]))}>+ Example</button>
        </div>
        ${(q.examples || []).map(
          (ex, ei) => html`<div class="example-editor row" key=${ei}>
            <span class="small">${ei + 1}.</span>
            <input type="text" class="grow" placeholder="Text (optional)" value=${ex.text} onInput=${(e) => set((x) => (x.examples[ei].text = e.target.value))} />
            <${MediaPicker} s=${s} value=${ex.mediaId} onChange=${(id) => set((x) => (x.examples[ei].mediaId = id))} />
            <input type="text" placeholder="Correct response" value=${ex.answer} onInput=${(e) => set((x) => (x.examples[ei].answer = e.target.value))} />
            <button class="btn small ghost" onClick=${() => set((x) => x.examples.splice(ei, 1))}>✕</button>
          </div>`,
        )}
      </div>
    </div>`}
  </div>`;
}

function FinalEditor({ s, f, set }) {
  return html`<div class="stack">
    <label><span>Category</span><input type="text" value=${f.category} onInput=${(e) => set((x) => (x.category = e.target.value))} /></label>
    <label><span>Clue</span><textarea rows="3" value=${f.text} onInput=${(e) => set((x) => (x.text = e.target.value))}></textarea></label>
    <${MediaPicker} s=${s} value=${f.mediaId} onChange=${(id) => set((x) => (x.mediaId = id))} label="Picture, video or sound" />
    <label><span>Correct response</span><input type="text" value=${f.answer} onInput=${(e) => set((x) => (x.answer = e.target.value))} /></label>
  </div>`;
}

function uploadFiles(files) {
  return Promise.all(
    [...files].map(
      (file) =>
        new Promise((resolve) => {
          const xhr = new XMLHttpRequest();
          const fd = new FormData();
          fd.append("file", file);
          xhr.open("POST", "/presenter/api/media");
          let last = 0;
          xhr.upload.onprogress = (e) => {
            const pct = Math.round((e.loaded / e.total) * 100);
            if (file.size > 5e6 && pct - last >= 25) {
              last = pct;
              toast(`${file.name}: ${pct}%`);
            }
          };
          xhr.onload = () => {
            let body = {};
            try {
              body = JSON.parse(xhr.responseText);
            } catch {
              /* not JSON */
            }
            if (xhr.status !== 200) {
              toast(`${file.name}: ${body.error || xhr.statusText}`, "error");
              resolve(null);
            } else resolve(body.media[0]);
          };
          xhr.onerror = () => {
            toast(`${file.name}: upload failed`, "error");
            resolve(null);
          };
          xhr.send(fd);
        }),
    ),
  );
}

function MediaPicker({ s, value, onChange, label }) {
  const list = Object.values(s.media || {}).sort((a, b) => a.name.localeCompare(b.name));
  const upload = async (e) => {
    const [m] = await uploadFiles(e.target.files);
    if (m) onChange(m.id);
    e.target.value = "";
  };
  const picked = value && s.media[value];
  const body = html`<div class="row media-picker">
    <select value=${value || ""} onChange=${(e) => onChange(e.target.value)}>
      <option value="">No media</option>
      ${list.map((m) => html`<option value=${m.id}>${m.kind}: ${m.name}</option>`)}
    </select>
    <label class="btn small ghost">Upload<input type="file" accept="image/*,video/*,audio/*" class="hidden" onChange=${upload} /></label>
    ${picked && picked.kind === "image" && html`<img class="thumb" src=${"/media/" + picked.id} alt="" />`}
  </div>`;
  return label ? html`<label><span>${label}</span>${body}</label>` : body;
}

// --- Media & sounds -------------------------------------------------------------------------

const SOUNDS = [
  ["boardFill", "Board fill"],
  ["category", "Category reveal"],
  ["dailyDouble", "Daily Double"],
  ["buzz", "Team rings in"],
  ["timesUp", "Time's up"],
  ["think", "Final Jeopardy think music"],
  ["correct", "Correct"],
  ["wrong", "Incorrect"],
];

function usesOf(s, id) {
  const uses = [];
  for (const r of s.rounds) {
    if (r.final?.mediaId === id) uses.push(`${r.name}: Final`);
    for (const c of r.categories || [])
      for (const q of c.clues) if (q.mediaId === id || q.introMediaId === id || q.examples?.some((e) => e.mediaId === id)) uses.push(`${c.name} ${q.value}`);
  }
  for (const [slot, mid] of Object.entries(s.sounds || {})) if (mid === id) uses.push(`sound: ${slot}`);
  return uses;
}

function MediaTab({ s }) {
  const [drag, setDrag] = useState(false);
  const list = Object.values(s.media || {}).sort((a, b) => a.name.localeCompare(b.name));
  const audio = list.filter((m) => m.kind === "audio" || m.kind === "video");
  const del = async (m) => {
    if (!confirm(`Delete ${m.name}?`)) return;
    const res = await fetch(`/presenter/api/media/${m.id}`, { method: "DELETE" });
    if (!res.ok) toast((await res.json()).error, "error");
  };
  return html`<div class="stack">
    <div
      class="card dropzone ${drag ? "drag" : ""}"
      onDragOver=${(e) => (e.preventDefault(), setDrag(true))}
      onDragLeave=${() => setDrag(false)}
      onDrop=${(e) => (e.preventDefault(), setDrag(false), uploadFiles(e.dataTransfer.files))}
    >
      <p>Drop pictures, videos and sounds here, or</p>
      <label class="btn gold">Choose files<input type="file" multiple accept="image/*,video/*,audio/*" class="hidden" onChange=${(e) => (uploadFiles(e.target.files), (e.target.value = ""))} /></label>
      <p class="small muted">Then pick them in the board editor. Phones on Wi-Fi load media too, so keep videos modest in size.</p>
    </div>
    <div class="media-grid">
      ${list.map((m) => {
        const uses = usesOf(s, m.id);
        return html`<div class="card media-card" key=${m.id}>
          <${Media} media=${{ url: "/media/" + m.id, kind: m.kind }} />
          <div class="small ellipsis" title=${m.name}>${m.name}</div>
          <div class="small muted">${m.kind} · ${(m.size / 1e6).toFixed(1)} MB</div>
          <div class="small muted">${uses.length ? "Used by " + uses.join(", ") : "Not used"}</div>
          <button class="btn small red" disabled=${uses.length > 0} onClick=${() => del(m)}>Delete</button>
        </div>`;
      })}
    </div>
    <div class="card stack">
      <h3>TV sounds</h3>
      <p class="small muted">Built-in sounds are synthesized. Upload your own and choose it here to replace one.</p>
      ${SOUNDS.map(
        ([slot, label]) => html`<div class="row" key=${slot}>
          <span class="sound-label">${label}</span>
          <select value=${s.sounds?.[slot] || ""} onChange=${(e) => act({ type: "setSound", slot, mediaId: e.target.value })}>
            <option value="">Built-in</option>
            ${audio.map((m) => html`<option value=${m.id}>${m.name}</option>`)}
          </select>
          <button class="btn small" onClick=${() => act({ type: "playSound", slot })}>Play on TV</button>
        </div>`,
      )}
      <div class="row">
        <button class="btn small red" onClick=${() => act({ type: "playSound", slot: "stop" })}>Stop all sounds</button>
        <button class="btn small" onClick=${() => act({ type: "reloadTVs" })}>Reload TVs</button>
      </div>
    </div>
  </div>`;
}

// --- Settings & log -------------------------------------------------------------------------

function SettingsTab({ s }) {
  const [st, setSt] = useState(s.settings);
  const [title, setTitle] = useState(s.title);
  useEffect(() => setSt(s.settings), [s.settings]);
  const num = (k) => html`<input type="number" class="adj" value=${st[k]} onInput=${(e) => setSt({ ...st, [k]: parseInt(e.target.value, 10) || 0 })} />`;
  const check = (k) => html`<input type="checkbox" checked=${st[k]} onChange=${(e) => setSt({ ...st, [k]: e.target.checked })} />`;
  return html`<div class="stack settings">
    <div class="card stack">
      <h3>Rules</h3>
      <label class="row check">${check("deductWrong")}<span>Wrong answers lose the clue's value (as on the show). Daily Doubles always do.</span></label>
      <label class="row"><span class="grow">Buzz window in ms (0 = until you close it); "time's up" sounds when it runs out</span>${num("buzzWindowMs")}</label>
      <label class="row"><span class="grow">Early-buzz lockout in ms</span>${num("earlyPenaltyMs")}</label>
      <label class="row"><span class="grow">Final Jeopardy thinking time in seconds</span>${num("finalSeconds")}</label>
      <label class="row"><span class="grow">Teams allowed</span>${num("maxTeams")}</label>
    </div>
    <div class="card stack">
      <h3>Buzzer fairness</h3>
      <label class="row check">${check("compensate")}<span>Rank buzzes by each phone's reaction time, so a slow Wi-Fi connection doesn't lose</span></label>
      <label class="row"><span class="grow">Wait after the first buzz for faster ones still in flight (ms)</span>${num("settleMs")}</label>
      <label class="row"><span class="grow">Most latency a phone can be credited with beyond its measured round trip (ms)</span>${num("compensationSlackMs")}</label>
    </div>
    <div class="row">
      <button class="btn gold" onClick=${() => act({ type: "setSettings", settings: st })}>Save settings</button>
    </div>
    <div class="card stack">
      <h3>Game</h3>
      <form class="row" onSubmit=${(e) => (e.preventDefault(), act({ type: "setBoard", board: { title, rounds: stripRuntime(s.rounds) } }))}>
        <label class="grow"><span>Title on the TV</span><input type="text" value=${title} onInput=${(e) => setTitle(e.target.value)} /></label>
        <button class="btn">Save title</button>
      </form>
      <div class="row">
        <button class="btn amber" onClick=${() => confirm("Start over: clear every score, unplay the board and go back to the lobby? Players and teams stay.") && act({ type: "newGame", keep: true })}>
          New game, same teams
        </button>
        <button class="btn red" onClick=${() => confirm("Clear everything: scores, board progress, players and teams? Everyone has to join again.") && act({ type: "newGame", keep: false })}>
          New game, new players
        </button>
      </div>
    </div>
  </div>`;
}

function LogTab({ s }) {
  return html`<div class="card">
    <table class="table small">
      <tbody>
        ${[...(s.log || [])].reverse().map(
          (l, i) => html`<tr key=${i}>
            <td class="muted">${new Date(l.at).toLocaleTimeString()}</td>
            <td>${l.by}</td>
            <td>${l.text}</td>
          </tr>`,
        )}
      </tbody>
    </table>
  </div>`;
}

render(html`<${App} />`, document.getElementById("app"));
