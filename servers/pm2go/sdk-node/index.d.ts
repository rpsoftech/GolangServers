// Copyright (c) rpsoftech. Part of github.com/rpsoftech/golang-servers (servers/pm2go). All rights reserved.

import type { IncomingMessage, ServerResponse } from 'http';

export interface InitOptions {
  /** Socket path; defaults to $PMGO_SDK_SOCKET. Without either, init() does nothing. */
  socket?: string;
  /** Process name sent in hello; defaults to $PMGO_NAME. */
  name?: string;
  /** How often metrics are sent (default 5000, minimum 1000). */
  metricsIntervalMs?: number;
  /** Also call enableRuntimeMetrics(). */
  runtimeMetrics?: boolean;
  /** Report uncaught exceptions and unhandled rejections as fatal errors (Node still behaves as before). */
  captureUncaught?: boolean;
  minBackoffMs?: number;
  maxBackoffMs?: number;
  forbidDelayMs?: number;
  actionTimeoutMs?: number;
}

export interface Gauge { set(v: number): void; add(d: number): void; }
export interface Counter { inc(): void; add(d: number): void; }
export interface Meter { mark(n?: number): void; rate(): number; }
export interface Histogram { observe(v: number): void; }

export interface ActionArg { name: string; type?: 'string' | 'number' | 'bool' | 'json'; }
export interface ActionContext { signal: AbortSignal; }
export type ActionHandler = (args: Record<string, unknown>, ctx: ActionContext) => unknown | Promise<unknown>;

export interface NotifyOptions { level?: 'error' | 'warning' | 'fatal'; fingerprint?: string; }

export interface TracingOptions {
  /** Share of requests whose trace is kept (default 0.1). Failed and slow requests are always kept. */
  sampleRate?: number;
  /** Requests at least this slow are always kept (default 1000). */
  slowMs?: number;
  statsEveryMs?: number;
  flushEveryMs?: number;
}

export const VERSION: string;
export function init(options?: InitOptions): void;
export function close(): void;
export function enabled(): boolean;
export function connected(): boolean;
export function flush(): void;

export function gauge(name: string): Gauge;
export function gauge(name: string, fn: () => number): undefined;
export function counter(name: string): Counter;
export function meter(name: string): Meter;
export function histogram(name: string): Histogram;

export function registerAction(name: string, description: string, args: ActionArg[], handler: ActionHandler): void;
export function registerAction(name: string, description: string, handler: ActionHandler): void;

export function notifyError(err: unknown, options?: NotifyOptions): void;
export function enableRuntimeMetrics(): void;

type NextFn = (err?: unknown) => void;
export function middleware(): (req: IncomingMessage, res: ServerResponse, next: NextFn) => void;
export function wrapHandler(handler: (req: IncomingMessage, res: ServerResponse) => void): (req: IncomingMessage, res: ServerResponse) => void;
export function fastifyPlugin(app: unknown, opts: unknown, done?: () => void): void;
export function configureTracing(options: TracingOptions): void;
