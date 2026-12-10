// Lets Dayline install as an app and open without a connection.
// The server replaces __VERSION__ with a fingerprint of web/, so every deploy
// installs a complete new copy of the interface.
const SHELL = "dayline-shell-__VERSION__";
const DATA = "dayline-data";
const KEEP = 400; // saved API answers
const PATIENCE = 4000; // ms to wait for the network before using a saved answer

const FILES = ["/", "/app.css", "/manifest.json", "/icon.svg", "/icon-192.png",
  "/fonts/figtree-normal.woff2", "/fonts/figtree-italic.woff2",
  "/js/api.js",
  "/js/audio.js",
  "/js/comments.js",
  "/js/dom.js",
  "/js/feeds.js",
  "/js/inbox.js",
  "/js/keys.js",
  "/js/list.js",
  "/js/main.js",
  "/js/people.js",
  "/js/place.js",
  "/js/reader.js",
  "/js/router.js",
  "/js/search.js",
  "/js/sky.js",
  "/js/state.js",
  "/js/theme.js"];

addEventListener("install", (e) => e.waitUntil((async () => {
  const cache = await caches.open(SHELL);
  await cache.addAll(FILES.map((f) => new Request(f, { cache: "reload" })));
  await skipWaiting();
})()));

addEventListener("activate", (e) => e.waitUntil((async () => {
  for (const name of await caches.keys()) if (name !== SHELL && name !== DATA) await caches.delete(name);
  await clients.claim();
})()));

addEventListener("fetch", (e) => {
  const url = new URL(e.request.url);
  if (e.request.method !== "GET" || url.origin !== location.origin) return;
  // Audio streams in pieces (range requests) and is far too big to keep, so it skips the cache.
  if (url.pathname.endsWith(".mp3")) return;
  if (url.pathname.startsWith("/api/")) e.respondWith(answer(e, url));
  else if (FILES.includes(url.pathname)) e.respondWith(file(e.request, url));
});

async function file(request, url) {
  const cache = await caches.open(SHELL);
  return (await cache.match(url.pathname)) ?? fetch(request);
}

// Network first; the last saved answer if the network fails or dawdles.
async function answer(e, url) {
  url.searchParams.delete("since"); // changes constantly; "range" already says the same
  const key = url.href;
  const cache = await caches.open(DATA);
  const fresh = fetch(e.request).then(async (res) => {
    if (res.ok) {
      await cache.delete(key); // so it goes to the back of the line
      await cache.put(key, res.clone());
    }
    return res;
  });
  e.waitUntil(fresh.then(trim, () => {}));
  const saved = await cache.match(key);
  if (!saved) return fresh;
  const late = new Promise((done) => setTimeout(done, PATIENCE));
  const res = await Promise.race([fresh.catch(() => {}), late]);
  if (res && res.status < 500) return res;
  const headers = new Headers(saved.headers);
  headers.set("X-Dayline-Saved", "1");
  return new Response(saved.body, { headers });
}

async function trim() {
  const cache = await caches.open(DATA);
  const keys = await cache.keys();
  for (const key of keys.slice(0, Math.max(0, keys.length - KEEP))) await cache.delete(key);
}
