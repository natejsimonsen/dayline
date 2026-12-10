// Searching the list.
import { state } from "./state.js";
import { $, attempt } from "./dom.js";
import { loadList } from "./list.js";

let timer;

export function showSearch() {
  $("#top").classList.add("searching");
  $("#search input").focus();
}

export function hideSearch() {
  clearTimeout(timer);
  $("#top").classList.remove("searching");
  $("#search input").value = "";
}

export function cancelSearch() {
  clearTimeout(timer);
  const had = state.view.q;
  state.view = { ...state.view, q: "" };
  hideSearch();
  if (had) attempt(loadList)();
}

export function initSearch() {
  $("#search input").oninput = (e) => {
    clearTimeout(timer);
    timer = setTimeout(() => {
      state.view = { ...state.view, q: e.target.value.trim() };
      attempt(loadList)();
    }, 200);
  };
  $("#search input").onblur = (e) => { if (!e.target.value.trim()) cancelSearch(); };
  $("#search").onsubmit = (e) => { e.preventDefault(); $("#search input").blur(); };
  $("#do-search").onclick = showSearch;
}
