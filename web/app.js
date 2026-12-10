"use strict";
// Dayline's whole interface. Sections: sky, server, state, list, reader,
// feeds, routing, actions, keyboard.

const $ = (sel) => document.querySelector(sel);

// el("a", {className: "x"}, "text", child) builds an element. Text is never parsed as HTML.
function el(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children);
  return node;
}

function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "#i-" + name);
  svg.append(use);
  return svg;
}

// localStorage throws in some private modes.
const remember = {
  get(key) { try { return localStorage.getItem(key); } catch { return null; } },
  set(key, value) { try { localStorage.setItem(key, value); } catch {} },
};
if (remember.get("theme")) document.documentElement.dataset.theme = remember.get("theme");

// ---- sky: the color above you at each hour

const SKY = [ // [hour, r, g, b]
  [0, 52, 58, 138], [4.5, 78, 72, 168], [6, 178, 112, 178], [7, 244, 150, 150], [8.3, 248, 202, 150], [9.3, 196, 192, 232],
  [10.5, 140, 206, 240], [14, 108, 184, 242], [16.5, 150, 190, 236], [18, 250, 186, 110], [19.2, 240, 120, 110],
  [20.5, 170, 84, 160], [22, 88, 74, 170], [24, 52, 58, 138],
];

function sky(unix) {
  const d = new Date(unix * 1000);
  const hour = d.getHours() + d.getMinutes() / 60;
  const i = SKY.findIndex(([h]) => h > hour);
  const [a, b] = [SKY[i - 1], SKY[i]];
  const mix = (hour - a[0]) / (b[0] - a[0]);
  return `rgb(${[1, 2, 3].map((c) => Math.round(a[c] + (b[c] - a[c]) * mix)).join(" ")})`;
}

const now = () => Date.now() / 1000;
function setSky(unix) {
  const style = document.documentElement.style;
  style.setProperty("--sky", sky(unix));
  style.setProperty("--sky-later", sky(unix + 3 * 3600));
}

// ---- server

async function api(method, path, body) {
  let res;
  try {
    res = await fetch("/api" + path, {
      method,
      body: body === undefined || typeof body === "string" ? body : JSON.stringify(body),
    });
  } catch {
    throw Object.assign(new Error("Can't reach Dayline. Check your connection or Tailscale"), { offline: true });
  }
  showPublic(res.headers.get("X-Dayline-Public"));
  if (method === "GET") showOffline(res.headers.has("X-Dayline-Saved"));
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || "Something broke on the server");
  return data;
}

// People outside the tailnet get a view-only copy; app.css hides what they can't use.
let publicView = false;
let ways = []; // of signing in: "google", "github", both or neither
function showPublic(how) { // how people sign in, or null if you already are
  publicView = !!how;
  if (how) ways = how.split(" ").filter((w) => w !== "link");
  document.documentElement.classList.toggle("public", publicView);
  document.documentElement.classList.toggle("can-sign-in", publicView && ways.length > 0);
}

let offline = false;
function showOffline(is) {
  if (is && !offline) toast("You're offline. Showing saved articles");
  offline = is;
}

// Tells the server about bugs in this file, so they show up in its logs.
let reported = 0;
function reportBug(error) {
  if (publicView || reported++ >= 5) return;
  const detail = `${error?.stack || error}`.slice(0, 1800);
  navigator.sendBeacon?.("/api/browser-error", detail);
}
addEventListener("error", (e) => reportBug(e.error ?? e.message));
addEventListener("unhandledrejection", (e) => e.reason?.offline || reportBug(e.reason));

// Runs an async action and shows its error, if any, as a toast.
const attempt = (fn) => async (...args) => {
  try { return await fn(...args); } catch (e) {
    if (e instanceof TypeError || e instanceof ReferenceError) reportBug(e);
    toast(e.message);
  }
};

let toastTimer;
function toast(text, action, run) {
  const box = $("#toast");
  box.replaceChildren(text);
  if (action) box.append(el("button", { textContent: action, onclick() { box.hidePopover(); run(); } }));
  if (box.matches(":popover-open")) box.hidePopover(); // reopen above any dialog
  box.showPopover();
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => box.matches(":popover-open") && box.hidePopover(), action ? 8000 : 4000);
}

// ---- state

let feeds = [];
let groups = []; // [{ id, name }], the ones with articles in them
let view = { kind: "unread", feed: 0, range: "", group: "", q: "" }; // range and group only apply to All
let items = [];
let selected = -1;
let more = false;
let newestId = 0;
let me = null;            // { id, owner, people, address }, once signed in
let threads = [];         // conversations, newest first
let loading = 0;          // increases with each load; stale responses are dropped
let current = null;       // the open article
let listScroll = 0;
let cameFromList = false; // whether browser Back returns to our list

async function loadFeeds() {
  [feeds, groups] = await Promise.all([api("GET", "/feeds"), api("GET", "/groups")]);
  showCount();
}

function showCount() {
  const n = feeds.reduce((sum, f) => sum + f.unread, 0);
  document.title = n ? `Dayline (${n})` : "Dayline";
  renderSide();
}

function renderSide() {
  const mark = (a, on) => on ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current");
  for (const a of document.querySelectorAll("#side [data-view]")) mark(a, !view.feed && a.dataset.view === view.kind);
  // Home needs no label; the others say where you are.
  $("#crumb").textContent = view.feed ? feeds.find((f) => f.id === view.feed)?.title ?? "" : { unread: "", saved: "Favorites", read: "Read", all: "" }[view.kind];
  const all = view.kind === "all" && !view.feed;
  $("#ranges").hidden = !all;
  for (const a of document.querySelectorAll("#ranges a")) {
    a.href = allHash(a.dataset.range, view.group);
    mark(a, a.dataset.range === view.range);
  }
  $("#groups").hidden = !all || !groups.length;
  $("#groups").replaceChildren(...groups.map((g) => {
    const on = g.id === view.group;
    const a = el("a", { href: allHash(view.range, on ? "" : g.id), textContent: g.name });
    mark(a, on);
    return a;
  }));
}

// item.saved is what the interface calls a favorite.
async function setState(item, change) {
  if (publicView) return;
  const before = { read: item.read, saved: item.saved };
  const apply = (state) => {
    const wasRead = item.read;
    Object.assign(item, state);
    const feed = feeds.find((f) => f.id === item.feedId);
    if (feed) feed.unread += Number(wasRead) - Number(item.read);
    const inList = items.find((i) => i.id === item.id);
    if (inList && inList !== item) Object.assign(inList, state);
    showCount();
    updateRow(item.id);
    if (current?.id === item.id) showTools();
  };
  apply(change);
  try { await api("POST", "/items/state", { ids: [item.id], ...change }); }
  catch (e) {
    if (e.offline) return keepForLater(item.id, change);
    apply(before);
    toast(e.message);
  }
}

// Likes and reads made offline wait here, and are sent when the connection is back.
function waiting() {
  try { return JSON.parse(remember.get("waiting")) ?? {}; } catch { return {}; }
}

function keepForLater(id, change) {
  const all = waiting();
  all[id] = { ...all[id], ...change };
  remember.set("waiting", JSON.stringify(all));
}

async function sendWaiting() {
  for (const [id, change] of Object.entries(waiting())) {
    await api("POST", "/items/state", { ids: [Number(id)], ...change });
    const all = waiting();
    delete all[id];
    remember.set("waiting", JSON.stringify(all));
  }
}

const withWaiting = (item) => Object.assign(item, waiting()[item.id]);

// ---- list

async function loadList() {
  const mine = ++loading;
  const data = await api("GET", "/items?" + listParams());
  if (mine !== loading) return;
  ({ items, more, newestId } = data);
  items.forEach(withWaiting);
  selected = -1;
  renderList();
  attempt(loadContinue)().then(saveForOffline);
}

async function loadMore() {
  if (!more || !items.length) return;
  more = false;
  const mine = loading;
  const last = items.at(-1);
  try {
    const data = await api("GET", `/items?${listParams()}&beforeTime=${last.published}&beforeId=${last.id}`);
    if (mine !== loading) return;
    items.push(...data.items.map(withWaiting));
    more = data.more;
    renderList();
  } catch (e) {
    if (mine === loading) more = true;
    throw e;
  }
}

// Searching from Unread looks through everything.
const listParams = (v = view) => new URLSearchParams({ view: v.q && v.kind === "unread" ? "all" : v.kind, feed: v.feed, range: v.range, group: v.group ?? "", since: since(v), q: v.q });

const DAYS = { today: 0, week: 7, month: 30, year: 365 };
function since({ range }) {
  if (!range) return 0;
  if (range === "today") return new Date().setHours(0, 0, 0, 0) / 1000; // since midnight
  return Math.floor(now() - DAYS[range] * 86400);
}

function dayName(unix) {
  const d = new Date(unix * 1000);
  const start = (date) => new Date(date.getFullYear(), date.getMonth(), date.getDate());
  const ago = Math.round((start(new Date()) - start(d)) / 864e5);
  if (ago === 0) return "Today";
  if (ago === 1) return "Yesterday";
  if (ago < 7) return d.toLocaleDateString(undefined, { weekday: "long" });
  const year = d.getFullYear() === new Date().getFullYear() ? undefined : "numeric";
  return d.toLocaleDateString(undefined, { month: "long", day: "numeric", year });
}

const clock = (unix) => new Date(unix * 1000).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });

function renderList() {
  const list = $("#list");
  $("#do-read-all").hidden = view.kind === "saved" || !!view.q || !!view.group || !items.some((i) => !i.read);
  if (!items.length) return list.replaceChildren(emptyState());
  const nodes = [];
  let day = "";
  let edge = items[0].published; // the hour the strip has reached so far
  const strip = (node, to) => {
    node.style.setProperty("--from", sky(edge));
    node.style.setProperty("--to", sky(to));
    edge = to;
    nodes.push(node);
  };
  items.forEach((item, i) => {
    const name = dayName(view.kind === "read" ? item.readAt : item.published);
    if (name !== day) strip(el("h2", { className: "day", textContent: day = name }), item.published);
    const row = el("a", { className: "row", href: "#/item/" + item.id },
      el("span", { className: "title" }),
      el("span", { className: "source" }));
    row.dataset.id = item.id;
    row.title = clock(item.published);
    strip(row, items[i + 1]?.published ?? item.published - 3600);
  });
  list.replaceChildren(...nodes);
  items.forEach((item) => updateRow(item.id));
  select(selected, false);
}

function updateRow(id) {
  const row = document.querySelector(`.row[data-id="${id}"]`);
  const item = items.find((i) => i.id === id);
  if (!row || !item) return;
  row.classList.toggle("read", item.read);
  row.querySelector(".title").textContent = item.title;
  const percent = percentOf(item);
  const notes = [percent && percent + "% read", item.comments && count(item.comments, "comment"), item.feedTitle];
  row.querySelector(".source").textContent = notes.filter(Boolean).join(", ");
  if (item.saved) row.querySelector(".source").append(icon("heart"));
  row.querySelector(".title").append(...aiLabel(item));
}

function select(i, scroll = true) {
  document.querySelector(".row.selected")?.classList.remove("selected");
  selected = items.length ? Math.min(i, items.length - 1) : -1;
  if (selected < 0) return;
  const row = document.querySelectorAll(".row")[selected];
  row.classList.add("selected");
  if (scroll) row.scrollIntoView({ block: "center", behavior: "instant" });
  if (selected > items.length - 8) attempt(loadMore)();
}

function emptyState() {
  const box = (title, text, ...rest) => el("div", { className: "empty" }, el("h2", { textContent: title }), el("p", { textContent: text }), ...rest);
  if (!feeds.length && view.kind !== "read") {
    return box("Follow the sites you like", "Paste links or upload a file of feeds. New articles gather here, newest first.",
      el("button", { className: "primary", textContent: "Add feeds", onclick: openFeeds }));
  }
  if (view.q) return box("No matches", `Nothing in your articles mentions “${view.q}”.`);
  if (view.kind === "read") return box("Nothing read yet", "Articles you open are kept here, so you can find them again.");
  if (view.kind === "saved") return box("No favorites yet", "Press Like while reading an article and it stays here.");
  if (view.kind === "unread") return box("You're caught up", "New articles appear here as your feeds publish them.",
    el("a", { className: "primary", href: "#/all", textContent: "See all articles" }));
  if (view.group) return box("Nothing in this group", view.range ? "Try a longer stretch." : "New articles are sorted into groups after they arrive.");
  if (view.range) return box(view.range === "today" ? "Nothing yet today" : `Nothing this past ${view.range}`, "Try a longer stretch.");
  return box("No articles yet", "They'll appear after the next refresh.");
}

new IntersectionObserver(([e]) => e.isIntersecting && attempt(loadMore)(), { rootMargin: "800px" }).observe($("#sentinel"));

// With the app installed or opened over HTTPS, fetching an article also saves it
// for offline reading (see sw.js). This does that ahead of time.
let saving = false;
async function saveForOffline() {
  if (saving || offline || !navigator.serviceWorker?.controller) return;
  saving = true;
  try {
    const lists = ["unread", "saved", "all", "read", "reading"].map((kind) => listParams({ kind, feed: 0, range: "", q: "" }));
    for (const path of ["/api/feeds", ...lists.map((l) => "/api/items?" + l)]) await fetch(path);
    for (const item of [...resumes.slice(0, 3), ...items.slice(0, 40)]) {
      const path = "/api/items/" + item.id;
      if (!(await caches.match(path))) await fetch(path);
    }
  } catch {} finally { saving = false; }
}

// ---- continue reading

let resumes = [];

async function loadContinue() {
  const wanted = view.kind === "unread" && !view.q && !publicView;
  resumes = wanted ? (await api("GET", "/items?" + listParams({ kind: "reading", feed: 0, range: "", q: "" }))).items : [];
  renderContinue();
}

function renderContinue() {
  // Places this browser knows about may be newer than the server's.
  const shown = publicView || view.kind !== "unread" || view.q ? [] : resumes.filter((item) => percentOf(withWaiting(item))).slice(0, 3);
  const box = $("#continue");
  box.hidden = !shown.length;
  box.replaceChildren(el("h2", { id: "continue-title", textContent: "Continue reading" }), ...shown.map((item) => {
    const percent = percentOf(item);
    const row = el("div", { className: "resume" },
      el("a", { href: "#/item/" + item.id },
        el("span", { className: "title", textContent: item.title }),
        el("span", { className: "source", textContent: `${percent}% read, ${item.feedTitle}` })),
      el("button", { className: "icon", title: "Remove from Continue reading", ariaLabel: "Remove from Continue reading", onclick: () => finish(item) }, icon("close")));
    row.style.setProperty("--color", sky(item.published));
    row.style.setProperty("--done", percent + "%");
    return row;
  }));
}

// Counts an article as read to the end.
function finish(item) {
  place = { id: item.id, progress: { block: 0, percent: 100, at: Date.now() } };
  rememberPlace();
  sendPlace();
  renderContinue();
  updateRow(item.id);
}

// ---- reader

async function openArticle(id) {
  const item = withWaiting(await api("GET", "/items/" + id));
  if (route().item !== id) return; // moved on while loading
  item.content ??= ""; // left out when the feed sends none
  current = item;
  const i = items.findIndex((x) => x.id === id);
  if (i >= 0) select(i, false);
  const show = () => {
    if ($("#reader").hidden) listScroll = scrollY;
    $("#list-page").hidden = true;
    $("#reader").hidden = false;
    moved = false;
    scrollTo(0, 0);
    renderArticle();
  };
  document.startViewTransition ? document.startViewTransition(show) : show();
  if (!item.read) setState(item, { read: true });
  // If the last save was lost, say as a page closed, send it now.
  const here = savedPlaces().get(id);
  if (here && here.at > (item.progress?.at ?? 0)) {
    place = { id, progress: here };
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

function renderArticle() {
  const item = current;
  setSky(item.published);
  $("#r-feed").textContent = item.feedTitle;
  $("#r-feed").href = "#/feed/" + item.feedId;
  $("#r-time").textContent = new Date(item.published * 1000).toLocaleString(undefined, { month: "long", day: "numeric", hour: "numeric", minute: "2-digit" });
  const group = groups.find((g) => g.id === item.group);
  $("#r-group").hidden = !group;
  if (group) Object.assign($("#r-group"), { textContent: group.name, href: allHash("", group.id) });
  $("#r-ai").hidden = !item.looksAI;
  $("#r-title").replaceChildren(item.url ? el("a", { href: item.url, target: "_blank", rel: "noopener noreferrer", textContent: item.title }) : item.title);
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
    $("#r-body").append(el("p", {}, el("a", { href: item.url, target: "_blank", rel: "noopener noreferrer", textContent: "Read the rest on " + new URL(item.url).host })));
  }
  showTools();
  showConversation();
  findPlace();
  showPercent();
}

function absolute(href, base) {
  try { return new URL(href, base || undefined).href; } catch { return ""; }
}

// Shows the top toolbar's controls for what's on screen: a list or an article.
function showTools() {
  $("#list-tools").hidden = !!current;
  $("#article-tools").hidden = !current;
  if (!current) return;
  $("#do-copy").hidden = !current.url;
  $("#do-like").setAttribute("aria-pressed", current.saved);
}

async function copyLink(item) {
  if (!item?.url) return;
  if (!(await copyText(item.url))) return toast("Couldn't copy: " + item.url);
  toast("Link copied");
  const use = $("#do-copy use");
  use.setAttribute("href", "#i-check");
  setTimeout(() => use.setAttribute("href", "#i-link"), 1500);
}

async function copyText(text, within = document.body) {
  try { await navigator.clipboard.writeText(text); return true; } catch {}
  // Browsers only offer the clipboard over HTTPS; this older way covers http://192.168...
  const box = el("textarea", { value: text, className: "offscreen", readOnly: true });
  within.append(box); // inside the open dialog, if any: the rest of the page can't be selected
  box.select();
  const copied = document.execCommand("copy");
  box.remove();
  return copied;
}

// ---- your place: saved as you read, so you can pick up here or on another device

const BLOCKS = "p, li, h1, h2, h3, h4, h5, h6, pre, blockquote, figure, img, table";
const TOP = 80; // px below the top of the screen that counts as where you're reading
let moved = false; // whether you've scrolled this article yourself yet
let place = null;  // what to save: { id, progress }
let placeTimer;

// How far through the article the screen is. Null if it all fits.
function percentRead() {
  const length = $("#r-body").getBoundingClientRect().bottom + scrollY - innerHeight;
  return length > 100 ? Math.max(0, Math.min(100, Math.round(scrollY / length * 100))) : null;
}

function showPercent() {
  const percent = percentRead();
  $("#percent").hidden = percent === null;
  $("#percent").textContent = percent + "%";
  $("#progress").style.setProperty("--read", (percent ?? 0) / 100);
}

function notePlace() {
  const percent = percentRead();
  if (percent === null) return;
  const blocks = [...$("#r-body").querySelectorAll(BLOCKS)];
  const i = blocks.findIndex((b) => b.getBoundingClientRect().bottom > TOP);
  const box = i < 0 ? null : blocks[i].getBoundingClientRect();
  const within = box?.height ? Math.max(0, Math.min(1, (TOP - box.top) / box.height)) : 0;
  const progress = { block: i < 0 ? blocks.length : i + within, percent, at: Date.now() };
  place = { id: current.id, progress };
  rememberPlace();
  placeTimer ??= setTimeout(sendPlace, 1500);
}

function rememberPlace() {
  // Kept in this browser right away, which covers reloads; sent to the server a moment later.
  const places = savedPlaces();
  places.delete(place.id); // so it goes to the back of the line
  places.set(place.id, place.progress);
  remember.set("places", JSON.stringify([...places].slice(-200)));
}

function savedPlaces() {
  try { return new Map(JSON.parse(remember.get("places")) ?? []); } catch { return new Map(); }
}

function sendPlace() {
  clearTimeout(placeTimer);
  placeTimer = null;
  if (!place || publicView) return;
  const { id, progress } = place;
  place = null;
  // keepalive lets this finish even if the page is closing
  return fetch("/api/items/state", { method: "POST", keepalive: true, body: JSON.stringify({ ids: [id], progress }) })
    .catch(() => keepForLater(id, { progress }));
}

// Your latest place in an article, from this browser or the server.
function lastPlace(item) {
  const here = savedPlaces().get(item.id);
  return (here?.at ?? 0) > (item.progress?.at ?? 0) ? here : item.progress;
}

// How far through an article you are, or 0 if you haven't really started or have finished.
function percentOf(item) {
  const percent = publicView ? 0 : lastPlace(item)?.percent ?? 0;
  return percent >= 2 && percent <= 97 ? percent : 0;
}

// Scrolls to where you left off, until you scroll yourself.
function findPlace() {
  if (moved || !current) return;
  const last = lastPlace(current);
  if (!last || last.percent >= 98) return; // finished, so start over
  const block = $("#r-body").querySelectorAll(BLOCKS)[Math.floor(last.block)];
  if (!block) return scrollTo(0, last.percent / 100 * (document.documentElement.scrollHeight - innerHeight));
  const box = block.getBoundingClientRect();
  if (last.block < 1 && last.percent < 2) return;
  scrollTo(0, box.top + scrollY + (last.block % 1) * box.height - TOP);
}

history.scrollRestoration = "manual";
for (const type of ["wheel", "touchmove", "pointerdown", "keydown"]) {
  addEventListener(type, () => { moved = !!current; }, { passive: true });
}
// Pictures push the text down as they load.
$("#r-body").addEventListener("load", findPlace, true);
let placeFrame = 0;
addEventListener("scroll", () => {
  if (!current || placeFrame) return;
  placeFrame = requestAnimationFrame(() => {
    placeFrame = 0;
    if (!current || $("#reader").hidden) return;
    showPercent();
    if (moved) notePlace();
  });
}, { passive: true });
addEventListener("pagehide", sendPlace);
document.addEventListener("visibilitychange", () => document.hidden && sendPlace());

function closeArticle() {
  if (cameFromList) history.back();
  else location.hash = viewHash();
}

async function step(by) {
  const i = items.findIndex((x) => x.id === current.id);
  if (by > 0 && i >= items.length - 2) await loadMore();
  const next = items[i + by];
  // Replace, so Back returns to the list rather than through every article.
  if (next) location.replace("#/item/" + next.id);
}

const fullText = attempt(async ({ quiet = false } = {}) => {
  const item = current;
  if (!item?.url || item.full || item.loadingFull) return;
  if (publicView) {
    item.triedFull = true;
    return renderArticle();
  }
  item.loadingFull = true;
  if (!quiet) toast("Loading the full article");
  try {
    item.full = (await api("POST", `/items/${item.id}/full`)).full;
    fetch("/api/items/" + item.id).catch(() => {}); // so the offline copy has it too
    if (!quiet && current === item) renderArticle();
  } catch (e) {
    if (!quiet) throw e;
  } finally {
    item.triedFull = true;
    if (quiet && current === item) renderArticle();
  }
});

// ---- about: who wrote this, and was it AI?

function openAbout() {
  const item = current;
  if (!item || $("#about").open || !me?.owner) return;
  // Company blogs credit a person per post; show both.
  const author = item.author && !item.author.includes("@") ? item.author : "";
  $("#about-name").textContent = author || item.feedTitle;
  $("#about-source").hidden = true;
  $("#about-bio").textContent = "Looking them up";
  $("#ai").replaceChildren(el("p", { className: "hint", textContent: "Reading the article. This can take a minute." }));
  $("#about").showModal();
  const open = () => current === item; // ignore answers that arrive after moving on

  api("POST", `/items/${item.id}/writer`).then((w) => {
    if (!open()) return;
    $("#about-bio").textContent = w.bio || "Their site doesn't say much about them.";
    $("#about-source").href = w.source;
    $("#about-source").hidden = !w.source;
  }, (e) => { if (open()) $("#about-bio").textContent = e.message + "."; });

  api("POST", `/items/${item.id}/ai-check`).then((check) => {
    if (!open()) return;
    $("#ai").replaceChildren(...verdict(check));
    for (const it of [item, items.find((i) => i.id === item.id)]) if (it) it.looksAI = check.score > 75;
    $("#r-ai").hidden = !item.looksAI;
    updateRow(item.id);
  }, (e) => { if (open()) $("#ai").replaceChildren(el("p", { className: "error", textContent: e.message + "." })); });
}

// Wording is cautious on purpose. When tested with gemma4:12b, 14 of 14 human posts
// scored 20 or less, but so did 2 of 8 AI posts, and only 4 of those 8 passed 75.
// The label for articles the nightly check scored above 75 (see nightly.go).
function aiLabel(item) {
  return item.looksAI ? [" ", el("span", { className: "ai-label", textContent: "AI", title: "Reads like AI wrote it. A guess, not proof" })] : [];
}

function verdict({ score, reasons }) {
  const why = el("ul", {}, ...(reasons ?? []).map((r) => el("li", { textContent: r })));
  if (score < 0) return [el("strong", { textContent: "Can't tell" }), why];
  const words = score < 30 ? "No clear signs" : score <= 75 ? "Some signs of AI" : "Probably AI";
  const bar = el("meter", { min: 0, max: 100, value: score, ariaLabel: "Chance AI wrote this" });
  return [el("strong", { textContent: words }), el("span", { textContent: `${score}% AI` }), bar, why,
    el("p", { className: "hint", textContent: "A small AI model's guess. It misses a lot, so a low score doesn't prove a person wrote it." })];
}

// ---- feeds

function openFeeds() {
  if ($("#feeds").open || publicView) return;
  renderFeeds();
  $("#add-results").replaceChildren();
  $("#feeds").showModal();
  $("#links").focus();
}

function renderFeeds() {
  $("#export").hidden = !feeds.length;
  $("#feed-list").replaceChildren(...feeds.map((feed) => {
    const li = el("li");
    const edit = el("button", { textContent: "Edit", ariaLabel: "Edit " + feed.title, onclick: () => li.querySelector(".feed-edit") ? renderFeeds() : editFeed(feed, li) });
    li.append(el("div", { className: "feed-line" },
      el("a", { href: "#/feed/" + feed.id, textContent: feed.title || feed.url, onclick: () => $("#feeds").close() }),
      el("span", { textContent: feed.unread || "" }), edit));
    if (feed.error) li.append(el("p", { className: "error", textContent: "Last refresh failed: " + feed.error }));
    return li;
  }));
}

function editFeed(feed, li) {
  const input = el("input", { value: feed.title, ariaLabel: "Feed name" });
  const remove = el("button", { type: "button", textContent: "Remove" });
  const form = el("form", { className: "feed-edit feed-line" }, input, el("button", { textContent: "Save name" }), remove);
  form.onsubmit = attempt(async (e) => {
    e.preventDefault();
    await api("PATCH", "/feeds/" + feed.id, { title: input.value });
    await feedsChanged();
  });
  // Removing also deletes saved articles, so it takes a second press.
  remove.onclick = attempt(async () => {
    if (!remove.dataset.sure) {
      remove.dataset.sure = "yes";
      remove.textContent = "Really remove?";
      li.append(el("p", { className: "hint", textContent: "Its articles go too, including saved ones." }));
      return;
    }
    await api("DELETE", "/feeds/" + feed.id);
    await feedsChanged();
    toast(`Removed ${feed.title}`);
    if (view.feed === feed.id) location.hash = "#/";
  });
  li.append(form);
  input.select();
}

async function feedsChanged() {
  await loadFeeds();
  renderFeeds();
  if (!$("#list-page").hidden) await loadList();
}

async function addFeeds(text) {
  const button = $("#add-submit");
  const out = $("#add-results");
  if (!text.trim()) return $("#links").focus();
  button.disabled = true;
  button.textContent = "Adding";
  try {
    const results = await api("POST", "/feeds", text);
    const count = (list, word) => list.length === 1 ? `${word} ${list[0].title}.` : `${word} ${list.length} feeds.`;
    const failed = results.filter((r) => r.error);
    const added = results.filter((r) => r.new && !r.error);
    const known = results.filter((r) => !r.new && !r.error);
    out.replaceChildren();
    if (added.length) out.append(el("p", { textContent: count(added, "Added") }));
    if (known.length) out.append(el("p", { textContent: count(known, "Already following") }));
    for (const f of failed) out.append(el("p", { className: "error", textContent: `${f.url}: ${f.error}` }));
    $("#links").value = failed.map((f) => f.url).join("\n"); // left in place to fix
    await feedsChanged();
  } catch (e) {
    out.replaceChildren(el("p", { className: "error", textContent: e.message }));
  } finally {
    button.disabled = false;
    button.textContent = "Add feeds";
  }
}

const addFile = attempt(async (file) => {
  if (!file) return;
  openFeeds();
  await addFeeds(await file.text());
});

$("#add").onsubmit = (e) => { e.preventDefault(); addFeeds($("#links").value); };
$("#links").onkeydown = (e) => { if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) $("#add").requestSubmit(); };
$("#pick").onclick = () => $("#file").click();
$("#file").onchange = (e) => { addFile(e.target.files[0]); e.target.value = ""; };
$("#open-feeds").onclick = openFeeds;

for (const dialog of document.querySelectorAll("dialog")) {
  const close = dialog.querySelector("[data-close]");
  if (close) close.onclick = () => dialog.close();
  let pressed = null;
  dialog.onpointerdown = (e) => {
    const box = dialog.getBoundingClientRect();
    const inside = e.clientX >= box.left && e.clientX <= box.right && e.clientY >= box.top && e.clientY <= box.bottom;
    pressed = e.target === dialog && !inside;
  };
  dialog.onclick = () => { if (pressed) dialog.close(); pressed = null; };
}

// Drop an OPML file, a text file or a link anywhere.
const droppable = (e) => e.dataTransfer?.types.some((t) => t === "Files" || t === "text/uri-list");
let dragEnd;
addEventListener("dragover", (e) => {
  if (!droppable(e)) return;
  e.preventDefault();
  document.body.classList.add("dropping");
  clearTimeout(dragEnd);
  dragEnd = setTimeout(() => document.body.classList.remove("dropping"), 250);
});
addEventListener("drop", (e) => {
  if (!droppable(e)) return;
  e.preventDefault();
  const file = e.dataTransfer.files[0];
  const link = e.dataTransfer.getData("text/uri-list");
  if (file) addFile(file);
  else if (link) { openFeeds(); addFeeds(link); }
});

// ---- routing: #/ #/all #/all/week #/all/any/ai #/saved #/feed/3 #/item/12

function route() {
  const [, name = "", id, group] = location.hash.split("/");
  return { item: name === "item" ? Number(id) : 0, feed: name === "feed" ? Number(id) : 0, range: name === "all" && id in DAYS ? id : "", group: name === "all" && group || "", kind: ["all", "saved", "read"].includes(name) ? name : name === "feed" ? "all" : "unread" };
}

const viewHash = () => view.feed ? "#/feed/" + view.feed : view.kind === "unread" ? "#/" : view.kind === "all" ? allHash(view.range, view.group) : "#/" + view.kind;
const allHash = (range, group) => "#/all" + (range || group ? "/" + (range || "any") : "") + (group ? "/" + group : "");

const go = attempt(async () => {
  if (await signInPage()) return;
  if (location.hash.startsWith("#/join/")) return openJoin(location.hash.split("/")[2]);
  const sent = sendPlace();
  const left = current?.id;
  conversationFor = 0;
  const r = route();
  if (r.item) {
    if (!$("#list-page").hidden && items.length) cameFromList = true;
    try { return await openArticle(r.item); }
    catch (e) { location.replace(viewHash()); throw e; }
  }
  const back = !$("#reader").hidden; // returning from an article
  const sameView = r.kind === view.kind && r.feed === view.feed && r.range === view.range && r.group === view.group;
  current = null;
  if (updated) return location.reload(); // a new version is ready
  cameFromList = false;
  setSky(now());
  if (!sameView) { $("#continue").hidden = true; view = { kind: r.kind, feed: r.feed, range: r.range, group: r.group, q: "" }; hideSearch(); }
  renderSide();
  const show = () => {
    $("#reader").hidden = true;
    $("#r-media").replaceChildren(); // stops playback
    $("#list-page").hidden = false;
    showTools();
    if (back && sameView && items.length) scrollTo(0, listScroll);
  };
  back && document.startViewTransition ? document.startViewTransition(show) : show();
  if (back && sameView) {
    updateRow(left);
    Promise.resolve(sent).then(attempt(loadContinue));
  }
  // Coming back keeps the list as you left it; anything else reloads.
  if (!(back && sameView && items.length)) {
    if (!sameView) { items = []; $("#list").replaceChildren(); }
    await loadList();
    if (!sameView) scrollTo(0, 0);
  }
});

// ---- actions

let refreshing = false;
const refresh = attempt(async () => {
  if (refreshing || !me?.owner) return;
  refreshing = true;
  toast("Checking your feeds");
  try {
    const { added } = await api("POST", "/refresh");
    await loadFeeds();
    if (!current) await loadList();
    toast(added ? `${added} new` : "Nothing new");
  } finally {
    refreshing = false;
  }
});

const markAllRead = attempt(async () => {
  if ($("#do-read-all").hidden || current || publicView) return;
  const { ids } = await api("POST", "/read-all", { feed: view.feed, upToId: newestId, since: since(view) });
  const reload = async () => { await loadFeeds(); if (!current) await loadList(); };
  await reload();
  scrollTo(0, 0);
  toast(`Marked ${ids.length} read`, "Undo", attempt(async () => {
    await api("POST", "/items/state", { ids, read: false });
    await reload();
  }));
});

function showSearch() {
  $("#top").classList.add("searching");
  $("#search input").focus();
}

function hideSearch() {
  clearTimeout(searchTimer);
  $("#top").classList.remove("searching");
  $("#search input").value = "";
}

let searchTimer;
$("#search input").oninput = (e) => {
  clearTimeout(searchTimer);
  searchTimer = setTimeout(() => {
    view = { ...view, q: e.target.value.trim() };
    attempt(loadList)();
  }, 200);
};
$("#search input").onblur = (e) => { if (!e.target.value.trim()) cancelSearch(); };
$("#search").onsubmit = (e) => { e.preventDefault(); $("#search input").blur(); };

function cancelSearch() {
  clearTimeout(searchTimer);
  const had = view.q;
  view = { ...view, q: "" };
  hideSearch();
  if (had) attempt(loadList)();
}

// Follows your system until you pick a theme.
const systemDark = matchMedia("(prefers-color-scheme: dark)");
const isDark = () => document.documentElement.dataset.theme ? document.documentElement.dataset.theme === "dark" : systemDark.matches;

function showTheme() {
  const label = isDark() ? "Switch to light" : "Switch to dark";
  $("#do-theme").ariaLabel = label;
  $("#do-theme").title = label + " (t)";
  $("meta[name=theme-color]").content = isDark() ? "#171a2c" : "#f1f3fa"; // the phone's status bar
  $("#do-theme use").setAttribute("href", isDark() ? "#i-sun" : "#i-moon");
}

function toggleTheme() {
  const theme = isDark() ? "light" : "dark";
  const change = () => { document.documentElement.dataset.theme = theme; showTheme(); };
  remember.set("theme", theme);
  document.startViewTransition ? document.startViewTransition(change) : change();
}
systemDark.onchange = showTheme;
showTheme();

$("#do-search").onclick = showSearch;
$("#do-read-all").onclick = markAllRead;

const toggleSaved = (item) => item && setState(item, { saved: !item.saved });
$("#do-like").onclick = () => toggleSaved(current);
$("#do-about").onclick = $("#r-ai").onclick = openAbout;
$("#do-copy").onclick = () => copyLink(current);
$("#do-theme").onclick = toggleTheme;
$("#home").onclick = () => { if (location.hash.replace(/^#\/?/, "") === "") scrollTo({ top: 0, behavior: "smooth" }); };
// ---- keyboard

addEventListener("keydown", (e) => {
  if (e.metaKey || e.ctrlKey || e.altKey || document.querySelector("dialog[open]")) return;
  if (e.target.matches("input, textarea")) {
    if (e.key === "Escape" && e.target.closest("#search")) { cancelSearch(); e.target.blur(); }
    return;
  }
  const item = current ?? items[selected];
  const move = (by) => current ? attempt(step)(by) : select(Math.max(0, selected + by));
  const open = () => { if (!current && item) location.hash = "#/item/" + item.id; };
  const keys = {
    j: () => move(1),
    k: () => move(-1),
    o: open,
    h: () => current && closeArticle(),
    Escape: () => current ? closeArticle() : view.q && cancelSearch(),
    g: () => current ? scrollTo(0, 0) : (select(0), scrollTo(0, 0)),
    G: () => current ? scrollTo(0, document.body.scrollHeight) : select(items.length - 1),
    s: () => toggleSaved(item),
    m: () => item && setState(item, { read: !item.read }),
    A: () => !current && markAllRead(),
    f: () => fullText(),
    c: () => copyLink(item),
    i: openAbout,
    v: () => item?.url && window.open(item.url, "_blank", "noopener,noreferrer"),
    r: refresh,
    a: openFeeds,
    t: toggleTheme,
    "/": () => { if (!current) showSearch(); },
    "?": () => $("#help").showModal(),
    1: () => location.hash = "#/",
    2: () => location.hash = "#/saved",
    3: () => location.hash = "#/all",
    4: () => location.hash = "#/read",
    p: openTalk,
  };
  if (e.key === "Enter" && e.target === document.body) keys.Enter = open;
  if (!keys[e.key]) return;
  e.preventDefault();
  keys[e.key]();
});

// ---- start

addEventListener("hashchange", go);
// Pick up new articles when you come back to the tab after a while.
let hiddenAt = 0;
document.addEventListener("visibilitychange", attempt(async () => {
  if (document.hidden) { hiddenAt = now(); return; }
  if (now() - hiddenAt < 300) return;
  await sendWaiting().catch(() => {});
  await loadFeeds();
  if (!current && scrollY < 200) await loadList();
}));
setSky(now());
attempt(loadFeeds)().then(attempt(loadMe)).then(go).then(openShared);
addEventListener("online", () => sendWaiting().catch(() => {}));
sendWaiting().catch(() => {});

// A link shared to Dayline from another app goes to the add box.
function openShared() {
  const q = new URLSearchParams(location.search);
  const text = [q.get("shared-url"), q.get("shared-text")].filter(Boolean).join(" ");
  if (!text) return;
  history.replaceState(null, "", "/" + location.hash);
  openFeeds();
  $("#links").value = text.match(/https?:\/\/\S+/)?.[0] ?? text;
}

// ---- friends: who's here, chat, and comments on articles

const count = (n, thing) => `${n} ${thing}${n === 1 ? "" : "s"}`;
const together = () => me && me.people.length > 1; // there's nobody to talk to until you invite someone

async function loadMe() {
  if (publicView) return;
  me = await api("GET", "/me");
  document.documentElement.classList.toggle("friend", !me.owner);
  await loadThreads();
}

async function loadThreads() {
  if (!together()) return;
  const before = new Map(threads.map((t) => [t.id, t.last]));
  threads = await api("GET", "/threads");
  $("#talk-dot").hidden = !threads.some((t) => t.unread);
  renderThreads();
  // Bring whatever conversation is on screen up to date.
  for (const t of threads) {
    if (before.get(t.id) === t.last) continue;
    if (t.id === 0 && chatOpen()) await loadMessages($("#chat"), 0);
    if (t.id === current?.id) await loadMessages($("#conversation .messages"), t.id);
  }
}

setInterval(() => { if (!document.hidden && !offline) loadThreads().catch(() => {}); }, 15000);

async function loadMessages(box, thread) {
  const comments = await api("GET", "/threads/" + thread);
  const atEnd = box.scrollHeight - box.scrollTop - box.clientHeight < 60;
  let last = null;
  box.replaceChildren(...comments.map((c) => {
    const head = el("p", { className: "who" }, el("b", { textContent: c.name }), " ", el("time", { textContent: when(c.at) }));
    if (c.userId === me.id || me.owner) {
      head.append(el("button", { textContent: "Delete", onclick: attempt(async (e) => {
        if (e.target.textContent === "Delete") { e.target.textContent = "Really delete?"; return; }
        await api("DELETE", "/comments/" + c.id);
        await loadMessages(box, thread);
        await loadThreads();
      }) }));
    }
    // One heading for a run of messages from the same person.
    const same = last && last.userId === c.userId && c.at - last.at < 300;
    last = c;
    return el("div", { className: "message" + (same ? " same" : "") }, head, el("p", { className: "text", textContent: c.text }));
  }));
  if (atEnd || box.id === "chat") box.scrollTop = box.scrollHeight;
  const t = threads.find((x) => x.id === thread);
  if (t) t.unread = 0; // the server marks them seen too
  $("#talk-dot").hidden = !threads.some((x) => x.unread);
  return comments.length;
}

function when(unix) {
  const ago = now() - unix;
  if (ago < 60) return "now";
  if (ago < 3600) return Math.floor(ago / 60) + "m";
  return dayName(unix) === "Today" ? clock(unix) : `${dayName(unix)}, ${clock(unix)}`;
}

// Sends what's typed in a form. Enter sends in the chat; comments need the button or Ctrl+Enter.
function sayForm(form, box, thread, enterSends) {
  const field = form.querySelector("textarea");
  form.onsubmit = attempt(async (e) => {
    e.preventDefault();
    const text = field.value.trim();
    if (!text) return field.focus();
    const id = thread();
    await api("POST", "/threads/" + id, { text });
    field.value = "";
    field.style.height = "";
    const n = await loadMessages(box, id);
    const item = items.find((i) => i.id === id);
    if (item) { item.comments = n; updateRow(id); }
    await loadThreads();
  });
  field.onkeydown = (e) => {
    if (e.key === "Enter" && !e.isComposing && (e.metaKey || e.ctrlKey || (enterSends && !e.shiftKey))) {
      e.preventDefault();
      form.requestSubmit();
    }
  };
  field.oninput = () => { field.style.height = "auto"; field.style.height = Math.min(field.scrollHeight, 180) + "px"; };
}
sayForm($("#chat-say"), $("#chat"), () => 0, matchMedia("(hover: hover)").matches);
sayForm($("#conversation form"), $("#conversation .messages"), () => current.id, false);

let conversationFor = 0;
function showConversation() {
  $("#conversation").hidden = !together();
  if (!together() || conversationFor === current.id) return; // drawn again, but still the same article
  conversationFor = current.id;
  $("#conversation .messages").replaceChildren();
  $("#conversation textarea").value = "";
  attempt(loadMessages)($("#conversation .messages"), current.id);
}

// ---- friends: the panel

let talkTab = "chat";
const chatOpen = () => $("#talk").open && talkTab === "chat" && together();

function openTalk() {
  if (!me || $("#talk").open) return;
  $("#invite-link").hidden = true;
  $("#talk").showModal();
  showTab(together() ? talkTab : "people");
  attempt(async () => { await loadMe(); showTab(together() ? talkTab : "people"); })();
}

function showTab(tab) {
  talkTab = tab;
  $("#talk-tabs").hidden = !together();
  for (const b of document.querySelectorAll("#talk-tabs button")) b.setAttribute("aria-pressed", b.dataset.tab === tab);
  for (const p of document.querySelectorAll("#talk [data-pane]")) p.hidden = p.dataset.pane !== tab;
  if (chatOpen()) attempt(loadMessages)($("#chat"), 0);
  if (tab === "articles") renderThreads();
  if (tab === "people") renderPeople();
}

function renderThreads() {
  const list = threads.filter((t) => t.id);
  $("#threads").replaceChildren(...list.map((t) => el("li", {},
    el("a", { href: "#/item/" + t.id, className: t.unread ? "new" : "", onclick: () => $("#talk").close() },
      el("b", { textContent: t.title }), el("span", { textContent: `${t.name}: ${t.text}` }), el("time", { textContent: when(t.at) })))));
  if (!list.length) $("#threads").append(el("li", { className: "hint", textContent: "Comments on articles show up here. Open one and scroll to the end to start." }));
}

function renderPeople() {
  $("#invite").hidden = !me.owner;
  $("#github-setup").hidden = !me.owner || !me.address || me.ways.includes("github");
  $("#people").replaceChildren(...me.people.map((p) => {
    const mine = p.id === me.id;
    const li = el("li");
    const line = el("div", { className: "feed-line" }, el("b", { textContent: mine ? p.name + " (you)" : p.name }));
    if (p.id !== 1 && me.owner) line.append(el("span", { textContent: p.seen ? "here " + when(p.seen) : "hasn't joined yet" }));
    if (!mine && (me.owner || p.id === 1)) line.append(el("button", { textContent: count(p.feeds, "feed"), onclick: attempt(() => showFeeds(p, li)) }));
    if (me.owner && !mine) {
      line.append(el("button", { textContent: "New link", onclick: attempt(async () => showLink((await api("POST", `/people/${p.id}/link`)).token, inviteHint(p.name))) }));
      line.append(el("button", { textContent: "Remove", onclick: attempt(async (e) => {
        if (e.target.textContent === "Remove") {
          e.target.textContent = "Really remove?";
          li.append(el("p", { className: "hint", textContent: "Signs them out and deletes their comments." }));
          return;
        }
        await api("DELETE", "/people/" + p.id);
        await loadMe();
        showTab("people");
      }) }));
    }
    if (mine && !me.owner) {
      if (!me.ways.length) line.append(el("button", { textContent: "Use on another device", onclick: attempt(async () => showLink((await api("POST", "/me/link")).token, "Open this on your other device. It works once, for a week. Don't share it: it signs in as you.")) }));
      line.append(el("button", { textContent: "Sign out", onclick: attempt(async () => { await fetch("/api/leave", { method: "POST" }); await startOver(); }) }));
    }
    li.append(line);
    return li;
  }));
}

async function showFeeds(person, li) {
  const open = li.querySelector("ul");
  if (open) return open.remove();
  const theirs = await api("GET", `/people/${person.id}/feeds`);
  li.append(el("ul", {}, ...theirs.map((f) => {
    const add = el("button", { textContent: f.following ? "Following" : "Add", disabled: f.following });
    add.onclick = attempt(async () => {
      await api("POST", `/people/${person.id}/feeds/${f.id}`);
      add.textContent = "Following";
      add.disabled = true;
      await loadFeeds();
      if (!current) await loadList();
    });
    return el("li", { className: "feed-line" }, el("a", { textContent: f.title }), add);
  })));
  if (!theirs.length) li.querySelector("ul").append(el("li", { className: "hint", textContent: "No feeds yet." }));
}

function inviteHint(name) {
  const names = me.ways.map((w) => ({ google: "Google", github: "GitHub" })[w]).join(" or ");
  return names ? `Send this to ${name}. They'll sign in with ${names}. It works once, for a week.` : `Send this to ${name}. It signs them in once, and works for a week.`;
}

function showLink(token, hint) {
  const link = `${me.address || location.origin}/#/join/${token}`;
  const box = $("#invite-link");
  box.hidden = false;
  box.querySelector("p").textContent = hint;
  const field = box.querySelector("input");
  field.value = link;
  const button = box.querySelector("button");
  const phone = navigator.share && matchMedia("(pointer: coarse)").matches;
  button.textContent = phone ? "Share" : "Copy";
  button.onclick = attempt(async () => {
    if (phone) return navigator.share({ title: "Dayline", url: link }).catch(() => {});
    field.select();
    toast(await copyText(link, $("#talk")) ? "Link copied" : "Couldn't copy. Select the link and copy it yourself");
  });
  field.onfocus = () => field.select();
  box.scrollIntoView({ block: "nearest" });
}

$("#invite").onsubmit = attempt(async (e) => {
  e.preventDefault();
  const name = $("#invite-name").value.trim();
  if (!name) return $("#invite-name").focus();
  const { token } = await api("POST", "/people", { name });
  $("#invite-name").value = "";
  await loadMe();
  showTab("people");
  showLink(token, inviteHint(name));
});
$("#open-talk").onclick = openTalk;
$("#sign-in").onclick = () => openJoin("");
for (const b of document.querySelectorAll("#talk-tabs button")) b.onclick = () => showTab(b.dataset.tab);

// ---- friends: accepting an invitation

function openJoin(token) {
  if (!publicView) {
    location.replace("#/");
    return toast(me?.owner ? "That link is for a friend. Send it to them" : "You're already signed in");
  }
  if (token) { // just arrived, so show the articles behind the question
    view = { kind: "all", feed: 0, range: "", group: "", q: "" };
    renderSide();
    attempt(loadList)();
  }
  const box = $("#join");
  const error = box.querySelector(".error");
  $("#join-title").textContent = token ? "Join Dayline" : "Sign in";
  $("#join-account").hidden = !ways.length;
  $("#join-account p").textContent = token ? "You've been invited. Sign in to get your own feeds and favorites." : "For people who've been invited.";
  box.querySelector("form").hidden = ways.length > 0;
  for (const way of ["google", "github"]) {
    $(`#${way}-link`).hidden = !ways.includes(way);
    $(`#${way}-link`).href = `/auth/${way}?invite=${encodeURIComponent(token)}`;
  }
  box.querySelector("form").onsubmit = async (e) => {
    e.preventDefault();
    try {
      await api("POST", "/join", { token, name: $("#join-name").value });
      await startOver();
    } catch (err) {
      error.textContent = err.message + ".";
      error.hidden = false;
    }
  };
  box.onclose = () => { if (location.hash.startsWith("#/join/")) location.replace("#/"); };
  box.showModal();
  if (!ways.length) $("#join-name").focus();
}

// Where Google sends people back to (see google.go).
async function signInPage() {
  switch (location.hash) {
    case "#/signed-in":
      await startOver();
      return true;
    case "#/not-invited":
      toast("That account isn't invited yet. Ask for a link");
      break;
    case "#/github-ready":
      toast("Friends can now sign in with GitHub");
      break;
    case "#/github-failed":
      toast("GitHub setup didn't finish. Try again");
      break;
    case "#/sign-in-failed":
      toast("Couldn't sign you in. Try again");
      break;
    default:
      return false;
  }
  location.replace("#/");
  return true;
}

// Forgets everything saved for whoever was here before, and reloads.
async function startOver() {
  remember.set("waiting", "{}");
  remember.set("places", "[]");
  try { await caches.delete("dayline-data"); } catch {}
  history.replaceState(null, "", "/");
  location.reload();
}

// ---- app: install, offline and updates (HTTPS only; browsers don't allow it otherwise)

let updated = false;
if (navigator.serviceWorker) {
  const firstVisit = !navigator.serviceWorker.controller;
  // Browsers put off checking for a new version, so check on every open.
  const check = () => navigator.serviceWorker.register("/sw.js").then((r) => r.update()).catch(() => {});
  check();
  document.addEventListener("visibilitychange", () => document.hidden || check());
  navigator.serviceWorker.addEventListener("controllerchange", () => {
    if (firstVisit) return saveForOffline();
    updated = true;
    if (!current && !$("dialog[open]")) location.reload();
  });
}

let installPrompt;
addEventListener("beforeinstallprompt", (e) => {
  e.preventDefault();
  installPrompt = e;
  $("#install").hidden = false;
});
$("#install").onclick = () => { installPrompt?.prompt(); $("#install").hidden = true; };

// On phones the toolbars step aside as you read down, and return as you scroll up.
let lastY = 0;
addEventListener("scroll", () => {
  if (Math.abs(scrollY - lastY) < 8) return;
  document.body.classList.toggle("scrolled", scrollY > lastY && scrollY > 80);
  lastY = scrollY;
}, { passive: true });
