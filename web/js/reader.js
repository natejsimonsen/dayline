// Reading an article, and the About panel.
import { state } from "./state.js";
import { $, el, outside, attempt, toast, copyText, transition } from "./dom.js";
import { api, withWaiting } from "./api.js";
import { setSky } from "./sky.js";
import { findPlace, showPercent, savedPlaces, setPlace, sendPlace, setMoved } from "./place.js";
import { select, setState, updateRow, loadMore } from "./list.js";
import { viewHash, route, showPage } from "./router.js";
import { showComments } from "./comments.js";
import { articleShown, showListen } from "./audio.js";

export async function openArticle(id) {
  const item = withWaiting(await api("GET", "/items/" + id));
  if (route().item !== id) return; // moved on while loading
  item.content ??= ""; // left out when the feed sends none
  state.current = item;
  const i = state.items.findIndex((x) => x.id === id);
  if (i >= 0) select(i, false);
  const show = () => {
    if (state.page === "list") state.listScroll = scrollY;
    showPage("reader");
    setMoved(false);
    scrollTo(0, 0);
    renderArticle();
  };
  transition(show);
  if (!item.read) setState(item, { read: true });
  // If the last save was lost, say as a page closed, send it now.
  const here = savedPlaces().get(id);
  if (here && here.at > (item.progress?.at ?? 0)) {
    setPlace(id, here);
    sendPlace();
  }
  if (isTeaser(item) && !item.full && !item.audioUrl && !videoId(item)) fullText({ quiet: true });
}

const textOf = (html) => new DOMParser().parseFromString(html, "text/html").body.textContent.trim();

// Some feeds send only a link or the opening lines; for those we fetch the page itself.
function isTeaser(item) {
  const text = textOf(item.content);
  return text.length < 1200 || /((keep|continue) reading|read (more|on)|\[?…\]?|\[\.\.\.\])[\s.→»]*$/i.test(text);
}

// The page's text wins if it adds anything; a page that's paywalled may hold less.
// A very short teaser is often just a comments link, so it stays, below the article.
function bodyOf(item) {
  const teaser = textOf(item.content);
  if (textOf(item.full || "").length <= teaser.length) return item.content;
  return item.full + (teaser.length < 60 && item.content.includes("<a ") ? item.content : "");
}

const videoId = (item) => item.url.match(/^https:\/\/www\.youtube\.com\/(?:watch\?v=|shorts\/)([\w-]{11})/)?.[1];

export function renderArticle() {
  const item = state.current;
  setSky(item.published);
  $("#r-feed").textContent = item.feedTitle;
  $("#r-feed").href = "#/feed/" + item.feedId;
  $("#r-time").textContent = new Date(item.published * 1000).toLocaleString(undefined, { month: "long", day: "numeric", hour: "numeric", minute: "2-digit" });
  const group = state.groups.find((g) => g.id === item.group);
  $("#r-group").hidden = !group;
  if (group) Object.assign($("#r-group"), { textContent: group.name, href: "#/all/any/" + group.id });
  $("#r-ai").hidden = !item.looksAI;
  $("#r-title").replaceChildren(item.url ? outside(item.url, item.title) : item.title);
  $("#r-title").focus({ preventScroll: true });

  const media = $("#r-media");
  media.replaceChildren();
  const video = videoId(item);
  if (video) {
    const frame = el("iframe", { allowFullscreen: true, title: item.title, referrerPolicy: "strict-origin-when-cross-origin" });
    frame.src = "https://www.youtube-nocookie.com/embed/" + video;
    media.append(frame);
  }
  if (item.audioUrl) media.append(el("audio", { controls: true, preload: "none", src: item.audioUrl }));

  // The server already sanitized this HTML. Parsing it into a separate document
  // lets us fix links and images before the browser loads any of them.
  const doc = new DOMParser().parseFromString(bodyOf(item), "text/html");
  for (const a of doc.querySelectorAll("a[href]")) {
    a.href = absolute(a.getAttribute("href"), item.url);
    a.target = "_blank";
    a.rel = "noopener noreferrer";
  }
  for (const img of doc.querySelectorAll("img")) {
    const src = absolute(img.getAttribute("src") || "", item.url);
    if (!src) { img.remove(); continue; }
    img.src = src.replace(/^http:/, "https:");
    img.removeAttribute("srcset");
    img.loading = "lazy";
    if (img.width === 1 || img.height === 1) img.remove(); // tracking pixels
  }
  $("#r-body").replaceChildren(...doc.body.childNodes);
  // Still only a teaser after trying, so offer the site itself.
  if (item.url && item.triedFull && isTeaser(item) && bodyOf(item) === item.content && textOf(item.content).length > 60) {
    $("#r-body").append(el("p", {}, outside(item.url, "Read the rest on " + new URL(item.url).host)));
  }
  showTools();
  showComments();
  findPlace();
  showPercent();
  articleShown();
}

function absolute(href, base) {
  try { return new URL(href, base || undefined).href; } catch { return ""; }
}

// Shows the top toolbar's controls for what's on screen: a list or an article.
export function showTools() {
  const { current } = state;
  $("#list-tools").hidden = !!current || state.page !== "list";
  $("#article-tools").hidden = !current;
  if (!current) return;
  $("#do-copy").hidden = !current.url;
  $("#do-like").setAttribute("aria-pressed", current.saved);
  showListen();
}

export async function copyLink(item) {
  if (!item?.url) return;
  if (!(await copyText(item.url))) return toast("Couldn't copy: " + item.url);
  toast("Link copied");
  const use = $("#do-copy use");
  use.setAttribute("href", "#i-check");
  setTimeout(() => use.setAttribute("href", "#i-link"), 1500);
}

export function closeArticle() {
  if (state.cameFromList) history.back();
  else location.hash = viewHash();
}

// Opens the next (1) or previous (-1) article in the list.
export async function step(by) {
  const i = state.items.findIndex((x) => x.id === state.current.id);
  if (by > 0 && i >= state.items.length - 2) await loadMore();
  const next = state.items[i + by];
  // Replace, so Back returns to the list rather than through every article.
  if (next) location.replace("#/item/" + next.id);
}

export const fullText = attempt(async ({ quiet = false } = {}) => {
  const item = state.current;
  if (!item?.url || item.full || item.loadingFull) return;
  if (state.publicView) {
    item.triedFull = true;
    return renderArticle();
  }
  item.loadingFull = true;
  if (!quiet) toast("Loading the full article");
  try {
    item.full = (await api("POST", `/items/${item.id}/full`)).full;
    fetch("/api/items/" + item.id).catch(() => {}); // so the offline copy has it too
    if (!quiet && state.current === item) renderArticle();
  } catch (e) {
    if (!quiet) throw e;
  } finally {
    item.triedFull = true;
    if (quiet && state.current === item) renderArticle();
  }
});

// ---- about: who wrote this, and was it AI?

export function openAbout() {
  const item = state.current;
  if (!item || $("#about").open || !state.me?.owner) return;
  // Company blogs credit a person per post; show both.
  const author = item.author && !item.author.includes("@") ? item.author : "";
  $("#about-name").textContent = author || item.feedTitle;
  $("#about-source").hidden = true;
  $("#about-bio").textContent = "Looking them up";
  $("#ai").replaceChildren(el("p", { className: "hint", textContent: "Reading the article. This can take a minute." }));
  $("#about").showModal();
  const open = () => state.current === item; // ignore answers that arrive after moving on

  api("POST", `/items/${item.id}/writer`).then((w) => {
    if (!open()) return;
    $("#about-bio").textContent = w.bio || "Their site doesn't say much about them.";
    if (/^https?:/.test(w.source)) $("#about-source").href = w.source;
    $("#about-source").hidden = !w.source;
  }, (e) => { if (open()) $("#about-bio").textContent = e.message + "."; });

  api("POST", `/items/${item.id}/ai-check`).then((check) => {
    if (!open()) return;
    $("#ai").replaceChildren(...verdict(check));
    for (const it of [item, state.items.find((i) => i.id === item.id)]) if (it) it.looksAI = check.score > 75;
    $("#r-ai").hidden = !item.looksAI;
    updateRow(item.id);
  }, (e) => { if (open()) $("#ai").replaceChildren(el("p", { className: "error", textContent: e.message + "." })); });
}

function verdict({ score, reasons }) {
  const why = el("ul", {}, ...(reasons ?? []).map((r) => el("li", { textContent: r })));
  if (score < 0) return [el("strong", { textContent: "Can't tell" }), why];
  const words = score < 30 ? "No clear signs" : score <= 75 ? "Some signs of AI" : "Probably AI";
  const bar = el("meter", { min: 0, max: 100, value: score, ariaLabel: "Chance AI wrote this" });
  return [el("strong", { textContent: words }), el("span", { textContent: `${score}% AI` }), bar, why,
    el("p", { className: "hint", textContent: "A small AI model's guess. It misses a lot, so a low score doesn't prove a person wrote it." })];
}

export function initReader() {
  $("#do-like").onclick = () => setState(state.current, { saved: !state.current.saved });
  $("#do-about").onclick = $("#r-ai").onclick = openAbout;
  $("#do-copy").onclick = () => copyLink(state.current);
}

