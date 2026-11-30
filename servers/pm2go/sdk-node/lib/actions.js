'use strict';

const { MAX_NAME } = require('./metrics');

const MAX_ACTIONS = 100;
const MAX_DESC = 500;
const MAX_ARGS = 20;
const ARG_TYPES = new Set(['string', 'number', 'bool', 'json']);

const actions = new Map();
let onChange = () => {};

function setChangeHook(fn) { onChange = fn; }

// registerAction(name, description, args, handler): args is a list of
// {name, type} for the dashboard form (it may be omitted). handler(args) may
// return a value or a promise; the value must be JSON-encodable.
function registerAction(name, description, args, handler) {
  if (typeof args === 'function') { handler = args; args = []; }
  if (typeof name !== 'string' || name === '' || Buffer.byteLength(name) > MAX_NAME || typeof handler !== 'function') return;
  if (!actions.has(name) && actions.size >= MAX_ACTIONS) return;
  const list = (Array.isArray(args) ? args : []).slice(0, MAX_ARGS)
    .filter((a) => a && typeof a.name === 'string' && a.name !== '')
    .map((a) => ({ name: a.name, type: ARG_TYPES.has(a.type) ? a.type : 'string' }));
  actions.set(name, { name, description: String(description || '').slice(0, MAX_DESC), args: list, handler });
  onChange();
}

function actionList() {
  return Array.from(actions.values()).map(({ name, description, args }) => ({ name, description, args }));
}

function findAction(name) { return actions.get(name); }

module.exports = { registerAction, actionList, findAction, setChangeHook };
