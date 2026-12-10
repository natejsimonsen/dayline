// Talking to the server, and holding on to changes made offline.
import { state } from "./state.js";
import { remember, toast } from "./dom.js";

export async function api(method, path, body) {
  let res;
  try {
    res = await fetch("/api" + path, {
      method,
      body: body === undefined || typeof body === "string" ? body : JSON.stringify(body),
    });
  } catch {
    throw Object.assign(new Error("Can't reach Dayline. Check your connection or Tailscale"), { offline: true });
  }
  showPublic(res.headers.get("X-Dayline-Public"));
  if (method === "GET") showOffline(res.headers.has("X-Dayline-Saved"));
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || "Something broke on the server");
  return data;
}

// People outside the tailnet get a view-only copy; app.css hides what they can't use.
function showPublic(how) { // how people sign in, or null if you already are
  state.publicView = !!how;
  if (how) state.ways = how.split(" ").filter((w) => w !== "link");
  document.documentElement.classList.toggle("public", state.publicView);
  document.documentElement.classList.toggle("can-sign-in", state.publicView && state.ways.length > 0);
}

function showOffline(is) {
  if (is && !state.offline) toast("You're offline. Showing saved articles");
  state.offline = is;
}

// Likes and reads made offline wait here, and are sent when the connection is back.
export function waiting() {
  try { return JSON.parse(remember.get("waiting")) ?? {}; } catch { return {}; }
}

export function keepForLater(id, change) {
  const all = waiting();
  all[id] = { ...all[id], ...change };
  remember.set("waiting", JSON.stringify(all));
}

export async function sendWaiting() {
  for (const [id, change] of Object.entries(waiting())) {
    await api("POST", "/items/state", { ids: [Number(id)], ...change });
    const all = waiting();
    delete all[id];
    remember.set("waiting", JSON.stringify(all));
  }
}

export const withWaiting = (item) => Object.assign(item, waiting()[item.id]);
