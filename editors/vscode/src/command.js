// How hgo is called: the settings, its arguments and environment, and where it
// is. Nothing here goes through a shell; each argument is an item of a list.
'use strict';

const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

// readSettings returns the settings, checked: VS Code accepts any value in
// settings.json. get returns a setting by name. An error says which is wrong.
function readSettings(get) {
  const strings = (name) => {
    const v = get(name) ?? [];
    if (!Array.isArray(v) || !v.every((a) => typeof a === 'string')) {
      throw new Error(`hotgraft.${name} must be a list of strings, one for each argument`);
    }
    return v;
  };
  const env = get('env') ?? {};
  if (typeof env !== 'object' || Array.isArray(env) || !Object.values(env).every((v) => v === null || typeof v === 'string')) {
    throw new Error('hotgraft.env must be an object whose values are strings, or null to remove a variable');
  }
  const hgoPath = get('hgoPath') || 'hgo';
  if (typeof hgoPath !== 'string') throw new Error('hotgraft.hgoPath must be a string');
  return { hgoPath, hgoArgs: strings('hgoArgs'), programArgs: strings('programArgs'), env };
}

// hgoArguments returns the arguments of hgo to run pkg, the folder of a main
// package. -json comes after the user's flags, where it wins over -json=false.
function hgoArguments(settings, pkg) {
  return ['run', ...settings.hgoArgs, '-json', '--', pkg, ...settings.programArgs];
}

// packageArgument returns dir as an argument for hgo in the folder cwd.
function packageArgument(cwd, dir) {
  const rel = path.relative(cwd, dir).split(path.sep).join('/');
  if (rel === '') return '.';
  return path.isAbsolute(rel) || rel === '..' || rel.startsWith('../') ? dir : `./${rel}`;
}

// environment returns the variables for hgo: those of this process, with the
// changes in extra.
function environment(extra, cwd, base = process.env, platform = process.platform) {
  const env = {};
  const set = (name, value) => {
    if (platform === 'win32') { // Path and PATH are the same
      for (const n of Object.keys(env)) if (n.toUpperCase() === name.toUpperCase()) delete env[n];
    }
    if (value === null || value === undefined) delete env[name];
    else env[name] = value;
  };
  for (const [name, value] of Object.entries(base)) {
    // VS Code's own, which would change what a program that starts VS Code or
    // Electron does. Its terminal does not have them either.
    if (!/^(VSCODE_|ELECTRON_RUN_AS_NODE$)/.test(name)) set(name, value);
  }
  // Go programs take the name of their folder from PWD, so that errors are in
  // the folder that is open, and not in the one a symbolic link points to.
  if (platform !== 'win32') set('PWD', cwd);
  for (const [name, value] of Object.entries(extra)) set(name, value);
  return env;
}

// findHgo returns the path of hgo, or undefined. A bare name is not left to
// the system: on Windows that would run an hgo.exe in the workspace first.
function findHgo(name, cwd, env = process.env, platform = process.platform) {
  const windows = platform === 'win32';
  const file = windows && !/\.exe$/i.test(name) ? name + '.exe' : name;
  const program = (f) => (isProgram(f, windows) ? f : undefined);
  if (/[/\\]/.test(file)) {
    return program(path.resolve(cwd, file.replace(/^~(?=[/\\])/, () => os.homedir())));
  }
  const value = (key) => {
    const k = windows ? Object.keys(env).find((n) => n.toUpperCase() === key) : key;
    return (k && env[k]) || '';
  };
  const goPath = value('GOPATH') || path.join(os.homedir(), 'go');
  const dirs = [...value('PATH').split(path.delimiter), value('GOBIN'), ...goPath.split(path.delimiter).map((d) => d && path.join(d, 'bin'))];
  // A relative folder would be one in the workspace.
  return dirs.filter((d) => path.isAbsolute(d)).map((d) => path.join(d, file)).find(program);
}

function isProgram(file, windows) {
  try {
    fs.accessSync(file, windows ? fs.constants.F_OK : fs.constants.X_OK);
    return fs.statSync(file).isFile();
  } catch {
    return false;
  }
}

module.exports = { readSettings, hgoArguments, packageArgument, environment, findHgo };
