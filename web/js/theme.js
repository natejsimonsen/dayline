// Light or dark. Follows your system until you pick one.
import { $, remember, transition } from "./dom.js";

const root = document.documentElement;
const systemDark = matchMedia("(prefers-color-scheme: dark)");
const isDark = () => root.dataset.theme ? root.dataset.theme === "dark" : systemDark.matches;

function showTheme() {
  const label = isDark() ? "Switch to light" : "Switch to dark";
  $("#do-theme").ariaLabel = label;
  $("#do-theme").title = label + " (t)";
  $("meta[name=theme-color]").content = isDark() ? "#171a2c" : "#f1f3fa"; // the phone's status bar
  $("#do-theme use").setAttribute("href", isDark() ? "#i-sun" : "#i-moon");
}

export function toggleTheme() {
  const theme = isDark() ? "light" : "dark";
  const change = () => { root.dataset.theme = theme; showTheme(); };
  remember.set("theme", theme);
  transition(change);
}

export function initTheme() {
  if (remember.get("theme")) root.dataset.theme = remember.get("theme");
  systemDark.onchange = showTheme;
  showTheme();
  $("#do-theme").onclick = toggleTheme;
}
