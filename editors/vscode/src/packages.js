// Finds the folders with a main package, by the rules of the go command for
// which folders and files count.
'use strict';

const fs = require('node:fs/promises');
const path = require('node:path');

// packageName returns the name in the package clause of a Go file, or
// undefined if the go command leaves the file out: such a file (go run gen.go)
// is often a main package among those of another.
function packageName(source) {
  // Only comments come before the clause.
  let rest = source.replace(/^\uFEFF/, '');
  for (;;) {
    rest = rest.trimStart();
    if (rest.startsWith('//')) {
      const end = rest.indexOf('\n');
      const line = end < 0 ? rest : rest.slice(0, end);
      if (/^\/\/(go:build|\s*\+build)\s+ignore\s*$/.test(line)) return undefined;
      rest = end < 0 ? '' : rest.slice(end);
    } else if (rest.startsWith('/*')) {
      const end = rest.indexOf('*/');
      if (end < 0) return undefined;
      rest = rest.slice(end + 2);
    } else {
      return /^package\s+([\p{L}_][\p{L}\p{N}_]*)/u.exec(rest)?.[1];
    }
  }
}

const isSource = (name) => name.endsWith('.go') && !name.endsWith('_test.go') && !/^[._]/.test(name);

// isMain reports whether dir has a main package.
async function isMain(dir) {
  let entries;
  try {
    entries = await fs.readdir(dir, { withFileTypes: true });
  } catch {
    return false; // deleted, or not readable
  }
  return hasMain(dir, entries);
}

async function hasMain(dir, entries) {
  for (const e of entries) {
    if (e.isDirectory() || !isSource(e.name)) continue;
    const name = packageName(await fs.readFile(path.join(dir, e.name), 'utf8').catch(() => ''));
    if (name) return name === 'main'; // the others have the same
  }
  return false;
}

// findMain returns the folders in root, itself included, with a main package,
// in order.
async function findMain(root) {
  const found = [];
  const look = async (dir) => {
    let entries;
    try {
      entries = await fs.readdir(dir, { withFileTypes: true });
    } catch {
      return;
    }
    if (await hasMain(dir, entries)) found.push(dir);
    for (const e of entries) {
      if (e.isDirectory() && !/^[._]|^(vendor|testdata|node_modules)$/.test(e.name)) await look(path.join(dir, e.name));
    }
  };
  await look(root);
  return found.sort();
}

module.exports = { packageName, isMain, findMain };
