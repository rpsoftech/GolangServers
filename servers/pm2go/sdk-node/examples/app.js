// Copyright (c) rpsoftech. Part of github.com/rpsoftech/golang-servers (servers/pm2go). All rights reserved.
'use strict';

// Example app for pm2go: run it with `pm2go start examples/app.js` (or
// directly: without pm2go the SDK does nothing). The conformance test in
// servers/pm2go/sdk/conformance starts it under a real daemon.
const http = require('http');
const pm2go = require('..');

pm2go.gauge('app.value').set(Number(process.env.APP_VALUE || 0));
pm2go.counter('app.requests').add(3);
const latency = pm2go.histogram('app.latency');
for (let i = 1; i <= 10; i++) latency.observe(i);
pm2go.meter('app.jobs').mark(10);

pm2go.registerAction('echo', 'Returns its arguments and the pid', [{ name: 'msg', type: 'string' }], (args) => ({
  args,
  pid: process.pid,
  instance: process.env.PMGO_INSTANCE_ID,
}));
pm2go.registerAction('fail', 'Always fails', () => { throw new Error('action failed on purpose'); });
pm2go.registerAction('report', 'Reports an error', (args) => {
  pm2go.notifyError(new Error('reported from action: ' + args.msg), { fingerprint: 'test-report' });
  return 'reported';
});

pm2go.init({ runtimeMetrics: true, captureUncaught: true });

if (process.env.APP_PORT) {
  http.createServer(pm2go.wrapHandler((req, res) => { res.end('hello\n'); })).listen(Number(process.env.APP_PORT));
}

// Keep the process alive until pm2go stops it.
const keep = setInterval(() => {}, 1 << 30);
process.on('SIGTERM', () => { clearInterval(keep); pm2go.close(); process.exit(0); });
process.on('SIGINT', () => { clearInterval(keep); pm2go.close(); process.exit(0); });
