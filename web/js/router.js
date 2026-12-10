// Routing: #/ #/all #/all/week #/all/any/ai #/saved #/read #/listen #/inbox
// #/feed/3 #/item/12, and #/item/12/34 for comment 34 on article 12.
import { state } from "./state.js";
import { $, attempt, now, transition } from "./dom.js";
import { setSky } from "./sky.js";
import { sendPlace } from "./place.js";
import { DAYS, loadList, loadContinue, renderSide, updateRow } from "./list.js";
import { openArticle, showTools } from "./reader.js";
import { hideSearch } from "./search.js";
import { openJoin, signInPage } from "./people.js";
import { openInbox } from "./inbox.js";

const KINDS = ["all", "saved", "read", "listen"];

export function route() {
  const [, name = "", id, extra] = location.hash.split("/");
  return {
    item: name === "item" ? Number(id) : 0,
    note: name === "item" ? Number(extra) || 0 : 0,
    inbox: name === "inbox",
    feed: name === "feed" ? Number(id) : 0,
    range: name === "all" && id in DAYS ? id : "",
    group: name === "all" && extra || "",
    kind: KINDS.includes(name) ? name : name === "feed" ? "all" : "unread",
  };
}

export const allHash = (range, group) => "#/all" + (range || group ? "/" + (range || "any") : "") + (group ? "/" + group : "");
export const viewHash = () => {
  const { view } = state;
  if (view.feed) return "#/feed/" + view.feed;
  if (view.kind === "unread") return "#/";
  if (view.kind === "all") return allHash(view.range, view.group);
  return "#/" + view.kind;
};

// Shows one of the three pages: the list, an article, or the inbox.
export function showPage(page) {
  state.page = page;
  $("#list-page").hidden = page !== "list";
  $("#reader").hidden = page !== "reader";
  $("#inbox-page").hidden = page !== "inbox";
  if (page !== "reader") $("#r-media").replaceChildren(); // stops a podcast; Listen plays on
  showTools();
}

export const go = attempt(async () => {
  if (await signInPage()) return;
  if (location.hash.startsWith("#/join/")) return openJoin(location.hash.split("/")[2]);
  const sent = sendPlace();
  const left = state.current?.id;
  const r = route();
  if (r.item) {
    if (state.page === "list" && state.items.length) state.cameFromList = true;
    try { return await openArticle(r.item); }
    catch (e) { location.replace(viewHash()); throw e; }
  }
  const back = state.page === "reader"; // returning from an article
  state.current = null;
  if (state.updated && $("#player").hidden) return location.reload(); // a new version is ready
  state.cameFromList = false;
  setSky(now());
  if (r.inbox) {
    showPage("inbox");
    renderSide();
    scrollTo(0, 0);
    return openInbox();
  }
  const { view } = state;
  const sameView = r.kind === view.kind && r.feed === view.feed && r.range === view.range && r.group === view.group;
  if (!sameView) {
    $("#continue").hidden = true;
    state.view = { kind: r.kind, feed: r.feed, range: r.range, group: r.group, q: "" };
    hideSearch();
  }
  const show = () => {
    showPage("list");
    renderSide();
    if (back && sameView && state.items.length) scrollTo(0, state.listScroll);
  };
  back ? transition(show) : show();
  if (back && sameView) {
    updateRow(left);
    Promise.resolve(sent).then(attempt(loadContinue));
  }
  // Coming back keeps the list as you left it; anything else reloads.
  if (!(back && sameView && state.items.length)) {
    if (!sameView) { state.items = []; $("#list").replaceChildren(); }
    await loadList();
    if (!sameView) scrollTo(0, 0);
  }
});
