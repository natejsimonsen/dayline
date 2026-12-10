// The list of articles, the side toolbar, and Continue reading.
import { state } from "./state.js";
import { $, $$, el, icon, attempt, toast, count, dayName, clock, now } from "./dom.js";
import { api, keepForLater, withWaiting } from "./api.js";
import { sky } from "./sky.js";
import { percentOf, finish } from "./place.js";
import { allHash } from "./router.js";
import { showTools } from "./reader.js";
import { openFeeds } from "./feeds.js";

export async function loadFeeds() {
  [state.feeds, state.groups] = await Promise.all([api("GET", "/feeds"), api("GET", "/groups")]);
  showCount();
}

export function showCount() {
  const n = state.feeds.reduce((sum, f) => sum + f.unread, 0);
  document.title = n ? `Dayline (${n})` : "Dayline";
  renderSide();
}

const NAMES = { unread: "", saved: "Favorites", read: "Read", all: "", listen: "Listen" };

export function renderSide() {
  const { view, page } = state;
  const mark = (a, on) => on ? a.setAttribute("aria-current", "page") : a.removeAttribute("aria-current");
  for (const a of $$("#side [data-view]")) {
    mark(a, page === "inbox" ? a.dataset.view === "inbox" : !view.feed && a.dataset.view === view.kind);
  }
  // Home needs no label; the others say where you are.
  $("#crumb").textContent = view.feed ? state.feeds.find((f) => f.id === view.feed)?.title ?? "" : NAMES[view.kind];
  const all = view.kind === "all" && !view.feed;
  $("#ranges").hidden = !all;
  for (const a of $$("#ranges a")) {
    a.href = allHash(a.dataset.range, view.group);
    mark(a, a.dataset.range === view.range);
  }
  $("#groups").hidden = !all || !state.groups.length;
  $("#groups").replaceChildren(...state.groups.map((g) => {
    const on = g.id === view.group;
    const a = el("a", { href: allHash(view.range, on ? "" : g.id), textContent: g.name });
    mark(a, on);
    return a;
  }));
}

// item.saved is what the interface calls a favorite.
export async function setState(item, change) {
  if (state.publicView) return;
  const before = { read: item.read, saved: item.saved };
  const apply = (next) => {
    const wasRead = item.read;
    Object.assign(item, next);
    const feed = state.feeds.find((f) => f.id === item.feedId);
    if (feed) feed.unread += Number(wasRead) - Number(item.read);
    const inList = state.items.find((i) => i.id === item.id);
    if (inList && inList !== item) Object.assign(inList, next);
    showCount();
    updateRow(item.id);
    if (state.current?.id === item.id) showTools();
  };
  apply(change);
  try { await api("POST", "/items/state", { ids: [item.id], ...change }); }
  catch (e) {
    if (e.offline) return keepForLater(item.id, change);
    apply(before);
    toast(e.message);
  }
}

export const toggleSaved = (item) => item && setState(item, { saved: !item.saved });

export async function loadList() {
  const mine = ++state.loading;
  const data = await api("GET", "/items?" + listParams());
  if (mine !== state.loading) return;
  ({ items: state.items, more: state.more, newestId: state.newestId } = data);
  state.items.forEach(withWaiting);
  state.selected = -1;
  renderList();
  attempt(loadContinue)().then(saveForOffline);
}

export async function loadMore() {
  if (!state.more || !state.items.length) return;
  state.more = false;
  const mine = state.loading;
  const last = state.items.at(-1);
  try {
    const data = await api("GET", `/items?${listParams()}&beforeTime=${last.published}&beforeId=${last.id}`);
    if (mine !== state.loading) return;
    state.items.push(...data.items.map(withWaiting));
    state.more = data.more;
    renderList();
  } catch (e) {
    if (mine === state.loading) state.more = true;
    throw e;
  }
}

// Searching from Unread looks through everything.
export const listParams = (v = state.view) => new URLSearchParams({
  view: v.q && v.kind === "unread" ? "all" : v.kind, feed: v.feed, range: v.range, group: v.group ?? "", since: since(v), q: v.q,
});

export const DAYS = { today: 0, week: 7, month: 30, year: 365 };
export function since({ range }) {
  if (!range) return 0;
  if (range === "today") return new Date().setHours(0, 0, 0, 0) / 1000; // since midnight
  return Math.floor(now() - DAYS[range] * 86400);
}

// Mark all read only makes sense for lists of unread articles in date order.
const canReadAll = () => !["saved", "listen", "read"].includes(state.view.kind) && !state.view.q && !state.view.group;

export function renderList() {
  const { items, view } = state;
  const list = $("#list");
  $("#do-read-all").hidden = !canReadAll() || !items.some((i) => !i.read);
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
  select(state.selected, false);
}

export function updateRow(id) {
  const row = document.querySelector(`.row[data-id="${Number(id)}"]`);
  const item = state.items.find((i) => i.id === id);
  if (!row || !item) return;
  row.classList.toggle("read", item.read);
  row.querySelector(".title").textContent = item.title;
  const percent = percentOf(item);
  const notes = [percent && percent + "% read", item.comments && count(item.comments, "comment"), item.feedTitle];
  const source = row.querySelector(".source");
  source.textContent = notes.filter(Boolean).join(", ");
  if (item.listen === "ready") source.append(icon("listen"));
  if (item.saved) source.append(el("span", { className: "heart" }, icon("heart")));
  row.querySelector(".title").append(...aiLabel(item));
}

export function select(i, scroll = true) {
  document.querySelector(".row.selected")?.classList.remove("selected");
  state.selected = state.items.length ? Math.min(i, state.items.length - 1) : -1;
  if (state.selected < 0) return;
  const row = $$(".row")[state.selected];
  row.classList.add("selected");
  if (scroll) row.scrollIntoView({ block: "center", behavior: "instant" });
  if (state.selected > state.items.length - 8) attempt(loadMore)();
}

function emptyState() {
  const { view } = state;
  const box = (title, text, ...rest) => el("div", { className: "empty" }, el("h2", { textContent: title }), el("p", { textContent: text }), ...rest);
  if (!state.feeds.length && view.kind !== "read") {
    return box("Follow the sites you like", "Paste links or upload a file of feeds. New articles gather here, newest first.",
      el("button", { className: "primary", textContent: "Add feeds", onclick: openFeeds }));
  }
  if (view.q) return box("No matches", `Nothing in your articles mentions “${view.q}”.`);
  if (view.kind === "read") return box("Nothing read yet", "Articles you open are kept here, so you can find them again.");
  if (view.kind === "saved") return box("No favorites yet", "Press Like while reading an article and it stays here.");
  if (view.kind === "listen") return box("Nothing to listen to yet", "Today's articles are read aloud as they arrive. Each takes a few minutes.");
  if (view.kind === "unread") return box("You're caught up", "New articles appear here as your feeds publish them.",
    el("a", { className: "primary", href: "#/all", textContent: "See all articles" }));
  if (view.group) return box("Nothing in this group", view.range ? "Try a longer stretch." : "New articles are sorted into groups after they arrive.");
  if (view.range) return box(view.range === "today" ? "Nothing yet today" : `Nothing this past ${view.range}`, "Try a longer stretch.");
  return box("No articles yet", "They'll appear after the next refresh.");
}

// With the app installed or opened over HTTPS, fetching an article also saves it
// for offline reading (see sw.js). This does that ahead of time.
let saving = false;
export async function saveForOffline() {
  if (saving || state.offline || !navigator.serviceWorker?.controller) return;
  saving = true;
  try {
    const lists = ["unread", "saved", "all", "read", "reading"].map((kind) => listParams({ kind, feed: 0, range: "", q: "" }));
    for (const path of ["/api/feeds", ...lists.map((l) => "/api/items?" + l)]) await fetch(path);
    for (const item of [...state.resumes.slice(0, 3), ...state.items.slice(0, 40)]) {
      const path = "/api/items/" + item.id;
      if (!(await caches.match(path))) await fetch(path);
    }
  } catch {} finally { saving = false; }
}

// ---- Continue reading

export async function loadContinue() {
  const { view } = state;
  const wanted = view.kind === "unread" && !view.q && !state.publicView;
  state.resumes = wanted ? (await api("GET", "/items?" + listParams({ kind: "reading", feed: 0, range: "", q: "" }))).items : [];
  renderContinue();
}

export function renderContinue() {
  const { view } = state;
  // Places this browser knows about may be newer than the server's.
  const shown = state.publicView || view.kind !== "unread" || view.q ? [] : state.resumes.filter((item) => percentOf(withWaiting(item))).slice(0, 3);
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

// Wording is cautious on purpose. When tested with gemma4:12b, 14 of 14 human posts
// scored 20 or less, but so did 2 of 8 AI posts, and only 4 of those 8 passed 75.
// The label is for articles the nightly check scored above 75.
export function aiLabel(item) {
  return item.looksAI ? [" ", el("span", { className: "ai-label", textContent: "AI", title: "Reads like AI wrote it. A guess, not proof" })] : [];
}

export const markAllRead = attempt(async () => {
  if ($("#do-read-all").hidden || state.current || state.publicView) return;
  const { ids } = await api("POST", "/read-all", { feed: state.view.feed, upToId: state.newestId, since: since(state.view) });
  const reload = async () => { await loadFeeds(); if (!state.current) await loadList(); };
  await reload();
  scrollTo(0, 0);
  toast(`Marked ${ids.length} read`, "Undo", attempt(async () => {
    await api("POST", "/items/state", { ids, read: false });
    await reload();
  }));
});

let refreshing = false;
export const refresh = attempt(async () => {
  if (refreshing || !state.me?.owner) return;
  refreshing = true;
  toast("Checking your feeds");
  try {
    const { added } = await api("POST", "/refresh");
    await loadFeeds();
    if (!state.current) await loadList();
    toast(added ? `${added} new` : "Nothing new");
  } finally {
    refreshing = false;
  }
});

export function initList() {
  new IntersectionObserver(([e]) => e.isIntersecting && attempt(loadMore)(), { rootMargin: "800px" }).observe($("#sentinel"));
  $("#do-read-all").onclick = markAllRead;
}
