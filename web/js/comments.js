// Comments on articles: threads at the end, and notes on highlighted text.
// There's no general chat; every comment belongs to an article.
import { state, together } from "./state.js";
import { $, $$, el, attempt, when, sure, growing } from "./dom.js";
import { api } from "./api.js";
import { BLOCKS, blocks, setMoved } from "./place.js";
import { updateRow } from "./list.js";
import { route } from "./router.js";
import { refreshInbox } from "./inbox.js";

const MAX_QUOTE = 1000;
let comments = []; // the open article's, oldest first
let loadedFor = 0; // which article they're for

const canComment = () => together() && !state.publicView;

// Called each time the article is drawn, which also happens when its full text arrives.
export function showComments() {
  const item = state.current;
  $("#conversation").hidden = !canComment();
  if (!canComment()) return;
  if (loadedFor === item.id) {
    renderMarks();
    return;
  }
  loadedFor = item.id;
  comments = [];
  $("#threads").replaceChildren();
  $("#conversation form textarea").value = "";
  attempt(loadComments)(item);
}

async function loadComments(item) {
  const list = await api("GET", `/items/${item.id}/comments`);
  if (state.current?.id !== item.id) return;
  comments = list;
  item.comments = list.length;
  updateRow(item.id);
  renderThreads();
  renderMarks();
  refreshInbox(); // opening them marked them seen
  const note = route().note;
  if (note) revealNote(note);
}

export async function postComment(itemId, body) {
  const text = body.text.trim();
  if (!text) throw new Error("Write something first");
  const made = await api("POST", `/items/${itemId}/comments`, { ...body, text });
  if (state.current?.id === itemId) {
    loadedFor = 0;
    await loadComments(state.current);
  }
  refreshInbox();
  return made;
}

// ---- threads: each top-level comment, with every reply under it

const rootOf = (c) => {
  const byId = new Map(comments.map((x) => [x.id, x]));
  let at = c;
  for (let hops = 0; at.parentId && byId.has(at.parentId) && hops < 50; hops++) at = byId.get(at.parentId);
  return at;
};

function renderThreads() {
  const roots = comments.filter((c) => rootOf(c) === c);
  $("#threads").replaceChildren(...roots.map((root) => {
    const replies = comments.filter((c) => c !== root && rootOf(c) === root);
    const thread = el("div", { className: "thread", id: "c-" + root.id });
    if (root.quote) {
      thread.append(el("button", { className: "quote", title: "Show it in the article", textContent: root.quote, onclick: () => showMark(root.id) }));
    }
    thread.append(message(root), el("div", { className: "replies" }, ...replies.map(message)));
    const reply = el("button", { className: "reply", textContent: "Reply" });
    reply.onclick = () => {
      reply.hidden = true;
      thread.append(replyForm(root, () => { reply.hidden = false; }));
      thread.querySelector("textarea").focus();
    };
    thread.append(reply);
    return thread;
  }));
}

function message(c) {
  const head = el("p", { className: "who" }, el("b", { textContent: c.name }), " ", el("time", { textContent: when(c.at) }));
  if (c.userId === state.me.id || state.me.owner) {
    head.append(sure("Delete", "Really delete?", async () => {
      await api("DELETE", "/comments/" + c.id);
      loadedFor = 0;
      await loadComments(state.current);
    }));
  }
  const box = el("div", { className: "message" }, head, el("p", { className: "text", textContent: c.text }));
  box.dataset.id = c.id;
  return box;
}

// A small form that posts a reply. done runs when it closes.
export function replyForm(to, done, itemId = state.current.id) {
  const field = growing(el("textarea", { rows: 1, placeholder: "Reply to " + to.name, ariaLabel: "Reply" }));
  const form = el("form", { className: "say" }, field, el("button", { className: "primary", textContent: "Reply" }),
    el("button", { type: "button", textContent: "Cancel", onclick: () => { form.remove(); done?.(); } }));
  form.onsubmit = attempt(async (e) => {
    e.preventDefault();
    await postComment(itemId, { text: field.value, parentId: to.id });
    form.remove();
    done?.(true);
  });
  return form;
}

// Scrolls to a comment's thread and makes it stand out for a moment.
function showThread(id) {
  const target = document.querySelector(`#threads [data-id="${Number(id)}"]`)?.closest(".thread");
  if (!target) return;
  setMoved(true);
  target.scrollIntoView({ block: "center", behavior: "smooth" });
  target.classList.remove("flash");
  requestAnimationFrame(() => target.classList.add("flash"));
}

function showMark(id) {
  const mark = document.querySelector(`mark.note[data-id="${Number(id)}"]`);
  if (!mark) return showThread(id);
  setMoved(true);
  mark.scrollIntoView({ block: "center", behavior: "smooth" });
  mark.classList.remove("flash");
  requestAnimationFrame(() => mark.classList.add("flash"));
}

// Coming from the inbox: show the highlight the comment is about, or else the comment.
function revealNote(id) {
  const c = comments.find((x) => x.id === id);
  if (!c) return;
  const root = rootOf(c);
  if (root.quote && document.querySelector(`mark.note[data-id="${root.id}"]`)) showMark(root.id);
  else showThread(c.id);
}

// ---- highlights: comments about a quote are marked in the text

function renderMarks() {
  const body = $("#r-body");
  for (const mark of $$("mark.note", body)) mark.replaceWith(...mark.childNodes);
  body.normalize();
  const list = blocks();
  for (const c of comments) {
    if (!c.quote || rootOf(c) !== c) continue;
    const where = list[c.block];
    if (!(where && wrap(where, c.quote, c.id))) wrap(body, c.quote, c.id);
  }
}

// Finds quote within root, ignoring spaces (copied text and the page's text
// space things differently), and wraps it in marks. Returns whether it was found.
function wrap(root, quote, id) {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const nodes = [];
  let flat = "";
  const map = []; // for each character of flat: [node, offset]
  while (walker.nextNode()) {
    const node = walker.currentNode;
    nodes.push(node);
    for (let i = 0; i < node.data.length; i++) {
      if (/\s/.test(node.data[i])) continue;
      flat += node.data[i];
      map.push([node, i]);
    }
  }
  const want = quote.replace(/\s+/g, "");
  const at = want ? flat.indexOf(want) : -1;
  if (at < 0) return false;
  const [first, from] = map[at];
  const [last, to] = map[at + want.length - 1];
  for (const node of nodes.slice(nodes.indexOf(first), nodes.indexOf(last) + 1)) {
    const start = node === first ? from : 0;
    const end = node === last ? to + 1 : node.data.length;
    if (!node.data.slice(start, end).trim()) continue;
    if (end < node.data.length) node.splitText(end);
    const part = start > 0 ? node.splitText(start) : node;
    const mark = el("mark", { className: "note", title: "A comment. Click to read it" });
    mark.dataset.id = id;
    part.replaceWith(mark);
    mark.append(part);
  }
  return true;
}

// ---- commenting on a selection

let picked = null; // { quote, block } of what's selected

function pick() {
  const button = $("#note-button");
  const sel = getSelection();
  const range = sel.rangeCount ? sel.getRangeAt(0) : null;
  const body = $("#r-body");
  const quote = sel.toString().trim();
  if (!canComment() || state.page !== "reader" || !range || sel.isCollapsed || !body.contains(range.commonAncestorContainer) || !quote || quote.length > MAX_QUOTE) {
    picked = null;
    button.hidden = true;
    return;
  }
  const start = range.startContainer.nodeType === Node.ELEMENT_NODE ? range.startContainer : range.startContainer.parentElement;
  const block = start.closest(BLOCKS);
  picked = { quote, block: block && body.contains(block) ? blocks().indexOf(block) : -1 };
  const box = range.getBoundingClientRect();
  button.hidden = false;
  // Below the selection, where phones don't put their own menu.
  button.style.top = box.bottom + scrollY + 10 + "px";
  button.style.left = Math.max(8, Math.min(innerWidth - 120, box.left + box.width / 2 - 50)) + scrollX + "px";
}

function compose() {
  if (!picked) return;
  const { quote, block } = picked;
  $("#note-button").hidden = true;
  const dialog = $("#note");
  dialog.querySelector("blockquote").textContent = quote;
  const field = dialog.querySelector("textarea");
  field.value = "";
  dialog.querySelector(".error").hidden = true;
  dialog.querySelector("form").onsubmit = async (e) => {
    e.preventDefault();
    try {
      await postComment(state.current.id, { text: field.value, quote, block });
      dialog.close();
      getSelection().removeAllRanges();
    } catch (err) {
      Object.assign(dialog.querySelector(".error"), { textContent: err.message + ".", hidden: false });
    }
  };
  dialog.showModal();
  field.focus();
}

export function initComments() {
  let timer;
  document.addEventListener("selectionchange", () => { clearTimeout(timer); timer = setTimeout(pick, 150); });
  // On pointerdown, before the press can clear the selection.
  $("#note-button").addEventListener("pointerdown", (e) => { e.preventDefault(); compose(); });
  $("#note-button").onclick = compose; // keyboard
  growing($("#note textarea"));
  $("#r-body").addEventListener("click", (e) => {
    const mark = e.target.closest("mark.note");
    if (mark && !e.target.closest("a")) showThread(Number(mark.dataset.id));
  });
  const form = $("#conversation form");
  const field = growing(form.querySelector("textarea"));
  form.onsubmit = attempt(async (e) => {
    e.preventDefault();
    await postComment(state.current.id, { text: field.value });
    field.value = "";
    field.style.height = "";
  });
}
