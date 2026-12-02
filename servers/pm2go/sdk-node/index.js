// Copyright (c) rpsoftech. Part of github.com/rpsoftech/golang-servers (servers/pm2go). All rights reserved.
'use strict';

const client = require('./lib/client');
const metrics = require('./lib/metrics');
const actions = require('./lib/actions');
const errors = require('./lib/errors');
const runtime = require('./lib/runtime');
const http = require('./lib/http');

module.exports = {
  VERSION: client.VERSION,
  init: client.init,
  close: client.close,
  enabled: client.enabled,
  connected: client.connected,
  flush: client.flush,
  gauge: metrics.gauge,
  counter: metrics.counter,
  meter: metrics.meter,
  histogram: metrics.histogram,
  registerAction: actions.registerAction,
  notifyError: errors.notifyError,
  enableRuntimeMetrics: runtime.enableRuntimeMetrics,
  middleware: http.middleware,
  wrapHandler: http.wrapHandler,
  fastifyPlugin: http.fastifyPlugin,
  configureTracing: http.configureTracing,
};
