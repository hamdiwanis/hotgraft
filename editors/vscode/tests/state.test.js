'use strict';

const assert = require('node:assert/strict');
const test = require('node:test');
const { idle, started, next, unknownVersion, ended, shortName, status, place } = require('../src/state');

const e = (event, fields) => ({ version: 1, time: '2026-12-25T09:30:00.120Z', event, ...fields });
const building = e('building', { package: './cmd/server', dir: '/src/cmd/server' });
const watching = e('watching', { package: './cmd/server', dir: '/src/cmd/server', pid: 7, packages: 3 });
const patched = e('patched', { functions: ['example.com/app/store.Name'], duration_ms: 31.204, kept_closures: [] });
const mistake = { file: '/src/a.go', line: 3, column: 2, message: 'undefined: x' };
const compileError = e('compile_error', { errors: [mistake], message: 'a.go:3:2: undefined: x' });
const error = e('error', { message: 'no space left\nmore' });
const restarting = e('restarting', { reasons: ['type changed: store.Pair', 'go.mod changed'] });
const waiting = e('waiting');
const crashed = [e('crashed', { message: 'panic: boom\n\tpanic: again', signal: 'SIGSEGV' }), e('exited', { code: 2 })];
const held = e('waiting_for_debugger');
const refused = e('refused', { functions: ['example.com/app/store.Name'], message: 'not patched: a debugger has a breakpoint at the start of store.Name\nclear it and save again' });

const after = (...events) => events.reduce(next, started('./cmd/server'));
const texts = (...events) => {
  let s = started('./cmd/server');
  return events.map((x) => status(s = next(s, x)).text);
};

test('what the status bar says', () => {
  assert.equal(status(idle).text, 'not started');
  assert.equal(status(started('.')).text, 'building .');
  assert.deepEqual(texts(building, watching, patched, e('unchanged'), compileError, patched, error), [
    'building ./cmd/server', 'watching ./cmd/server', 'patched store.Name · 31 ms', 'saved, nothing to patch',
    'compile error', 'patched store.Name · 31 ms', 'error: no space left']);
  // The reasons stay until the next save.
  assert.deepEqual(texts(watching, restarting, building, building, watching, patched, e('unchanged')), [
    'watching ./cmd/server', 'restarting: type changed: store.Pair +1 more', 'restarting: type changed: store.Pair +1 more',
    'restarting: type changed: store.Pair +1 more', 'restarted: type changed: store.Pair +1 more', 'patched store.Name · 31 ms',
    'saved, nothing to patch']);
  assert.deepEqual(texts(restarting, building, compileError, waiting, building, watching).slice(2), [
    'compile error', 'compile error', 'building ./cmd/server', 'watching ./cmd/server']);
  const many = e('patched', { functions: ['a.A', 'a.B', 'a.C', 'a.D'], duration_ms: 4.26, kept_closures: ['a.B'] });
  assert.equal(status(after(watching, many)).text, 'patched a.A, a.B +2 more · 4.3 ms');
  const limits = e('patched', { functions: [], variables: ['example.com/app/store.limits'], duration_ms: 4, kept_closures: [] });
  assert.equal(status(after(watching, limits)).text, 'patched store.limits · 4.0 ms');
  assert.ok(status(after(watching, e('error', { message: 'x'.repeat(500) }))).text.length <= 90);
});

test('colors and tooltips', () => {
  const level = (...events) => status(after(...events)).level;
  assert.equal(level(building), undefined);
  assert.equal(level(watching, patched), undefined);
  assert.equal(level(watching, restarting), 'warning');
  assert.equal(level(watching, restarting, building, watching), 'warning');
  assert.equal(level(watching, compileError), 'error');
  const tip = (...events) => status(after(...events)).tooltip;
  assert.match(tip(watching), /pid 7/);
  assert.match(tip(watching, compileError), /a\.go:3:2: undefined: x\nThe program runs the last good code/);
  assert.match(tip(watching, restarting, building, compileError), /pid 7[^]*The program runs the last good code/);
  assert.match(tip(watching, restarting, building, compileError, waiting), /No program runs/);
  assert.match(tip(watching, e('patched', { ...patched, kept_closures: ['main.run'] })), /old code:\n {2}main\.run/);
  const other = e('restarting', { reasons: ['uses cgo'] });
  assert.match(tip(watching, restarting, building, watching, other, building, watching, patched), /uses cgo\n.*store\.Pair, go\.mod changed$/);
  let s = after(watching);
  for (let i = 0; i < 20; i++) s = [restarting, building, watching].reduce(next, s);
  assert.equal(s.restarts.length, 5);
  // The state is not lost if the old program goes on.
  assert.deepEqual(after(watching, restarting, building, compileError, patched).restarts, []);
  assert.equal(after(watching, restarting, building, compileError, restarting, building, watching, patched).restarts.length, 1);
  assert.equal(after(watching, restarting, building, error, waiting, building, watching).restarts.length, 1);
});

test('nothing calls the new code', () => {
  const start = e('patched', { functions: ['main.routes', 'main.home', 'main.run'], duration_ms: 31.2, kept_closures: [], startup_only: ['main.routes', 'main.run'] });
  assert.deepEqual(texts(start, patched), ['patched, but only called at startup: main.routes, main.run', 'patched store.Name · 31 ms']);
  const s = status(after(watching, start));
  assert.equal(s.level, undefined);
  assert.match(s.tooltip, /  main\.run\nOnly called at startup, reload\.OnPatch or a restart runs the new code:\n  main\.routes\n  main\.run$/);
  // Another function runs on: the tooltip has both.
  const both = status(after(watching, start, e('still_running', { functions: ['main.home'] })));
  assert.equal(both.text, 'patched, but the old code still runs: main.home');
  assert.match(both.tooltip, /the next one is new:\n  main\.home\nOnly called at startup/);
});

test('the old code runs on', () => {
  const main = e('patched', { functions: ['main.loop', 'main.tick'], duration_ms: 31.2, kept_closures: [] });
  const still = e('still_running', { functions: ['main.loop'] });
  assert.deepEqual(texts(main, still, patched).slice(1), ['patched, but the old code still runs: main.loop', 'patched store.Name · 31 ms']);
  const s = status(after(watching, main, still));
  assert.equal(s.level, undefined);
  assert.match(s.tooltip, /Patched:\n  main\.loop\n  main\.tick\nStill in a call of the old code, the next one is new:\n  main\.loop$/);
  // About a patch that something else came after.
  const failed = after(watching, main, compileError);
  assert.equal(next(failed, still), failed);
});

test('the program crashes', () => {
  assert.deepEqual(texts(watching, ...crashed, waiting, building, compileError, waiting, building, watching), [
    'watching ./cmd/server', 'crashed: panic: boom', 'crashed: panic: boom', 'crashed: panic: boom',
    'building ./cmd/server', 'compile error', 'compile error', 'building ./cmd/server', 'watching ./cmd/server']);
  const s = after(watching, ...crashed, waiting);
  assert.equal(s.pid, undefined);
  assert.equal(status(s).level, 'error');
  assert.equal(status(s).tooltip, 'hgo run ./cmd/server\npanic: boom\n\tpanic: again\nThe next save starts it again.');
  // While the next one is built.
  assert.deepEqual(texts(watching, restarting, building, ...crashed, watching).slice(3), ['crashed: panic: boom', 'crashed: panic: boom', 'watching ./cmd/server']);
  // An exit after one is an exit.
  assert.equal(status(after(watching, ...crashed, waiting, building, watching, e('exited', { code: 3 }))).text, 'exited (3)');
});

test('a debugger is attached', () => {
  assert.deepEqual(texts(watching, held, patched, held, refused, patched), [
    'watching ./cmd/server', 'waiting for the debugger to go on', 'patched store.Name · 31 ms', 'waiting for the debugger to go on',
    'not patched: breakpoint in store.Name', 'patched store.Name · 31 ms']);
  const s = after(watching, compileError, refused); // it compiled
  assert.deepEqual(s.errors, []);
  assert.equal(status(s).level, 'warning');
  assert.match(status(s).tooltip, /pid 7[^]*clear it and save again/);
});

test('an event that it does not know changes nothing', () => {
  for (const events of [[], [building], [watching], [compileError], [restarting]]) {
    const s = after(...events);
    assert.equal(next(s, e('from_the_future', { pid: 1, message: 'x', errors: [1] })), s);
  }
  // Nor does a field that is missing.
  for (const name of ['building', 'watching', 'patched', 'unchanged', 'compile_error', 'error', 'waiting', 'warning', 'crashed', 'exited', 'restarting', 'waiting_for_debugger', 'refused', 'still_running']) {
    status(next(started('.'), { version: 1, event: name }));
    status(next(after(patched), { version: 1, event: name }));
  }
  const s = unknownVersion(after(watching, compileError));
  assert.deepEqual(s.errors, []);
  assert.match(status(s).text, /unknown/);
});

test('compile errors stay until they are fixed', () => {
  assert.deepEqual(after(watching, compileError).errors, [mistake]);
  assert.deepEqual(after(watching, compileError, e('warning', { message: 'x' }), error).errors, [mistake]);
  for (const fixed of [patched, e('unchanged'), watching]) assert.deepEqual(after(watching, compileError, fixed).errors, []);
  assert.deepEqual(after(watching, compileError, restarting, building).errors, [mistake]);
  const s = after(building, compileError);
  assert.deepEqual(ended(s, { code: 1, stopped: false }).errors, [mistake]);
  assert.deepEqual(ended(s, { code: 143, stopped: true }).errors, []);
});

test('how hgo ended', () => {
  const end = (s, how) => status(ended(s, { code: null, signal: null, stopped: false, ...how })).text;
  assert.equal(end(after(watching, e('exited', { code: 143 })), { code: 143, stopped: true }), 'stopped');
  assert.equal(end(after(watching, e('exited', { code: 0 })), { code: 0 }), 'stopped');
  assert.equal(end(after(watching, e('exited', { code: 3 })), { code: 3 }), 'exited (3)');
  assert.equal(end(after(watching), { signal: 'SIGKILL' }), 'exited (SIGKILL)');
  assert.equal(end(after(building, compileError), { code: 1 }), 'compile error');
  assert.equal(end(after(), { code: 2 }), 'error: hgo exited (2), see the output');
  assert.equal(end(after(), { error: new Error('no hgo') }), 'error: no hgo');
  assert.equal(ended(after(watching), { code: 0 }).pid, undefined);
});

test('names of functions', () => {
  for (const [name, want] of [
    ['main.main', 'main.main'],
    ['example.com/app/store.(*DB).Get', 'store.(*DB).Get'],
    ['example.com/app/store.Map[example.com/x/y.T]', 'store.Map[example.com/x/y.T]'],
    ['store.(*DB[a/b.T]).Get', 'store.(*DB[a/b.T]).Get'],
  ]) assert.equal(shortName(name), want);
});

test('the place of an error counts UTF-16 units, not bytes', () => {
  const at = (column, text) => { const p = place({ line: 5, column }, text); return [p.line, p.start, p.end]; };
  assert.deepEqual(at(2, '\tmissing()'), [4, 1, 8]);
  assert.deepEqual(at(15, '\tö := "🙂" + größe'), [4, 11, 12]); // the +
  assert.deepEqual(at(17, '\tö := "🙂" + größe'), [4, 13, 18]);
  assert.deepEqual(at(0, '\tx := 1'), [4, 1, 7]); // the line
  assert.deepEqual(at(99, 'short'), [4, 5, 5]); // the file has changed
  assert.deepEqual(at(3, undefined), [4, 0, 0]);
  assert.deepEqual(place({ line: 0, column: 0 }, undefined), { line: 0, start: 0, end: 0 });
});
