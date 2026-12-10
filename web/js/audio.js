// Listen: articles read aloud. The text follows the voice, and scrolling moves
// the voice to what's on screen, so playing and reading share one place.
import { state } from "./state.js";
import { $, attempt, toast, remember } from "./dom.js";
import { api } from "./api.js";
import { BLOCKS, TOP, blocks, blockAtTop, setPlace, lastPlace, finish, setMoved } from "./place.js";
import { updateRow } from "./list.js";

const SPEEDS = [1, 1.25, 1.5, 1.75, 2];
const FOLLOW_AFTER = 3000; // ms after you scroll yourself before the text follows again
const SCROLL_KEYS = new Set(["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End", " ", "g", "G"]);

const audio = new Audio();
audio.preload = "auto";

// What's playing: the article, the file, and spans, one per paragraph:
// { block (the server's guess), dom (index in blocks(), -1 for the top, -2 unknown), start, end, text }
let playing = null;
let aligned = false;   // whether spans' dom indexes match the article on screen
let userAt = 0;        // when you last scrolled yourself
let settleTimer = 0;
let savedAt = 0;
let lit = null;        // the paragraph marked as being read
const polling = new Set();

const speed = () => Number(remember.get("speed")) || 1;
const keepPlaying = () => remember.get("keep-playing") !== "no";
const here = () => !!playing && aligned && state.page === "reader" && state.current?.id === playing.item.id;

// ---- matching the voice to the page

const norm = (s) => s.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, " ").trim();

// A paragraph's own words, leaving out paragraphs inside it (a list item's paragraphs, say).
function ownText(node) {
  let text = "";
  for (const child of node.childNodes) {
    if (child.nodeType === Node.TEXT_NODE) text += child.data;
    else if (child.nodeType === Node.ELEMENT_NODE && !child.matches(BLOCKS)) text += " " + ownText(child) + " ";
  }
  return text;
}

const same = (a, b) => !!a && !!b && (a === b || (a.length > 30 && b.length > 30 && (a.startsWith(b.slice(0, 40)) || b.startsWith(a.slice(0, 40)))));

// Long paragraphs come as several segments with the same block; one span covers them all.
function spansOf({ segments, duration }) {
  const spans = [];
  for (const s of segments) {
    const last = spans.at(-1);
    if (last && last.block === s.block) last.text += " " + s.text;
    else spans.push({ block: s.block, start: s.start, text: s.text, dom: -2 });
  }
  spans.forEach((s, i) => { s.end = spans[i + 1]?.start ?? duration; });
  return spans;
}

function align() {
  aligned = false;
  if (!playing || state.current?.id !== playing.item.id || state.page !== "reader") return;
  const list = blocks();
  const own = list.map((b) => norm(ownText(b)));
  let cursor = 0;
  for (const span of playing.spans) {
    if (span.block < 0) { span.dom = -1; continue; } // the title, read first
    const want = norm(span.text);
    let found = -2;
    for (let j = cursor; j < Math.min(list.length, cursor + 80); j++) {
      if (same(own[j], want)) { found = j; break; }
    }
    if (found < 0 && span.block >= cursor && span.block < list.length) found = span.block;
    span.dom = found;
    if (found >= 0) cursor = found + 1;
  }
  aligned = true;
}

function spanAt(t) {
  const spans = playing.spans;
  let lo = 0, hi = spans.length - 1;
  while (lo < hi) {
    const mid = (lo + hi + 1) >> 1;
    if (spans[mid].start <= t) lo = mid; else hi = mid - 1;
  }
  return lo;
}

const within = (span, t) => Math.max(0, Math.min(1, (t - span.start) / ((span.end - span.start) || 1)));

// Where the audio is for a paragraph on screen, and how far through it.
function timeOf(index, through) {
  const spans = playing.spans;
  const span = spans.find((s) => s.dom === index) ?? spans.find((s) => s.dom > index);
  if (!span) return Math.max(0, playing.duration - 1);
  return span.dom === index ? span.start + through * (span.end - span.start) : span.start;
}

const timeOnScreen = () => {
  if (scrollY < 40) return 0;
  const { index, within: through } = blockAtTop();
  return timeOf(index, through);
};

// ---- playing

async function load(item) {
  const data = await api("GET", `/items/${item.id}/audio`);
  playing = { item, duration: data.duration, spans: spansOf(data) };
  audio.src = data.url;
  audio.playbackRate = speed();
  light(null);
  align();
  describe();
  showPlayer();
}

function seek(t) {
  t = Math.max(0, Math.min(t, (playing?.duration ?? 0) - 0.25));
  if (audio.readyState >= 1) audio.currentTime = t;
  else audio.addEventListener("loadedmetadata", () => { audio.currentTime = t; }, { once: true });
}

function play() {
  if (here()) setMoved(true); // the voice keeps your place now
  audio.play().catch((e) => { if (e.name !== "AbortError") toast("Couldn't play the audio"); });
}

// Listen button and the l key: start this article, or pause and resume it.
export const listen = attempt(async (item = state.current ?? playing?.item) => {
  if (!item) return;
  if (playing?.item.id === item.id) return audio.paused ? play() : audio.pause();
  if (item.listen !== "ready") return;
  await load(item);
  // Start where you are: what's on screen if the article is open, else your saved place.
  let t = 0;
  if (here()) t = timeOnScreen();
  else {
    const last = lastPlace(item);
    if (last && last.percent < 98) t = last.percent / 100 * playing.duration;
  }
  seek(t);
  play();
});

export function stop() {
  audio.pause();
  audio.removeAttribute("src");
  audio.load();
  playing = null;
  aligned = false;
  light(null);
  if ("mediaSession" in navigator) navigator.mediaSession.metadata = null;
  showPlayer();
}

// The next article in the list that has audio.
async function playNext() {
  const list = state.items;
  const i = list.findIndex((x) => x.id === playing.item.id);
  const next = list.slice(i + 1).find((x) => x.listen === "ready");
  if (!next) return toast("That's everything to listen to");
  await load(next);
  seek(0);
  play();
  if (state.page === "reader") location.replace("#/item/" + next.id);
}

function tick() {
  if (!playing) return;
  const t = audio.currentTime;
  const i = spanAt(t);
  const span = playing.spans[i];
  showTime();
  if (here()) follow(span, t);
  if (Date.now() - savedAt > 5000 && !audio.paused) save(span, t);
}

// Saves your place from the voice itself: a locked phone doesn't scroll.
function save(span, t) {
  savedAt = Date.now();
  const through = within(span, t);
  const block = aligned && span.dom >= 0 ? span.dom + through : span.dom === -1 || span.block < 0 ? 0 : span.block + through;
  const percent = Math.max(0, Math.min(100, Math.round(t / playing.duration * 100)));
  setPlace(playing.item.id, { block, percent, at: Date.now() });
}

function light(node) {
  if (lit === node) return;
  lit?.classList.remove("speaking");
  lit = node;
  lit?.classList.add("speaking");
}

// Keeps what's being read on screen, unless you've just scrolled yourself.
function follow(span, t) {
  const list = blocks();
  light(span.dom >= 0 ? list[span.dom] : null);
  if (audio.paused || document.hidden || Date.now() - userAt < FOLLOW_AFTER || span.dom < -1) return;
  let target = 0;
  if (span.dom >= 0) {
    const box = list[span.dom].getBoundingClientRect();
    // Short paragraphs sit at the top; in long ones, the part being read stays a third of the way down.
    target = box.top + scrollY - TOP - 20 + Math.max(0, within(span, t) * box.height - innerHeight / 3);
  }
  if (Math.abs(target - scrollY) > 24) scrollTo({ top: target, behavior: "smooth" });
}

// After you scroll, the voice moves to what's on screen, playing or not.
function scrolled(e) {
  if (!here()) return;
  if (e.type === "keydown" && (!SCROLL_KEYS.has(e.key) || e.target.closest?.("input, textarea, button"))) return;
  userAt = Date.now();
  clearTimeout(settleTimer);
  settleTimer = setTimeout(settle, 600);
}

function settle() {
  if (!here()) return;
  seek(timeOnScreen());
  light(null);
}

// ---- the player bar and Listen button

const clockOf = (s) => {
  s = Math.max(0, Math.round(s));
  const h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60, sec = String(s % 60).padStart(2, "0");
  return h ? `${h}:${String(m).padStart(2, "0")}:${sec}` : `${m}:${sec}`;
};

function showTime() {
  if (!playing) return;
  const left = (playing.duration - audio.currentTime) / audio.playbackRate;
  $("#p-left").textContent = clockOf(left) + " left";
  $("#p-progress").style.setProperty("--done", audio.currentTime / playing.duration || 0);
}

function showPlayer() {
  const on = !!playing;
  $("#player").hidden = !on;
  document.body.classList.toggle("listening", on);
  if (on) {
    $("#p-title").textContent = playing.item.title;
    $("#p-title").href = "#/item/" + playing.item.id;
    $("#p-speed").textContent = speed() + "×";
    $("#p-keep").setAttribute("aria-pressed", keepPlaying());
    showTime();
  }
  showPlaying();
  showListen();
}

function showPlaying() {
  const paused = audio.paused;
  $("#p-play use").setAttribute("href", paused ? "#i-play" : "#i-pause");
  $("#p-play").ariaLabel = paused ? "Play" : "Pause";
  if ("mediaSession" in navigator) navigator.mediaSession.playbackState = playing ? (paused ? "paused" : "playing") : "none";
  const button = $("#do-listen");
  button.setAttribute("aria-pressed", !!playing && playing.item.id === state.current?.id && !paused);
}

// The Listen button, for the open article: listen, wait for it, or ask for it.
export function showListen() {
  const item = state.current;
  const button = $("#do-listen");
  if (!item) return;
  const kind = item.listen || "";
  button.hidden = kind !== "ready" && (state.publicView || !kind && !state.me);
  button.disabled = kind === "making";
  const label = { ready: "Listen (l)", making: "Making audio…", "": "Make audio" }[kind] ?? "Listen (l)";
  button.title = label;
  button.ariaLabel = label.replace(/ \(l\)$/, "");
  button.classList.toggle("make", kind !== "ready");
  if (kind === "making") wait(item);
}

const makeAudio = attempt(async (item) => {
  const res = await api("POST", `/items/${item.id}/audio`);
  item.listen = res.listen || "making";
  showListen();
  if (item.listen === "ready") return listen(item);
  toast("Making audio. It takes a few minutes");
});

// Checks back until the audio is ready, while the article stays open.
function wait(item) {
  if (polling.has(item.id)) return;
  polling.add(item.id);
  const check = async () => {
    if (state.current?.id !== item.id) return polling.delete(item.id);
    const fresh = await api("GET", "/items/" + item.id).catch(() => null);
    if (fresh) item.listen = fresh.listen || "";
    const inList = state.items.find((x) => x.id === item.id);
    if (inList) { inList.listen = item.listen; updateRow(item.id); }
    if (item.listen === "making" || !fresh) return setTimeout(check, 20000);
    polling.delete(item.id);
    showListen();
    if (item.listen === "ready") toast("The audio is ready", "Listen", () => listen(item));
    else toast("Couldn't make audio for this one");
  };
  setTimeout(check, 20000);
}

function describe() {
  if (!("mediaSession" in navigator)) return;
  navigator.mediaSession.metadata = new MediaMetadata({
    title: playing.item.title, artist: playing.item.feedTitle, album: "Dayline",
    artwork: [{ src: "/icon-192.png", sizes: "192x192", type: "image/png" }, { src: "/icon.png", sizes: "512x512", type: "image/png" }],
  });
}

const by = (seconds) => { if (playing) { userAt = 0; seek(audio.currentTime + seconds); } };

// Called each time an article is drawn.
export function articleShown() {
  light(null);
  align();
  showListen();
  showPlaying();
  if (here() && !audio.paused) { setMoved(true); tick(); }
}

export function initAudio() {
  $("#player").append(audio);
  audio.addEventListener("timeupdate", tick);
  audio.addEventListener("play", showPlaying);
  audio.addEventListener("pause", () => { showPlaying(); if (playing) save(playing.spans[spanAt(audio.currentTime)], audio.currentTime); });
  audio.addEventListener("ratechange", showTime);
  audio.addEventListener("error", () => { if (playing) toast("Couldn't load the audio"); });
  audio.addEventListener("ended", attempt(async () => {
    const item = playing.item;
    finish(item);
    light(null);
    if (keepPlaying()) await playNext();
  }));

  $("#do-listen").onclick = () => {
    const item = state.current;
    if (item?.listen === "ready") listen(item);
    else if (item && !item.listen && !state.publicView) makeAudio(item);
  };
  $("#p-play").onclick = () => listen(playing?.item);
  $("#p-back").onclick = () => by(-15);
  $("#p-forward").onclick = () => by(30);
  $("#p-close").onclick = stop;
  $("#p-speed").onclick = () => {
    const next = SPEEDS[(SPEEDS.indexOf(speed()) + 1) % SPEEDS.length];
    remember.set("speed", next);
    audio.playbackRate = next;
    $("#p-speed").textContent = next + "×";
  };
  $("#p-keep").onclick = () => {
    remember.set("keep-playing", keepPlaying() ? "no" : "yes");
    $("#p-keep").setAttribute("aria-pressed", keepPlaying());
  };

  for (const type of ["wheel", "touchmove", "keydown"]) addEventListener(type, scrolled, { passive: true });
  // Scrolling that carries on after a flick counts too.
  addEventListener("scroll", () => {
    if (Date.now() - userAt > 1200 || !here()) return;
    clearTimeout(settleTimer);
    settleTimer = setTimeout(settle, 600);
  }, { passive: true });

  if ("mediaSession" in navigator) {
    const handlers = {
      play: () => playing && play(), pause: () => audio.pause(),
      seekbackward: (d) => by(-(d.seekOffset || 15)), seekforward: (d) => by(d.seekOffset || 30),
      seekto: (d) => playing && seek(d.seekTime), nexttrack: () => playing && attempt(playNext)(),
    };
    for (const [action, fn] of Object.entries(handlers)) {
      try { navigator.mediaSession.setActionHandler(action, fn); } catch {}
    }
  }
}
