'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const test = require('node:test');
const { packageName, isMain, findMain } = require('../src/packages');
const { tempDir, writeFiles } = require('./helpers');

test('the package clause', () => {
  for (const [source, want] of [
    ['package main\n', 'main'],
    ['\uFEFFpackage main', 'main'],
    ['// package a\n\n/* package b */ /**/\r\n\r\npackage  store // c\n', 'store'],
    ['//go:build linux\n\npackage größe\n', 'größe'],
    ['//go:build ignore\n\npackage main\n', undefined],
    ['// +build ignore\n\npackage main\n', undefined],
    ['//go:build ignore_not\n\npackage main\n', 'main'],
    ['', undefined], ['// only', undefined], ['/* open', undefined], ['import "a"', undefined],
  ]) assert.equal(packageName(source), want, source);
});

test('folders with a main package', async (t) => {
  const dir = tempDir(t);
  writeFiles(dir, {
    'go.mod': 'module m\n',
    'lib.go': 'package m\n', 'gen.go': '//go:build ignore\n\npackage main\n',
    'cmd/a/main_test.go': 'package main_test\n', 'cmd/a/main.go': 'package main\n', 'cmd/a/z.go': 'package main\n',
    'cmd/b/b.go': 'package main\n', 'cmd/c/x_test.go': 'package main\n', 'cmd/d/README': 'package main\n',
    'tools/other/go.mod': 'module other\n', 'tools/other/main.go': 'package main\n',
    'vendor/v/main.go': 'package main\n', 'testdata/t/main.go': 'package main\n', '.hidden/main.go': 'package main\n',
    '_x/main.go': 'package main\n', 'node_modules/n/main.go': 'package main\n', 'cmd/e/_main.go': 'package main\n',
  });
  assert.deepEqual((await findMain(dir)).map((d) => path.relative(dir, d).split(path.sep).join('/')), ['cmd/a', 'cmd/b', 'tools/other']);
  assert.equal(await isMain(dir), false);
  assert.equal(await isMain(path.join(dir, 'cmd', 'a')), true);
  assert.equal(await isMain(path.join(dir, 'nowhere')), false);
  assert.deepEqual(await findMain(path.join(dir, 'nowhere')), []);
});
