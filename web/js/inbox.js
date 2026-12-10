// The inbox: what friends have said, about articles or to you.
import { state, together } from "./state.js";
import { $, el, attempt, when } from "./dom.js";
import { api } from "./api.js";
import { replyForm } from "./comments.js";

let entries = [];

export async function refreshInbox() {
  if (!together() || state.publicView) return;
  const data = await api("GET", "/inbox").catch(() => null);
  if (!data) return;
  entries = data.entries ?? [];
  $("#inbox-dot").hidden = !data.unread;
  if (state.page === "inbox") renderInbox();
}

export function openInbox() {
  renderInbox();
  return refreshInbox();
}

function renderInbox() {
  $("#inbox-read").hidden = !entries.some((e) => e.unread);
  if (!entries.length) {
    return $("#inbox-list").replaceChildren(el("div", { className: "empty" },
      el("h2", { textContent: "Nothing here yet" }),
      el("p", { textContent: "When friends comment on an article or reply to you, it shows up here. Highlight text in an article to leave a note for them." })));
  }
  $("#inbox-list").replaceChildren(...entries.map((e) => {
    const link = "#/item/" + e.itemId + "/" + e.id;
    const box = el("article", { className: "entry" + (e.unread ? " new" : "") },
      el("p", { className: "who" }, el("b", { textContent: e.name }), " ", e.toMe ? "replied to you on " : "on ",
        el("a", { href: link, textContent: e.title || "an article" }), " ", el("time", { textContent: when(e.at) })),
      e.quote ? el("blockquote", { className: "quote", textContent: e.quote }) : null,
      el("p", { className: "text", textContent: e.text }));
    const reply = el("button", { textContent: "Reply" });
    reply.onclick = () => {
      reply.parentElement.hidden = true;
      box.append(replyForm(e, (sent) => { reply.parentElement.hidden = false; if (sent) refreshInbox(); }, e.itemId));
      box.querySelector("textarea").focus();
    };
    box.append(el("div", { className: "actions" }, reply, el("a", { href: link, textContent: "Open" })));
    return box;
  }));
}

export function initInbox() {
  $("#inbox-read").onclick = attempt(async () => {
    await api("POST", "/inbox/seen", {});
    await refreshInbox();
  });
  setInterval(() => { if (!document.hidden && !state.offline) refreshInbox(); }, 60000);
  document.addEventListener("visibilitychange", () => document.hidden || refreshInbox());
}
