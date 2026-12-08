'use strict';
// Windows hosts and monitor-only entries in the dashboard (#225, docs/knowledge-base/pm2go-windows.md).
// Pure helpers plus two small badge builders; no state.

// osName is the display name of a runtime.GOOS value.
function osName(os) { return ({ windows: 'Windows', linux: 'Linux', darwin: 'macOS' })[os] || os || ''; }

// osBadge marks hosts that are not Linux (Linux is the default and gets no badge).
function osBadge(os) { return os && os !== 'linux' ? badge(osName(os), 'os') : null; }

// isMonitor: pm2go only watches this entry (a process or a Windows service) and never starts, stops or kills it.
function isMonitor(p) { return !!(p && p.monitor); }

// procStatusText and procStatusCls: an offline monitor-only entry has the status "errored" (so
// the alerts fire) but is shown as "offline", which says what happened.
function procStatusText(p) { return isMonitor(p) && p.status === 'errored' ? 'offline' : p.status; }
function procStatusCls(p) { return isMonitor(p) && p.status === 'errored' ? 'errored' : statusCls(p.status); }

// monitorNote is the small text under a monitor-only name.
function monitorNote(p) {
  if (!isMonitor(p)) return '';
  return (p.monitor === 'service' ? 'Windows service' : 'monitor-only') + (p.status === 'errored' && p.monitor_detail ? ': ' + p.monitor_detail : '');
}

if (typeof module !== 'undefined' && module.exports) module.exports = { osName, osBadge, isMonitor, procStatusText, procStatusCls, monitorNote };
