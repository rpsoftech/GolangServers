'use strict';

// Route labels and the latency histogram of the route_stats message. The
// bucket constants are part of the protocol (pm2go-sdk-protocol.md).

const GAMMA = 1.05;
const MAX_IDX = 511;
const LOG_GAMMA = Math.log(GAMMA);

function bucketOf(us) {
  if (us <= 1) return 0;
  return Math.min(Math.ceil(Math.log(us) / LOG_GAMMA), MAX_IDX);
}

const HEX = /^[0-9a-fA-F]+$/;
const UUID = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/;

function idLike(s) {
  if (s === '') return false;
  if (/^[0-9]+$/.test(s)) return true;
  if (UUID.test(s)) return true;
  return s.length >= 16 && HEX.test(s);
}

// normalizePath replaces id-like segments (digits, UUIDs, long hex) by :id.
function normalizePath(p) {
  if (!p) return '/';
  if (p.length > 256) p = p.slice(0, 256);
  return p.split('/').map((s) => (idLike(s) ? ':id' : s)).join('/');
}

const METHODS = new Set(['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS', 'CONNECT', 'TRACE']);
const normalizeMethod = (m) => (METHODS.has(m) ? m : 'OTHER');

module.exports = { bucketOf, normalizePath, normalizeMethod };
