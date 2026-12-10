// Small helpers for building the page, used everywhere.
import { state } from "./state.js";

export const $ = (sel) => document.querySelector(sel);
export const $$ = (sel, root = document) => [...root.querySelectorAll(sel)];

// el("a", {className: "x"}, "text", child) builds an element. Text is never parsed as HTML.
export function el(tag, props = {}, ...children) {
  const node = Object.assign(document.createElement(tag), props);
  node.append(...children.filter((c) => c !== null && c !== undefined && c !== false));
  return node;
}

export function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "#i-" + name);
  svg.append(use);
  return svg;
}

// localStorage throws in some private modes.
export const remember = {
  get(key) { try { return localStorage.getItem(key); } catch { return null; } },
  set(key, value) { try { localStorage.setItem(key, value); } catch {} },
};

export const now = () => Date.now() / 1000;
export const count = (n, thing) => `${n} ${thing}${n === 1 ? "" : "s"}`;
export const clock = (unix) => new Date(unix * 1000).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });

export function dayName(unix) {
  const d = new Date(unix * 1000);
  const start = (date) => new Date(date.getFullYear(), date.getMonth(), date.getDate());
  const ago = Math.round((start(new Date()) - start(d)) / 864e5);
  if (ago === 0) return "Today";
  if (ago === 1) return "Yesterday";
  if (ago < 7) return d.toLocaleDateString(undefined, { weekday: "long" });
  const year = d.getFullYear() === new Date().getFullYear() ? undefined : "numeric";
  return d.toLocaleDateString(undefined, { month: "long", day: "numeric", year });
}

export function when(unix) {
  const ago = now() - unix;
  if (ago < 60) return "now";
  if (ago < 3600) return Math.floor(ago / 60) + "m";
  return dayName(unix) === "Today" ? clock(unix) : `${dayName(unix)}, ${clock(unix)}`;
}

// Tells the server about bugs in the interface, so they show up in its logs.
let reported = 0;
export function reportBug(error) {
  if (state.publicView || reported++ >= 5) return;
  const detail = `${error?.stack || error}`.slice(0, 1800);
  navigator.sendBeacon?.("/api/browser-error", detail);
}

// Runs an async action and shows its error, if any, as a toast.
export const attempt = (fn) => async (...args) => {
  try { return await fn(...args); } catch (e) {
    if (e instanceof TypeError || e instanceof ReferenceError) reportBug(e);
    toast(e.message);
  }
};

let toastTimer;
export function toast(text, action, run) {
  const box = $("#toast");
  box.replaceChildren(text);
  if (action) box.append(el("button", { textContent: action, onclick() { box.hidePopover(); run(); } }));
  if (box.matches(":popover-open")) box.hidePopover(); // reopen above any dialog
  box.showPopover();
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => box.matches(":popover-open") && box.hidePopover(), action ? 8000 : 4000);
}

export async function copyText(text, within = document.body) {
  try { await navigator.clipboard.writeText(text); return true; } catch {}
  // Browsers only offer the clipboard over HTTPS; this older way covers http://192.168...
  const box = el("textarea", { value: text, className: "offscreen", readOnly: true });
  within.append(box); // inside the open dialog, if any: the rest of the page can't be selected
  box.select();
  const copied = document.execCommand("copy");
  box.remove();
  return copied;
}

// A link that opens outside Dayline, without telling the site where it came from.
export const outside = (href, textContent) => el("a", { href, textContent, target: "_blank", rel: "noopener noreferrer" });

// A button that asks once more before doing something that can't be undone.
export function sure(label, again, run, onFirst) {
  const button = el("button", { type: "button", textContent: label });
  button.onclick = attempt(async () => {
    if (!button.dataset.sure) {
      button.dataset.sure = "yes";
      button.textContent = again;
      onFirst?.();
      return;
    }
    await run();
  });
  return button;
}

// Grows a textarea with what's typed, and sends its form on Ctrl+Enter.
export function growing(field) {
  field.addEventListener("input", () => { field.style.height = "auto"; field.style.height = Math.min(field.scrollHeight, 180) + "px"; });
  field.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.isComposing && (e.metaKey || e.ctrlKey)) {
      e.preventDefault();
      field.form?.requestSubmit();
    }
  });
  return field;
}

// Animates a change to the page where the browser can. A transition cut short
// by the next one isn't a problem, so its error is dropped.
export function transition(change) {
  if (!document.startViewTransition) return change();
  document.startViewTransition(change).ready.catch(() => {});
}
