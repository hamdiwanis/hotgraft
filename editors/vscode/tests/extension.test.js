// The extension with a stand-in for VS Code and one for hgo: run.js, which
// Node runs for "node run -json -- .", so that a process is really started.
'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const { fake, load } = require('./fake-vscode');
const { tempDir, writeFiles, until, running } = require('./helpers');

const windows = process.platform === 'win32';

// What each run.js begins with. emit writes an event.
const HGO = `
const emit = (event, fields) => process.stdout.write(JSON.stringify({ version: 1, time: new Date().toISOString(), event, ...fields }) + '\\n');
const start = (pid = process.pid) => {
  emit('building', { package: process.argv[4], dir: process.cwd() });
  emit('watching', { package: process.argv[4], dir: process.cwd(), pid, packages: 1 });
};
const stay = () => setInterval(() => {}, 1000);
const child = require('node:child_process');
`;

// open returns the extension in a window with a workspace that has a main
// package and a run.js that does what hgo says.
function open(t, hgo, { files = { 'main.go': 'package main\n' }, settings = {}, folders, ...options } = {}) {
  const dir = tempDir(t);
  writeFiles(dir, { ...files, 'run.js': HGO + hgo });
  const window = fake({ folders: folders?.(dir) ?? [dir], settings: { hgoPath: process.execPath, ...settings }, ...options });
  const extension = load(window.vscode);
  const { seen } = window;
  t.after(() => extension.deactivate());
  return {
    ...window, dir, extension,
    run: (name) => seen.commands[`hotgraft.${name}`](),
    status: (text) => until(() => `status ${text}, but ${seen.statuses.join(' | ')}\n${seen.output}`, () => seen.status?.text.includes(text)),
  };
}

test('package.json has what the code uses', () => {
  const manifest = require('../package.json');
  const { seen, vscode, context } = fake();
  load(vscode).activate(context);
  assert.deepEqual(manifest.contributes.commands.map((c) => c.command).sort(), Object.keys(seen.commands).sort());
  const settings = manifest.contributes.configuration.properties;
  assert.deepEqual(Object.keys(settings).sort(), ['env', 'hgoArgs', 'hgoPath', 'programArgs', 'startOnOpen'].map((s) => `hotgraft.${s}`));
  assert.equal(settings['hotgraft.startOnOpen'].default, false);
  assert.equal(manifest.capabilities.untrustedWorkspaces.supported, false);
  assert.equal(manifest.dependencies, undefined);
  assert.equal(seen.status, undefined); // nothing to show before the first start
});

test('events that are cut, unknown, or none', async (t) => {
  const w = open(t, `
const later = (s) => new Promise((r) => setTimeout(() => { process.stdout.write(s); r(); }, 50));
(async () => {
  start();
  emit('from_the_future', { pid: 'x', errors: 7 });
  await later('{"version":1,"event":"patched","functions":["m/a.gr');
  await later(Buffer.from('ö').subarray(0, 1));
  await later(Buffer.from('ö').subarray(1));
  await later('ße"],"duration_ms":12,"kept_closures":[]}');
  await later('\\nnot an event\\n');
  process.stderr.write('\\x1b[31mred\\x1b[0m\\n');
  stay();
})();`);
  w.extension.activate(w.context);
  await w.run('start');
  await w.status('patched a.größe · 12 ms');
  await until('output', () => w.seen.output.includes('red\n'));
  assert.deepEqual(w.seen.statuses, ['$(sync~spin) hgo: building .', '$(eye) hgo: watching .', '$(check) hgo: patched a.größe · 12 ms']);
  assert.match(w.seen.output, /^not an event$/m);
  assert.doesNotMatch(w.seen.output, /\x1b/);
  assert.deepEqual(w.seen.messages, []);
  await w.run('stop');
  await w.status('stopped');
});

test('events of another version are not interpreted', async (t) => {
  const w = open(t, `
for (const event of ['building', 'compile_error']) console.log(JSON.stringify({ version: 2, event, errors: ['?'] }));
console.error('hello');
stay();`);
  w.extension.activate(w.context);
  await w.run('start');
  await w.status('unknown events');
  await until('output', () => w.seen.output.includes('hello\n'));
  assert.deepEqual(w.seen.messages.map((m) => m.kind), ['warning']); // once
  assert.match(w.seen.messages[0].text, /version 2/);
  assert.equal(w.seen.problems.size, 0);
  await w.run('stop');
  await w.status('stopped');
});

test('problems', async (t) => {
  const w = open(t, `
const path = require('node:path');
const file = path.join(process.cwd(), 'main.go');
start();
emit('compile_error', { message: 'x', errors: [
  { file, line: 2, column: 7, message: 'undefined: b' }, { file, line: 1, column: 0, message: 'no column' },
  { file: path.join(process.cwd(), 'gone.go'), line: 3, column: 2, message: 'gone' }] });
process.stderr.write('ready\\n');
require('node:fs').watch('.', (_, name) => { if (name === 'go') process.exit(1); });
stay();`, { files: { 'main.go': 'package main\n/*ü*/ bcd()\n' } });
  w.extension.activate(w.context);
  await w.run('start');
  await w.status('compile error');
  const main = path.join(w.dir, 'main.go');
  assert.deepEqual([...w.seen.problems.keys()], [main, path.join(w.dir, 'gone.go')]);
  const [b, line] = w.seen.problems.get(main);
  // Column 7 is the byte after the comment, one further than the character.
  assert.deepEqual([b.range.start, b.range.end, b.message, b.source], [{ line: 1, character: 5 }, { line: 1, character: 6 }, 'undefined: b', 'hgo']);
  assert.deepEqual([line.range.start, line.range.end], [{ line: 0, character: 0 }, { line: 0, character: 12 }]);
  assert.equal(w.seen.status.color, 'statusBarItem.errorBackground');
  // While hgo runs, it says when they are fixed.
  w.seen.saved(main);
  assert.equal(w.seen.problems.size, 2);
  await until('ready', () => w.seen.output.includes('ready'));
  writeFiles(w.dir, { go: '' });
  await until('the end', () => { w.seen.saved(main); return w.seen.problems.size === 1; });
});

test('hgo cannot be started', async (t) => {
  for (const [name, settings, want] of [
    ['not there', { hgoPath: 'no-such-hgo' }, /no-such-hgo was not found.*go install/],
    ['a wrong setting', { hgoArgs: '-v' }, /hgoArgs must be a list/],
    ['too old', { hgoArgs: [] }, /too old/],
  ]) {
    await t.test(name, async (t) => {
      const w = open(t, `console.error('flag provided but not defined: -json\\nUsage of run:'); process.exit(2);`, { settings });
      w.seen.answer = (_, buttons) => buttons[0];
      w.extension.activate(w.context);
      await w.run('start');
      await w.status('error');
      await until('a message', () => w.seen.messages.length === 1 && w.seen.executed.length === 1);
      assert.match(w.seen.messages[0].text, want);
      assert.deepEqual(w.seen.executed, [['workbench.action.openSettings', 'hotgraft']]);
    });
  }
});

test('settings reach hgo as they are', async (t) => {
  const odd = ['a b', '"', "'", '$HOME', '%PATH%', '; exit', '*', ''];
  const w = open(t, `
console.error('got ' + JSON.stringify([process.argv.slice(2), process.env.HGV, process.cwd()]) + '.');
stay();`, { settings: { hgoArgs: odd, programArgs: odd, env: { HGV: '$(touch x) & b' } } });
  w.extension.activate(w.context);
  await w.run('start');
  const got = await until('arguments', () => /^got (.*)\.$/m.exec(w.seen.output));
  assert.deepEqual(JSON.parse(got[1]), [[...odd, '-json', '--', '.', ...odd], '$(touch x) & b', w.dir]);
  assert.deepEqual(fs.readdirSync(w.dir).sort(), ['main.go', 'run.js']);
});

test('which package', async (t) => {
  const two = { 'lib.go': 'package lib\n', 'cmd/a/main.go': 'package main\n', 'cmd/b/main.go': 'package main\n' };
  const start = async (t, files, prepare) => {
    const w = open(t, 'start(); stay();', { files });
    prepare?.(w);
    w.extension.activate(w.context);
    await w.run('start');
    return w;
  };
  await t.test('of the open file', async (t) => {
    const w = await start(t, two, (w) => { w.seen.editor = path.join(w.dir, 'cmd', 'b', 'main.go'); });
    await w.status('watching ./cmd/b');
    assert.deepEqual(w.seen.picks, []);
  });
  await t.test('asks', async (t) => {
    const w = await start(t, two, (w) => {
      w.seen.editor = path.join(w.dir, 'lib.go');
      w.seen.pick = (items) => items.find((i) => i.label === './cmd/b');
    });
    await w.status('watching ./cmd/b');
    // Restarts the same without asking.
    await w.run('restart');
    await w.status('watching ./cmd/b');
    await w.run('stop');
    w.seen.pick = () => undefined; // the list is closed
    await w.run('start');
    assert.deepEqual(w.seen.picks, [['./cmd/a', './cmd/b'], ['./cmd/b', './cmd/a']]);
    assert.match(w.seen.status.text, /stopped/);
  });
  await t.test('the open file or the workspace folder', async (t) => {
    const w = await start(t, { ...two, 'lib.go': 'package main\n' }, (w) => { w.seen.editor = path.join(w.dir, 'cmd', 'a', 'main.go'); });
    assert.deepEqual(w.seen.picks, [['./cmd/a', '.']]);
    assert.equal(w.seen.status, undefined);
  });
  await t.test('none', async (t) => {
    const w = await start(t, { 'lib.go': 'package lib\n' });
    assert.match(w.seen.messages[0].text, /no Go main package/);
  });
  await t.test('no folder', async (t) => {
    const w = open(t, '', { folders: () => [] });
    w.extension.activate(w.context);
    await w.run('start');
    assert.match(w.seen.messages[0].text, /Open the folder/);
  });
});

test('start while one runs', async (t) => {
  const w = open(t, `start(); console.error('pid ' + process.pid + '.'); stay();`, { files: { 'cmd/a/main.go': 'package main\n', 'cmd/b/main.go': 'package main\n' } });
  w.extension.activate(w.context);
  w.seen.editor = path.join(w.dir, 'cmd', 'a', 'main.go');
  await w.run('start');
  await w.status('watching ./cmd/a');
  const [, pid] = await until('the pid', () => /^pid (\d+)\.$/m.exec(w.seen.output));
  await w.run('start');
  assert.match(w.seen.messages[0].text, /already runs \.\/cmd\/a/);
  assert.ok(running(pid));
  w.seen.answer = (_, buttons) => buttons[0];
  w.seen.editor = path.join(w.dir, 'cmd', 'b', 'main.go');
  await w.run('start');
  await w.status('watching ./cmd/b');
  assert.ok(!running(pid));
  // The last command wins, whatever the others are waiting for.
  await Promise.all([w.run('restart'), w.run('restart'), w.run('stop')]);
  assert.match(w.seen.status.text, /stopped/);
});

test('start on opening', async (t) => {
  const files = { 'cmd/a/main.go': 'package main\n', 'cmd/b/main.go': 'package main\n' };
  await t.test('off', async (t) => {
    const w = open(t, 'start(); stay();');
    w.extension.activate(w.context);
    await new Promise((r) => setTimeout(r, 200));
    assert.equal(w.seen.output, '');
  });
  await t.test('the last one', async (t) => {
    const w = open(t, 'start(); stay();', { files, settings: { startOnOpen: true } });
    w.seen.memory.set('last', { folder: w.dir, dir: path.join(w.dir, 'cmd', 'b') });
    w.extension.activate(w.context);
    await w.status('watching ./cmd/b');
    assert.deepEqual(w.seen.picks, []);
  });
  await t.test('no package', async (t) => {
    const w = open(t, '', { files: { 'lib.go': 'package lib\n' }, settings: { startOnOpen: true } });
    w.extension.activate(w.context);
    await until('output', () => /no Go main package/.test(w.seen.output));
    assert.deepEqual(w.seen.messages, []);
  });
});

test('nothing runs in a workspace that is not trusted', async (t) => {
  const w = open(t, `require('node:fs').writeFileSync('ran', '');`, { trusted: false, settings: { startOnOpen: true } });
  w.extension.activate(w.context);
  await w.run('start');
  await w.run('restart');
  await new Promise((r) => setTimeout(r, 300));
  assert.deepEqual(fs.readdirSync(w.dir).sort(), ['main.go', 'run.js']);
  assert.equal(w.seen.output, '');
  assert.match(w.seen.messages[0].text, /trust/);
});

test('hgo that does not end is killed, and what it runs', { skip: windows && 'the real hgo has the system do this on Windows' }, async (t) => {
  const w = open(t, `
process.on('SIGTERM', () => console.error('again'));
const p = child.spawn(process.execPath, ['-e', 'process.on("SIGTERM", () => {}); setInterval(() => {}, 1000)'], { stdio: 'inherit' });
start(p.pid);
process.stderr.write('pids ' + process.pid + ' ' + p.pid + '.\\n');
stay();`);
  w.extension.activate(w.context);
  await w.run('start');
  const [, hgo, program] = await until('pids', () => /^pids (\d+) (\d+)\.$/m.exec(w.seen.output));
  const t0 = Date.now();
  const closing = w.extension.deactivate();
  w.dispose(); // VS Code does not wait before it does this
  await closing;
  assert.ok(Date.now() - t0 < 4900, 'in the 5 seconds that VS Code gives');
  await until('both have ended', () => !running(hgo) && !running(program), 5);
});

test('hgo that crashes leaves no program', { skip: windows && 'the real hgo has the system do this on Windows' }, async (t) => {
  for (const [name, crash, want] of [['killed', `process.kill(process.pid, 'SIGKILL')`, 'exited (SIGKILL)'], ['panic', 'process.exit(2)', 'exited (2)'],
    // The program goes on while the next one is built.
    ['panic during the build for a restart', `{ emit('restarting', { reasons: ['x'] }); emit('building'); process.exit(2); }`, 'exited (2)']]) {
    await t.test(name, async (t) => {
      const w = open(t, `
const p = child.spawn(process.execPath, ['-e', 'setInterval(() => {}, 1000)'], { stdio: 'inherit' });
start(p.pid);
process.stderr.write('pid ' + p.pid + '.\\n', () => setTimeout(() => ${crash}, 100));`);
      w.extension.activate(w.context);
      await w.run('start');
      const [, program] = await until('pid', () => /^pid (\d+)\.$/m.exec(w.seen.output));
      await w.status(want);
      await until('the program has ended', () => !running(program), 5);
    });
  }
});
