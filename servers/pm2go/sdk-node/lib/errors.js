'use strict';

const client = require('./client');

const LEVELS = new Set(['error', 'warning', 'fatal']);

// notifyError(err, {level, fingerprint}) reports err to pm2go (Issues in the
// dashboard). It never throws, never blocks and does nothing outside pm2go.
function notifyError(err, opts) {
  try {
    if (err === null || err === undefined || !client.enabled()) return;
    let message;
    let stack = '';
    if (err instanceof Error) {
      message = err.name && err.name !== 'Error' ? `${err.name}: ${err.message}` : String(err.message);
      stack = typeof err.stack === 'string' ? err.stack : '';
    } else {
      message = typeof err === 'string' ? err : safeString(err);
      stack = new Error(message).stack || '';
    }
    const o = opts || {};
    client.enqueueError({
      message,
      stack,
      fingerprint: typeof o.fingerprint === 'string' ? o.fingerprint : '',
      level: LEVELS.has(o.level) ? o.level : 'error',
    });
  } catch (_) { /* never throw into the app */ }
}

function safeString(v) {
  try { return typeof v === 'object' ? JSON.stringify(v) : String(v); } catch (_) { return String(v); }
}

module.exports = { notifyError };
