// Your place in each article: saved as you read (or listen), so you can pick up
// here or on another device.
import { state } from "./state.js";
import { $, remember } from "./dom.js";
import { keepForLater } from "./api.js";
import { renderContinue, updateRow } from "./list.js";

// What counts as one paragraph. Comments and audio count paragraphs the same way.
export const BLOCKS = "p, li, h1, h2, h3, h4, h5, h6, pre, blockquote, figure, img, table";
export const TOP = 80; // px below the top of the screen that counts as where you're reading

let moved = false; // whether you've scrolled this article yourself yet
let place = null;  // what to save: { id, progress }
let placeTimer;

export const blocks = () => [...$("#r-body").querySelectorAll(BLOCKS)];
export const setMoved = (is) => { moved = is; };

// How far through the article the screen is. Null if it all fits.
export function percentRead() {
  const length = $("#r-body").getBoundingClientRect().bottom + scrollY - innerHeight;
  return length > 100 ? Math.max(0, Math.min(100, Math.round(scrollY / length * 100))) : null;
}

export function showPercent() {
  const percent = percentRead();
  $("#percent").hidden = percent === null;
  $("#percent").textContent = percent + "%";
  $("#progress").style.setProperty("--read", (percent ?? 0) / 100);
}

// The paragraph at TOP, plus how far through it: { index, within }.
export function blockAtTop() {
  const list = blocks();
  const i = list.findIndex((b) => b.getBoundingClientRect().bottom > TOP);
  if (i < 0) return { index: list.length, within: 0 };
  const box = list[i].getBoundingClientRect();
  return { index: i, within: box.height ? Math.max(0, Math.min(1, (TOP - box.top) / box.height)) : 0 };
}

function notePlace() {
  const percent = percentRead();
  if (percent === null) return;
  const { index, within } = blockAtTop();
  setPlace(state.current.id, { block: index + within, percent, at: Date.now() });
}

// Saves a place: in this browser right away, which covers reloads, and on the server a moment later.
export function setPlace(id, progress) {
  if (place && place.id !== id) sendPlace();
  place = { id, progress };
  const places = savedPlaces();
  places.delete(id); // so it goes to the back of the line
  places.set(id, progress);
  remember.set("places", JSON.stringify([...places].slice(-200)));
  placeTimer ??= setTimeout(sendPlace, 1500);
}

export function savedPlaces() {
  try { return new Map(JSON.parse(remember.get("places")) ?? []); } catch { return new Map(); }
}

export function sendPlace() {
  clearTimeout(placeTimer);
  placeTimer = null;
  if (!place || state.publicView) return;
  const { id, progress } = place;
  place = null;
  // keepalive lets this finish even if the page is closing
  return fetch("/api/items/state", { method: "POST", keepalive: true, body: JSON.stringify({ ids: [id], progress }) })
    .catch(() => keepForLater(id, { progress }));
}

// Your latest place in an article, from this browser or the server.
export function lastPlace(item) {
  const here = savedPlaces().get(item.id);
  return (here?.at ?? 0) > (item.progress?.at ?? 0) ? here : item.progress;
}

// How far through an article you are, or 0 if you haven't really started or have finished.
export function percentOf(item) {
  const percent = state.publicView ? 0 : lastPlace(item)?.percent ?? 0;
  return percent >= 2 && percent <= 97 ? percent : 0;
}

// Counts an article as read to the end.
export function finish(item) {
  setPlace(item.id, { block: 0, percent: 100, at: Date.now() });
  sendPlace();
  renderContinue();
  updateRow(item.id);
}

// Scrolls to where you left off, until you scroll yourself.
export function findPlace() {
  if (moved || !state.current) return;
  const last = lastPlace(state.current);
  if (!last || last.percent >= 98) return; // finished, so start over
  const block = blocks()[Math.floor(last.block)];
  if (!block) return scrollTo(0, last.percent / 100 * (document.documentElement.scrollHeight - innerHeight));
  const box = block.getBoundingClientRect();
  if (last.block < 1 && last.percent < 2) return;
  scrollTo(0, box.top + scrollY + (last.block % 1) * box.height - TOP);
}

export function initPlace() {
  history.scrollRestoration = "manual";
  for (const type of ["wheel", "touchmove", "pointerdown", "keydown"]) {
    addEventListener(type, () => { moved = !!state.current; }, { passive: true });
  }
  // Pictures push the text down as they load.
  $("#r-body").addEventListener("load", findPlace, true);
  let frame = 0;
  addEventListener("scroll", () => {
    if (!state.current || frame) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      if (!state.current || state.page !== "reader") return;
      showPercent();
      if (moved) notePlace();
    });
  }, { passive: true });
  addEventListener("pagehide", sendPlace);
  document.addEventListener("visibilitychange", () => document.hidden && sendPlace());
}
