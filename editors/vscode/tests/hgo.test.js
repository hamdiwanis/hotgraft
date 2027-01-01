// The extension, with a stand-in for VS Code, and a real hgo that runs a small
// Go program. hgo is built from the checkout around this folder, or is the one
// that the environment variable HGO names.
'use strict';

const assert = require('node:assert/strict');
const childProcess = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const test = require('node:test');
const { fake, load } = require('./fake-vscode');
const { tempDir, writeFiles, until, running } = require('./helpers');

const windows = process.platform === 'win32';

// The program counts, which shows that it keeps its state, and says when it
// was asked to end.
const program = ({ greeting = '"one"', field = '', print = 'fmt.Println(greet(c), c.n)' } = {}) => ({
  'go.mod': 'module example.com/app\n\ngo 1.25\n',
  'names/names.go': `package names\n\nfunc Name() string { return ${greeting} }\n`,
  'cmd/count/main.go': `package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"example.com/app/names"
)

type counter struct {
	n int
	${field}
}

func greet(c *counter) string { c.n++; return "count " + names.Name() }

func main() {
	fmt.Fprintln(os.Stderr, "pid", os.Getpid())
	end := make(chan os.Signal, 1)
	signal.Notify(end, os.Interrupt, syscall.SIGTERM)
	c := &counter{}
	for {
		tick(c)
		select {
		case <-end:
			os.WriteFile("ended", nil, 0o600)
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func tick(c *counter) { ${print} }
`,
});

const hgo = process.env.HGO || build();

function build() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'hgv-'));
  process.on('exit', () => fs.rmSync(dir, { recursive: true, force: true }));
  const file = path.join(dir, windows ? 'hgo.exe' : 'hgo');
  childProcess.execFileSync('go', ['build', '-o', file, './cmd/hgo'], { cwd: path.join(__dirname, '..', '..', '..'), stdio: 'inherit' });
  return file;
}

// open opens a window for the program. hgo makes its temporary files in tmp.
function open(t, source) {
  let dir = tempDir(t, () => extension.deactivate());
  const tmp = tempDir(t);
  writeFiles(dir, program(source));
  if (!windows) { // opened by a symbolic link: errors have to be in the same files
    const link = path.join(tmp, 'link');
    fs.symlinkSync(dir, link);
    dir = link;
  }
  const env = { TMPDIR: tmp, TMP: tmp, TEMP: tmp, XDG_RUNTIME_DIR: null };
  const window = fake({ folders: [dir], settings: { hgoPath: hgo, env } });
  const extension = load(window.vscode);
  extension.activate(window.context);
  const { seen } = window;
  return {
    ...window, dir, tmp, extension,
    run: (name) => seen.commands[`hotgraft.${name}`](),
    save: (source) => writeFiles(dir, program(source)),
    status: (re) => until(() => `${re}, but ${seen.statuses.join(' | ')}\n${seen.output}`, () => re.exec(seen.status?.text)),
    // prints waits for a line of the output that is not there yet.
    prints(re) {
      const from = seen.output.length;
      return until(() => `${re} in the output:\n${seen.output}`, () => re.exec(seen.output.slice(from)));
    },
  };
}

const pidOf = (w) => Number([...w.seen.output.matchAll(/^pid (\d+)$/gm)].at(-1)[1]);

// left returns the temporary folders of hgo that are still there, without the
// one for the sockets of all programs.
const left = (w) => fs.readdirSync(w.tmp).filter((n) => n !== 'link' && n !== `hotgraft-${process.getuid?.()}`);

test('edits of a program that runs', async (t) => {
  const w = open(t);
  const { seen } = w;
  let pid;

  await t.test('start', async () => {
    await w.run('start');
    await w.status(/^\$\(eye\) hgo: watching \.[\\/]cmd[\\/]count$/);
    await w.prints(/^count one \d+$/m);
    pid = pidOf(w);
    assert.match(seen.status.tooltip, new RegExp(`pid ${pid}$`, 'm'));
    assert.match(seen.output, /^hgo ● watching \.\/?.*count/mu);
    assert.ok(left(w).length > 0);
  });

  await t.test('patch', async () => {
    w.save({ greeting: '"two"' });
    await w.status(/^\$\(check\) hgo: patched names\.Name · [\d.]+ ms$/);
    const [, n] = await w.prints(/^count two (\d+)$/m);
    assert.ok(Number(n) > 1, 'it began to count again');
    assert.equal(pidOf(w), pid);
  });

  await t.test('compile error', async () => {
    w.save({ greeting: '"ü" + missing' });
    await w.status(/^\$\(error\) hgo: compile error$/);
    const file = path.join(w.dir, 'names', 'names.go');
    assert.deepEqual([...seen.problems.keys()], [file]);
    const [d] = seen.problems.get(file);
    const text = fs.readFileSync(file, 'utf8').split('\n')[2];
    assert.deepEqual([d.message, d.range.start, d.range.end], ['undefined: missing',
      { line: 2, character: text.indexOf('missing') }, { line: 2, character: text.indexOf('missing') + 7 }]);
    await w.prints(/^count two \d+$/m); // the last good code
    assert.match(seen.status.tooltip, /last good code/);
    // Going back to the code that runs fixes it too.
    w.save({ greeting: '"two"' });
    await w.status(/nothing to patch/);
    assert.equal(seen.problems.size, 0);
  });

  await t.test('restart', async () => {
    w.save({ greeting: '"three"', field: 'more int' });
    await w.status(/^\$\(debug-restart\) hgo: restarted: type changed: main\.counter, and main\.main uses it/);
    await w.prints(/^count three \d+$/m);
    assert.ok(seen.statuses.some((s) => s.startsWith('$(sync~spin) hgo: restarting: type changed: main.counter, and')));
    assert.equal(seen.status.color, 'statusBarItem.warningBackground');
    assert.ok(!running(pid));
    assert.notEqual(pidOf(w), pid);
    pid = pidOf(w);
    w.save({ greeting: '"four"', field: 'more int' });
    await w.status(/patched/);
    assert.match(seen.status.tooltip, /type changed: main\.counter, and/);
    assert.deepEqual(seen.messages, []); // no pop-ups
  });

  await t.test('a restart that does not build', async () => {
    w.save({ greeting: '"five"', field: 'more missing' });
    await w.status(/compile error/);
    w.save({ greeting: '"five"', field: 'more string' });
    await w.status(/restarted: .*main\.counter/);
    assert.equal(seen.problems.size, 0);
    pid = pidOf(w);
  });

  await t.test('crash', async () => {
    w.save({ greeting: 'func() string { panic("boom") }()', field: 'more string' });
    await w.status(/^\$\(error\) hgo: crashed: panic: boom$/);
    await until('the program has ended', () => !running(pid), 5);
    w.save({ greeting: '"six"', field: 'more string' });
    await w.status(/watching/);
    await w.prints(/^count six \d+$/m);
    pid = pidOf(w);
  });

  await t.test('stop', async () => {
    await w.run('stop');
    assert.equal(seen.status.text, '$(debug-stop) hgo: stopped');
    await until('the program has ended', () => !running(pid), 5);
    if (!windows) { // which has no signals
      assert.ok(fs.existsSync(path.join(w.dir, 'ended')), 'the program was not asked to end');
      assert.deepEqual(left(w), []);
    }
  });

  await t.test('first build fails', async () => {
    w.save({ greeting: 'missing' });
    await w.run('start');
    await w.status(/compile error/);
    const file = path.join(w.dir, 'names', 'names.go');
    assert.equal(seen.problems.get(file)[0].message, 'undefined: missing');
    // hgo ends then, so nobody would say that it is fixed.
    await until('hgo has ended', () => { seen.saved(file); return seen.problems.size === 0; });
  });
});

test('the window closes', async (t) => {
  const w = open(t);
  await w.run('start');
  await w.status(/watching/);
  await w.prints(/^count one \d+$/m);
  const closing = w.extension.deactivate();
  w.dispose();
  await closing;
  await until('the program has ended', () => !running(pidOf(w)), 5);
  if (!windows) assert.deepEqual(left(w), []);
});

test('it closes during the build', async (t) => {
  const w = open(t);
  await w.run('start');
  await w.prints(/building/);
  await w.extension.deactivate();
  if (!windows) assert.deepEqual(left(w), []);
  assert.doesNotMatch(w.seen.output, /^pid/m);
});

// VS Code's process is killed and can stop nothing. The program prints nothing
// more, so it does not notice either.
test('the editor crashes', { skip: windows && 'hgo notices with the next event there' }, async (t) => {
  const dir = tempDir(t);
  writeFiles(dir, program({ print: 'greet(c)' }));
  writeFiles(dir, { 'editor.js': `
const { fake, load } = require(${JSON.stringify(require.resolve('./fake-vscode'))});
const w = fake({ folders: [${JSON.stringify(dir)}], settings: { hgoPath: ${JSON.stringify(hgo)} } });
load(w.vscode).activate(w.context);
w.seen.commands['hotgraft.start']();
setInterval(() => {
  const pid = /^pid (\\d+)$/m.exec(w.seen.output);
  if (pid && /watching/.test(w.seen.status.text)) console.log(pid[1] + '.');
}, 50);
` });
  const editor = childProcess.spawn(process.execPath, [path.join(dir, 'editor.js')], { stdio: ['ignore', 'pipe', 'inherit'] });
  t.after(() => editor.kill('SIGKILL'));
  let out = '';
  editor.stdout.on('data', (d) => { out += d; });
  const [, pid] = await until('the program runs', () => /^(\d+)\.$/m.exec(out));
  assert.ok(running(pid));
  editor.kill('SIGKILL');
  await until('the program has ended', () => !running(pid), 10);
});
