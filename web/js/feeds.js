// The Feeds panel: adding, renaming and removing feeds.
import { state } from "./state.js";
import { $, $$, el, attempt, toast } from "./dom.js";
import { api } from "./api.js";
import { loadFeeds, loadList } from "./list.js";

export function openFeeds() {
  if ($("#feeds").open || state.publicView) return;
  renderFeeds();
  $("#add-results").replaceChildren();
  $("#feeds").showModal();
  $("#links").focus();
}

function renderFeeds() {
  $("#export").hidden = !state.feeds.length;
  $("#feed-list").replaceChildren(...state.feeds.map((feed) => {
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
    if (state.view.feed === feed.id) location.hash = "#/";
  });
  li.append(form);
  input.select();
}

async function feedsChanged() {
  await loadFeeds();
  renderFeeds();
  if (state.page === "list") await loadList();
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

// A link shared to Dayline from another app goes to the add box.
export function openShared() {
  const q = new URLSearchParams(location.search);
  const text = [q.get("shared-url"), q.get("shared-text")].filter(Boolean).join(" ");
  if (!text) return;
  history.replaceState(null, "", "/" + location.hash);
  openFeeds();
  $("#links").value = text.match(/https?:\/\/\S+/)?.[0] ?? text;
}

export function initFeeds() {
  $("#add").onsubmit = (e) => { e.preventDefault(); addFeeds($("#links").value); };
  $("#links").onkeydown = (e) => { if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) $("#add").requestSubmit(); };
  $("#pick").onclick = () => $("#file").click();
  $("#file").onchange = (e) => { addFile(e.target.files[0]); e.target.value = ""; };
  $("#open-feeds").onclick = openFeeds;

  // Drop an OPML file, a text file or a link anywhere.
  const droppable = (e) => e.dataTransfer?.types.some((t) => t === "Files" || t === "text/uri-list");
  let dragEnd;
  addEventListener("dragover", (e) => {
    if (!droppable(e) || state.publicView) return;
    e.preventDefault();
    document.body.classList.add("dropping");
    clearTimeout(dragEnd);
    dragEnd = setTimeout(() => document.body.classList.remove("dropping"), 250);
  });
  addEventListener("drop", (e) => {
    if (!droppable(e) || state.publicView) return;
    e.preventDefault();
    const file = e.dataTransfer.files[0];
    const link = e.dataTransfer.getData("text/uri-list");
    if (file) addFile(file);
    else if (link) { openFeeds(); addFeeds(link); }
  });
}

// Every dialog closes with its Close button or a click outside it.
export function initDialogs() {
  for (const dialog of $$("dialog")) {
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
}
