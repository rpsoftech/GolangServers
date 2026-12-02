'use strict';
// Test environment for the dashboard scripts in ../ui. They are classic browser
// scripts that share one global scope; each ends with a guarded module.exports
// that does nothing in a browser. This file stubs the few browser globals the
// scripts touch while loading, and installs the helpers other files call at run
// time, so a test can require() one script on its own.
const path = require('node:path');

globalThis.document = { getElementById: () => null };
globalThis.location = { hash: '' };
// Minimal element: enough for helpers that build a node and read its text back.
globalThis.h = (tag, attrs, ...kids) => ({ tag, attrs: attrs || {}, kids: kids.flat(Infinity), textContent: kids.flat(Infinity).join('') });
globalThis.clock = ts => 'clock:' + ts;
globalThis.dt = ts => 'dt:' + ts;
globalThis.badge = (text, cls) => ({ badge: text, cls });
globalThis.registerNav = () => {};

const ui = name => require(path.join(__dirname, '..', 'ui', name));
const core = ui('core.js');
globalThis.registerPage = core.registerPage;
globalThis.fmtBytes = core.fmtBytes;
globalThis.C = ui('charts.js').C;

module.exports = { ui, core };
