'use strict';
// Theme: system, light or dark. The choice is kept in localStorage and applied as
// data-theme on <html>; style.css holds every colour as a CSS variable.
// This script is loaded in <head> so the theme is set before the first paint.
const THEME_KEY = 'pm2go-theme';
const THEME_MODES = ['system', 'light', 'dark'];

function storedTheme() {
  try { const v = localStorage.getItem(THEME_KEY); return THEME_MODES.includes(v) ? v : 'system'; } catch (e) { return 'system'; }
}
function nextTheme(mode) { return THEME_MODES[(THEME_MODES.indexOf(mode) + 1) % THEME_MODES.length]; }
function applyTheme(mode) {
  const r = document.documentElement;
  if (!r) return;
  if (mode === 'light' || mode === 'dark') r.setAttribute('data-theme', mode); else r.removeAttribute('data-theme');
}
function setTheme(mode) {
  try { if (mode === 'system') localStorage.removeItem(THEME_KEY); else localStorage.setItem(THEME_KEY, mode); } catch (e) { /* private mode: the choice lasts for this page only */ }
  applyTheme(mode);
}
// readCssVar reads a custom property from the root element (colours for SVG charts and flame graphs).
function readCssVar(name, fallback) {
  try { const v = getComputedStyle(document.documentElement).getPropertyValue(name).trim(); return v || fallback; } catch (e) { return fallback; }
}
applyTheme(storedTheme());

if (typeof module !== 'undefined' && module.exports) module.exports = { THEME_MODES, storedTheme, nextTheme, applyTheme, setTheme, readCssVar };
