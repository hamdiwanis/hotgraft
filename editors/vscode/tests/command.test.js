'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const test = require('node:test');
const { readSettings, hgoArguments, packageArgument, environment, findHgo } = require('../src/command');
const { tempDir, writeFiles } = require('./helpers');

test('settings', () => {
  const read = (settings) => readSettings((name) => settings[name]);
  assert.deepEqual(read({}), { hgoPath: 'hgo', hgoArgs: [], programArgs: [], env: {} });
  assert.throws(() => read({ hgoArgs: '-tags dev' }), /hgoArgs must be a list/);
  assert.throws(() => read({ programArgs: ['-n', 1] }), /programArgs must be a list/);
  assert.throws(() => read({ env: { A: 1 } }), /env must be/);
  assert.throws(() => read({ env: ['A=1'] }), /env must be/);
});

test('arguments stay as they are', () => {
  const odd = ['-ldflags', '-X main.v="a b"', '$(touch x)', '; rm', '', '-json=false'];
  const args = hgoArguments({ hgoArgs: odd, programArgs: ['--', ...odd] }, './cmd/server');
  assert.deepEqual(args, ['run', ...odd, '-json', '--', './cmd/server', '--', ...odd]);
});

test('the package is relative to the workspace folder', () => {
  const root = path.resolve('/src/app');
  assert.equal(packageArgument(root, root), '.');
  assert.equal(packageArgument(root, path.join(root, 'cmd', 'server')), './cmd/server');
  assert.equal(packageArgument(root, path.join(root, '-x')), './-x');
  assert.equal(packageArgument(root, path.join(root, '..x')), './..x');
  assert.equal(packageArgument(root, path.resolve('/src/other')), path.resolve('/src/other'));
});

test('environment', () => {
  const base = { PATH: '/bin', HOME: '/root', VSCODE_PID: '1', ELECTRON_RUN_AS_NODE: '1', PWD: '/' };
  assert.deepEqual(environment({ A: 'b c', HOME: null }, '/src', base, 'linux'), { PATH: '/bin', PWD: '/src', A: 'b c' });
  assert.deepEqual(environment({ PATH: 'C:\\go' }, 'C:\\src', { Path: 'C:\\x', a: '1' }, 'win32'), { a: '1', PATH: 'C:\\go' });
  assert.deepEqual(environment({ path: null }, 'C:\\src', { Path: 'C:\\x' }, 'win32'), {});
  assert.equal(base.HOME, '/root');
});

test('where hgo is', (t) => {
  const dir = tempDir(t);
  const exe = process.platform === 'win32' ? '.exe' : '';
  writeFiles(dir, { [`work/hgo${exe}`]: '', [`bin/hgo${exe}`]: '', [`go/bin/hgo${exe}`]: '', 'plain/hgo.txt': '', [`dir/hgo${exe}/x`]: '' });
  const at = (...p) => path.join(dir, ...p);
  for (const d of ['work', 'bin', 'go/bin']) fs.chmodSync(at(d, 'hgo' + exe), 0o755);
  const cwd = at('work');
  const PATH = (...dirs) => dirs.join(path.delimiter);
  const none = at('none');
  assert.equal(findHgo('hgo', cwd, { PATH: PATH(at('dir'), at('plain'), at('bin')), GOPATH: none }), at('bin', 'hgo' + exe));
  assert.equal(findHgo('hgo', cwd, { PATH: at('plain'), GOPATH: PATH(none, at('go')) }), at('go', 'bin', 'hgo' + exe));
  assert.equal(findHgo('hgo', cwd, { PATH: '', GOBIN: at('bin'), GOPATH: at('go') }), at('bin', 'hgo' + exe));
  // Never by its name alone in the workspace.
  assert.equal(findHgo('hgo', cwd, { PATH: PATH('', '.', 'work'), GOPATH: none }), undefined);
  assert.equal(findHgo('./hgo', cwd, { PATH: '' }), at('work', 'hgo' + exe));
  assert.equal(findHgo('../bin/hgo', cwd, { PATH: '' }), at('bin', 'hgo' + exe));
  assert.equal(findHgo(at('bin', 'hgo'), cwd, {}), at('bin', 'hgo' + exe));
  assert.equal(findHgo(at('nowhere', 'hgo'), cwd, {}), undefined);
  assert.equal(findHgo('~/no/such/hgo', cwd, {}), undefined);
  const home = path.relative(os.homedir(), at('bin', 'hgo'));
  if (!path.isAbsolute(home)) assert.equal(findHgo(`~/${home}`, cwd, {}), at('bin', 'hgo' + exe));
});
