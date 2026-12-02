'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const { ui } = require('./env.js');
const logs = ui('page-logs.js');
const req = ui('page-requests.js');
const prof = ui('page-profiling.js');
const custom = ui('page-custom.js');
const dep = ui('deployments.js');

test('logTerms splits words and quoted phrases, at most 8 terms', () => {
  assert.deepEqual(logs.logTerms('foo bar'), ['foo', 'bar']);
  assert.deepEqual(logs.logTerms('"hello world"  x'), ['hello world', 'x']);
  assert.deepEqual(logs.logTerms('   '), []);
  assert.deepEqual(logs.logTerms('a "b c'), ['a', 'b c'], 'an unterminated quote runs to the end');
  assert.equal(logs.logTerms('1 2 3 4 5 6 7 8 9 10').length, 8);
});

test('highlight wraps terms case-insensitively and merges overlaps', () => {
  assert.deepEqual(logs.highlight('plain', []), ['plain']);
  const out = logs.highlight('Error: boom', ['error']);
  assert.equal(out.length, 2);
  assert.equal(out[0].tag, 'mark');
  assert.equal(out[0].textContent, 'Error', 'the original case is kept');
  assert.equal(out[1], ': boom');
  const merged = logs.highlight('abcd', ['ab', 'bc']);
  assert.equal(merged.length, 2);
  assert.equal(merged[0].textContent, 'abc');
  assert.equal(merged[1], 'd');
  assert.deepEqual(logs.highlight('no hit', ['zzz']), ['no hit']);
});

test('the error filter matches whole words only', () => {
  for (const s of ['ERROR failed', 'level=fatal msg=x', 'panic: nil pointer', 'Traceback (most recent call last)', 'no error here'])
    assert.ok(logs.LOG_ERR_RE.test(s), s);
  for (const s of ['errors: 0', 'terror', 'all fine'])
    assert.ok(!logs.LOG_ERR_RE.test(s), s);
  assert.equal(logs.LOG_RANGES['1h'], 3600000);
  assert.equal(logs.LOG_RANGES.all, 0);
});

test('request formatters', () => {
  assert.equal(req.fmtMs(1500), '1.50 s');
  assert.equal(req.fmtMs(250), '250 ms');
  assert.equal(req.fmtMs(2.5), '2.5 ms');
  assert.equal(req.fmtMs(0.5), '500 µs');
  assert.equal(req.fmtMsAxis(250), '250ms');
  assert.equal(req.fmtPct(0), '0%');
  assert.equal(req.fmtPct(0.0005), '<0.1%');
  assert.equal(req.fmtPct(0.05), '5.0%');
  assert.equal(req.fmtPct(0.5), '50%');
});

test('profile formatters and colours', () => {
  assert.equal(prof.fmtProfValue(2.5e9, 'nanoseconds'), '2.50 s');
  assert.equal(prof.fmtProfValue(1.5e6, 'nanoseconds'), '1.5 ms');
  assert.equal(prof.fmtProfValue(2500, 'nanoseconds'), '2.5 µs');
  assert.equal(prof.fmtProfValue(999, 'nanoseconds'), '999 ns');
  assert.equal(prof.fmtProfValue(2048, 'bytes'), '2 KB');
  assert.equal(prof.fmtProfValue(42, 'count'), '42');
  assert.equal(prof.pctOf(1, 0), '0%');
  assert.equal(prof.pctOf(50, 200), '25.0%');
  assert.equal(prof.pctOf(1, 10000), '0.01%');
  assert.equal(prof.frameColor('a'), 'hsl(17,82%,53%)');
  assert.equal(prof.frameColor(''), 'hsl(10,65%,52%)');
  assert.equal(prof.frameColor('main.handler'), prof.frameColor('main.handler'));
  assert.match(prof.frameColor('runtime.gopark'), /^hsl\(\d+,\d+%,\d+%\)$/);
});

test('fmtCustom keeps three significant figures with k, M and G', () => {
  const cases = [[0, '0'], [5, '5.00'], [-0.5, '-0.50'], [12.345, '12.3'], [1500, '1.5k'], [150000, '150k'],
    [2.5e6, '2.5M'], [3e9, '3.0G'], [-2500, '-2.5k']];
  for (const [v, want] of cases) assert.equal(custom.fmtCustom(v), want, `fmtCustom(${v})`);
});

test('deployment helpers', () => {
  assert.equal(dep.shortRev('abcdef0123456'), 'abcdef0');
  assert.equal(dep.shortRev(null), '');
  assert.deepEqual(dep.deployMarks(null), []);
  assert.deepEqual(dep.deployMarks([{ ts: 5, revision: 'abcdef0123', name: 'api', subject: 'fix', author: 'me' }]),
    [{ t: 5, label: 'abcdef0 api: fix\ndt:5 · me' }]);
  assert.deepEqual(dep.deployMarks([{ ts: 6, revision: 'abc', name: 'web' }]), [{ t: 6, label: 'abc web\ndt:6' }]);
});

test('alert workflow: only http and https links are links', () => {
  globalThis.can = () => true;
  const ack = ui('alert-ack.js');
  assert.equal(ack.safeHref('https://wiki.example/a?b=1'), 'https://wiki.example/a?b=1');
  assert.equal(ack.safeHref('http://10.0.0.1:8080/x'), 'http://10.0.0.1:8080/x');
  for (const bad of ['javascript:alert(1)', 'JavaScript:alert(1)', 'data:text/html,x', 'file:///etc/passwd', '//h/x', '/rel', 'https://', 'https://h/a b', 'https://h/"x', "https://h/<x>", '', null, undefined, 5])
    assert.equal(ack.safeHref(bad), '', String(bad));
});

test('alert workflow: ackText shows who, the note and the expiry', () => {
  const ack = ui('alert-ack.js');
  assert.equal(ack.ackText({ acked: false }), '');
  assert.equal(ack.ackText({ acked: true, acked_by: 'alice' }), 'acked by alice');
  assert.equal(ack.ackText({ acked: true, acked_by: 'alice', ack_note: 'restarting' }), 'acked by alice: restarting');
  assert.match(ack.ackText({ acked: true, acked_by: 'a', ack_until: 1700000000000 }), /^acked by a \(until .+\)$/);
});

test('logPatternProblem checks a log_pattern rule before it is sent', () => {
  const alerts = ui('page-alerts.js');
  const ok = { pattern: 'refused', match_mode: 'contains', count: 5, window_s: 120 };
  assert.equal(alerts.logPatternProblem(ok), '');
  assert.match(alerts.logPatternProblem({ ...ok, pattern: '  ' }), /Enter the text/);
  assert.match(alerts.logPatternProblem({ ...ok, pattern: 'x'.repeat(501) }), /too long/);
  assert.equal(alerts.logPatternProblem({ ...ok, pattern: 'x'.repeat(500) }), '');
  assert.match(alerts.logPatternProblem({ ...ok, match_mode: 'regex', pattern: '(a' }), /Not a valid regular expression/);
  assert.match(alerts.logPatternProblem({ ...ok, match_mode: 'regex', pattern: '(a)\\1' }), /backreferences/);
  assert.match(alerts.logPatternProblem({ ...ok, match_mode: 'regex', pattern: 'a(?=b)' }), /lookaround/);
  assert.equal(alerts.logPatternProblem({ ...ok, match_mode: 'regex', pattern: 'time(out|d out) \\d+' }), '');
  assert.equal(alerts.logPatternProblem({ ...ok, pattern: '(a' }), '', 'plain text may contain any character');
  assert.match(alerts.logPatternProblem({ ...ok, count: 0 }), /more than 0/);
  assert.match(alerts.logPatternProblem({ ...ok, window_s: 86401 }), /one day/);
});
