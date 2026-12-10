// Dayline's interface. Each module owns one part of the page:
//
//	state.js     what the interface knows right now
//	dom.js       helpers for building the page
//	api.js       talking to the server, and changes made offline
//	router.js    which page the address shows
//	list.js      the article list, the side toolbar and Continue reading
//	reader.js    an open article, and the About panel
//	place.js     your place in each article
//	audio.js     Listen: articles read aloud
//	comments.js  comments and highlights on articles
//	inbox.js     what friends have said
//	people.js    friends, invitations and signing in
//	feeds.js     the Feeds panel
//	search.js, theme.js, keys.js, sky.js
import { state } from "./state.js";
import { $, attempt, now, reportBug } from "./dom.js";
import { sendWaiting } from "./api.js";
import { setSky } from "./sky.js";
import { go } from "./router.js";
import { initList, loadFeeds, loadList, saveForOffline } from "./list.js";
import { initReader } from "./reader.js";
import { initPlace } from "./place.js";
import { initFeeds, initDialogs, openShared } from "./feeds.js";
import { initPeople, loadMe } from "./people.js";
import { initComments } from "./comments.js";
import { initInbox, refreshInbox } from "./inbox.js";
import { initAudio } from "./audio.js";
import { initSearch } from "./search.js";
import { initTheme } from "./theme.js";
import { initKeys } from "./keys.js";

addEventListener("error", (e) => reportBug(e.error ?? e.message));
addEventListener("unhandledrejection", (e) => e.reason?.offline || reportBug(e.reason));

initTheme();
initDialogs();
initList();
initReader();
initPlace();
initFeeds();
initPeople();
initComments();
initInbox();
initAudio();
initSearch();
initKeys();

$("#home").onclick = () => { if (location.hash.replace(/^#\/?/, "") === "") scrollTo({ top: 0, behavior: "smooth" }); };
addEventListener("hashchange", go);

// Pick up new articles when you come back to the tab after a while.
let hiddenAt = 0;
document.addEventListener("visibilitychange", attempt(async () => {
  if (document.hidden) { hiddenAt = now(); return; }
  if (now() - hiddenAt < 300) return;
  await sendWaiting().catch(() => {});
  await loadFeeds();
  if (state.page === "list" && scrollY < 200) await loadList();
}));
addEventListener("online", () => sendWaiting().catch(() => {}));

// On phones the toolbars step aside as you read down, and return as you scroll up.
let lastY = 0;
addEventListener("scroll", () => {
  if (Math.abs(scrollY - lastY) < 8) return;
  document.body.classList.toggle("scrolled", scrollY > lastY && scrollY > 80);
  lastY = scrollY;
}, { passive: true });

// ---- app: install, offline and updates (HTTPS only; browsers don't allow it otherwise)

if (navigator.serviceWorker) {
  const firstVisit = !navigator.serviceWorker.controller;
  // Browsers put off checking for a new version, so check on every open.
  const check = () => navigator.serviceWorker.register("/sw.js").then((r) => r.update()).catch(() => {});
  check();
  document.addEventListener("visibilitychange", () => document.hidden || check());
  navigator.serviceWorker.addEventListener("controllerchange", () => {
    if (firstVisit) return saveForOffline();
    state.updated = true;
    if (!state.current && !$("dialog[open]") && $("#player").hidden) location.reload();
  });
}

let installPrompt;
addEventListener("beforeinstallprompt", (e) => {
  e.preventDefault();
  installPrompt = e;
  $("#install").hidden = false;
});
$("#install").onclick = () => { installPrompt?.prompt(); $("#install").hidden = true; };

setSky(now());
attempt(loadFeeds)().then(attempt(loadMe)).then(go).then(openShared).then(refreshInbox);
sendWaiting().catch(() => {});
