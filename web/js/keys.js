// Keyboard shortcuts. Press ? in the app for the list.
import { state } from "./state.js";
import { $, attempt } from "./dom.js";
import { select, setState, toggleSaved, markAllRead, refresh } from "./list.js";
import { closeArticle, step, fullText, copyLink, openAbout } from "./reader.js";
import { cancelSearch, showSearch } from "./search.js";
import { openFeeds } from "./feeds.js";
import { openPeople } from "./people.js";
import { toggleTheme } from "./theme.js";
import { listen } from "./audio.js";

export function initKeys() {
  addEventListener("keydown", (e) => {
    if (e.metaKey || e.ctrlKey || e.altKey || document.querySelector("dialog[open]")) return;
    if (e.target.matches("input, textarea")) {
      if (e.key === "Escape" && e.target.closest("#search")) { cancelSearch(); e.target.blur(); }
      return;
    }
    const { current, items } = state;
    const item = current ?? items[state.selected];
    const move = (by) => current ? attempt(step)(by) : select(Math.max(0, state.selected + by));
    const open = () => { if (!current && item) location.hash = "#/item/" + item.id; };
    const keys = {
      j: () => move(1),
      k: () => move(-1),
      o: open,
      h: () => current && closeArticle(),
      Escape: () => current ? closeArticle() : state.view.q && cancelSearch(),
      g: () => current ? scrollTo(0, 0) : (select(0), scrollTo(0, 0)),
      G: () => current ? scrollTo(0, document.body.scrollHeight) : select(items.length - 1),
      s: () => toggleSaved(item),
      m: () => item && setState(item, { read: !item.read }),
      A: () => !current && markAllRead(),
      f: () => fullText(),
      c: () => copyLink(item),
      i: openAbout,
      l: () => listen(),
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
      5: () => location.hash = "#/listen",
      n: () => { if (!state.publicView) location.hash = "#/inbox"; },
      p: openPeople,
    };
    if (e.key === "Enter" && e.target === document.body) keys.Enter = open;
    if (!keys[e.key]) return;
    e.preventDefault();
    keys[e.key]();
  });
}
