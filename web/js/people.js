// Friends: who's here, invitations, and signing in.
import { state, together } from "./state.js";
import { $, el, attempt, toast, count, when, copyText, sure, remember } from "./dom.js";
import { api } from "./api.js";
import { loadFeeds, loadList, renderSide } from "./list.js";

export async function loadMe() {
  if (state.publicView) return;
  state.me = await api("GET", "/me");
  document.documentElement.classList.toggle("friend", !state.me.owner);
  document.documentElement.classList.toggle("together", together());
}

export function openPeople() {
  if (!state.me || $("#talk").open) return;
  $("#invite-link").hidden = true;
  $("#talk").showModal();
  renderPeople();
  attempt(async () => { await loadMe(); renderPeople(); })();
}

function renderPeople() {
  const { me } = state;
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
      line.append(sure("Remove", "Really remove?", async () => {
        await api("DELETE", "/people/" + p.id);
        await loadMe();
        renderPeople();
      }, () => li.append(el("p", { className: "hint", textContent: "Signs them out and deletes their comments." }))));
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
      if (!state.current) await loadList();
    });
    return el("li", { className: "feed-line" }, el("a", { textContent: f.title }), add);
  })));
  if (!theirs.length) li.querySelector("ul").append(el("li", { className: "hint", textContent: "No feeds yet." }));
}

function inviteHint(name) {
  const names = state.me.ways.map((w) => ({ google: "Google", github: "GitHub" })[w]).join(" or ");
  return names ? `Send this to ${name}. They'll sign in with ${names}. It works once, for a week.` : `Send this to ${name}. It signs them in once, and works for a week.`;
}

function showLink(token, hint) {
  const link = `${state.me.address || location.origin}/#/join/${token}`;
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

// ---- accepting an invitation

export function openJoin(token) {
  if (!state.publicView) {
    location.replace("#/");
    return toast(state.me?.owner ? "That link is for a friend. Send it to them" : "You're already signed in");
  }
  const { ways } = state;
  if (token) { // just arrived, so show the articles behind the question
    state.view = { kind: "all", feed: 0, range: "", group: "", q: "" };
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

// Where Google and GitHub send people back to (see login.go).
export async function signInPage() {
  const said = {
    "#/not-invited": "That account isn't invited yet. Ask for a link",
    "#/github-ready": "Friends can now sign in with GitHub",
    "#/github-failed": "GitHub setup didn't finish. Try again",
    "#/sign-in-failed": "Couldn't sign you in. Try again",
  }[location.hash];
  if (location.hash === "#/signed-in") {
    await startOver();
    return true;
  }
  if (!said) return false;
  toast(said);
  location.replace("#/");
  return true;
}

// Forgets everything saved for whoever was here before, and reloads.
export async function startOver() {
  remember.set("waiting", "{}");
  remember.set("places", "[]");
  try { await caches.delete("dayline-data"); } catch {}
  history.replaceState(null, "", "/");
  location.reload();
}

export function initPeople() {
  $("#invite").onsubmit = attempt(async (e) => {
    e.preventDefault();
    const name = $("#invite-name").value.trim();
    if (!name) return $("#invite-name").focus();
    const { token } = await api("POST", "/people", { name });
    $("#invite-name").value = "";
    await loadMe();
    renderPeople();
    showLink(token, inviteHint(name));
  });
  $("#open-talk").onclick = openPeople;
  $("#sign-in").onclick = () => openJoin("");
}
