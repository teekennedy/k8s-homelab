// The TV's sound effects. Each is synthesized with Web Audio unless the
// presenters uploaded a file for its slot. Only the TV plays sounds.

let ctx = null;
let master = null;
const playing = new Set();

/** Must run inside a click: browsers only allow audio after a gesture. */
export function unlockAudio() {
  if (!ctx) {
    ctx = new AudioContext();
    master = ctx.createGain();
    master.gain.value = 0.7;
    master.connect(ctx.destination);
  }
  return ctx.resume();
}

export function audioReady() {
  return ctx && ctx.state === "running";
}

function tone(freq, start, dur, { type = "sine", gain = 0.3, attack = 0.01, release = 0.08, slideTo } = {}) {
  const o = ctx.createOscillator();
  const g = ctx.createGain();
  o.type = type;
  o.frequency.setValueAtTime(freq, start);
  if (slideTo) o.frequency.exponentialRampToValueAtTime(slideTo, start + dur);
  g.gain.setValueAtTime(0, start);
  g.gain.linearRampToValueAtTime(gain, start + attack);
  g.gain.setValueAtTime(gain, start + Math.max(attack, dur - release));
  g.gain.linearRampToValueAtTime(0, start + dur);
  o.connect(g).connect(master);
  o.start(start);
  o.stop(start + dur + 0.05);
  playing.add(o);
  o.onended = () => playing.delete(o);
}

function noise(start, dur, { from = 400, to = 4000, gain = 0.35, q = 1.5 } = {}) {
  const len = Math.ceil(ctx.sampleRate * dur);
  const buf = ctx.createBuffer(1, len, ctx.sampleRate);
  const data = buf.getChannelData(0);
  for (let i = 0; i < len; i++) data[i] = Math.random() * 2 - 1;
  const src = ctx.createBufferSource();
  src.buffer = buf;
  const f = ctx.createBiquadFilter();
  f.type = "bandpass";
  f.Q.value = q;
  f.frequency.setValueAtTime(from, start);
  f.frequency.exponentialRampToValueAtTime(to, start + dur);
  const g = ctx.createGain();
  g.gain.setValueAtTime(0, start);
  g.gain.linearRampToValueAtTime(gain, start + dur * 0.3);
  g.gain.linearRampToValueAtTime(0, start + dur);
  src.connect(f).connect(g).connect(master);
  src.start(start);
  playing.add(src);
  src.onended = () => playing.delete(src);
}

const PENTA = [523.25, 587.33, 659.25, 783.99, 880, 1046.5, 1174.66, 1318.51];

const synth = {
  boardFill(t) {
    for (let i = 0; i < 24; i++) {
      tone(PENTA[(i * 5) % PENTA.length], t + i * 0.05, 0.12, { type: "triangle", gain: 0.12 });
    }
    tone(1567.98, t + 1.25, 0.5, { gain: 0.15 });
  },
  category(t) {
    noise(t, 0.45, { from: 300, to: 5000, gain: 0.3 });
    tone(784, t + 0.3, 0.25, { type: "triangle", gain: 0.15 });
  },
  dailyDouble(t) {
    for (let i = 0; i < 3; i++) tone(1800, t + i * 0.18, 0.18, { type: "sawtooth", gain: 0.12, slideTo: 300 });
    noise(t + 0.55, 0.9, { from: 6000, to: 200, gain: 0.25, q: 3 });
    [523.25, 659.25, 783.99, 1046.5].forEach((f, i) => tone(f, t + 0.6 + i * 0.09, 0.9 - i * 0.09, { type: "triangle", gain: 0.13 }));
  },
  buzz(t) {
    tone(1318.51, t, 0.35, { gain: 0.25, release: 0.3 });
    tone(2637, t, 0.25, { gain: 0.08, release: 0.2 });
  },
  timesUp(t) {
    [659.25, 554.37, 440].forEach((f, i) => tone(f, t + i * 0.32, 0.28, { type: "square", gain: 0.12, release: 0.05 }));
  },
  correct(t) {
    tone(880, t, 0.15, { type: "triangle", gain: 0.2 });
    tone(1318.51, t + 0.12, 0.35, { type: "triangle", gain: 0.2 });
  },
  wrong(t) {
    tone(140, t, 0.5, { type: "sawtooth", gain: 0.12 });
    tone(147, t, 0.5, { type: "sawtooth", gain: 0.12 });
  },
  // Thirty seconds of an original ticking-clock bed, ending on a bell.
  think(t) {
    const notes = [392, 523.25, 392, 261.63, 392, 523.25, 392, 0, 440, 587.33, 440, 293.66, 440, 587.33, 523.25, 0];
    for (let i = 0; i < 60; i++) {
      const at = t + i * 0.5;
      tone(i % 2 ? 1600 : 2000, at, 0.03, { type: "square", gain: 0.05, attack: 0.002, release: 0.02 });
      const n = notes[i % notes.length];
      if (n) tone(n, at, 0.45, { type: "triangle", gain: 0.09 });
      if (i % 4 === 0) tone(98, at, 0.9, { gain: 0.12 });
    }
    tone(1046.5, t + 30, 1.6, { gain: 0.2, release: 1.4 });
    tone(523.25, t + 30, 1.6, { gain: 0.15, release: 1.4 });
  },
};

let fileAudio = new Set();

/** Plays a slot: the uploaded file if there is one, else the synthesized cue. */
export function play(slot, overrides = {}) {
  if (slot === "stop") return stopAll();
  if (!ctx) return;
  const url = overrides[slot];
  if (url) {
    const a = new Audio(url);
    fileAudio.add(a);
    a.onended = () => fileAudio.delete(a);
    a.play().catch(() => {});
    return;
  }
  const fn = synth[slot];
  if (fn) fn(ctx.currentTime + 0.02);
}

export function stopAll() {
  for (const n of playing) {
    try {
      n.stop();
    } catch {
      /* already stopped */
    }
  }
  playing.clear();
  for (const a of fileAudio) a.pause();
  fileAudio = new Set();
}
