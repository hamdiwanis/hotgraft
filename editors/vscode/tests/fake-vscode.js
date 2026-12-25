// A stand-in for the vscode module: as much of it as the extension uses, and
// an error for anything else.
'use strict';

const Module = require('node:module');
const path = require('node:path');

class Range {
  constructor(startLine, startCharacter, endLine, endCharacter) {
    this.start = { line: startLine, character: startCharacter };
    this.end = { line: endLine, character: endCharacter };
  }
}

class Diagnostic {
  constructor(range, message, severity) {
    Object.assign(this, { range, message, severity });
  }
}

class ThemeColor {
  constructor(id) {
    this.id = id;
  }
}

const file = (fsPath) => ({ scheme: 'file', fsPath, toString: () => `file://${fsPath}` });

// strict is o, but reading a property that it lacks is an error.
function strict(o, name) {
  return new Proxy(o, {
    get(o, key) {
      if (typeof key === 'string' && !(key in o)) throw new Error(`the stand-in has no ${name}.${key}`);
      return o[key];
    },
  });
}

// fake returns a module vscode for a window with these workspace folders, and
// what a test looks at: the output, status bar item, problems and messages.
function fake({ folders = [], settings = {}, trusted = true } = {}) {
  const seen = {
    output: '', // all of the output channel
    statuses: [], // every text of the status bar item
    problems: new Map(), // by path
    messages: [], // { kind, text, buttons }
    executed: [],
    picks: [], // the labels of each list to choose from
    commands: {},
    saved: undefined, // tells the extension that a document was saved
    memory: new Map(),
    editor: undefined, // path of the open file
    answer: () => undefined, // to a message
    pick: () => undefined, // from a list
    status: undefined,
  };
  let disposed = false;
  const alive = () => {
    if (disposed) throw new Error('used after it was disposed of');
  };
  const message = (kind) => async (text, ...buttons) => {
    alive();
    seen.messages.push({ kind, text, buttons });
    return seen.answer(text, buttons);
  };
  const item = {
    dispose() {},
    show() {
      alive();
      seen.status = { text: this.text, tooltip: this.tooltip, color: this.backgroundColor?.id };
      if (seen.statuses.at(-1) !== this.text) seen.statuses.push(this.text);
    },
  };
  const uris = folders.map((f, index) => ({ uri: file(f), name: path.basename(f), index }));
  const vscode = strict({
    Range, Diagnostic, ThemeColor,
    DiagnosticSeverity: strict({ Error: 0 }, 'DiagnosticSeverity'),
    StatusBarAlignment: strict({ Left: 1 }, 'StatusBarAlignment'),
    Uri: strict({ file }, 'Uri'),
    window: strict({
      get activeTextEditor() {
        return seen.editor && { document: { uri: file(seen.editor) } };
      },
      createOutputChannel: () => strict({
        append(text) { alive(); seen.output += text; },
        appendLine(text) { alive(); seen.output += text + '\n'; },
        show: () => alive(),
        dispose() {},
      }, 'OutputChannel'),
      createStatusBarItem: () => item,
      showErrorMessage: message('error'),
      showWarningMessage: message('warning'),
      showInformationMessage: message('information'),
      async showQuickPick(items) {
        seen.picks.push(items.map((i) => i.label));
        return seen.pick(items);
      },
    }, 'window'),
    workspace: strict({
      isTrusted: trusted,
      workspaceFolders: uris.length > 0 ? uris : undefined,
      getWorkspaceFolder: (uri) => uris.find((f) => (uri.fsPath + path.sep).startsWith(f.uri.fsPath + path.sep)),
      getConfiguration: () => ({ get: (name) => settings[name] }),
      onDidSaveTextDocument(f) {
        seen.saved = (p) => f({ uri: file(p) });
        return { dispose() {} };
      },
    }, 'workspace'),
    languages: strict({
      createDiagnosticCollection: () => strict({
        clear() { alive(); seen.problems.clear(); },
        set(uri, list) { alive(); seen.problems.set(uri.fsPath, list); },
        delete(uri) { alive(); seen.problems.delete(uri.fsPath); },
        dispose() {},
      }, 'DiagnosticCollection'),
    }, 'languages'),
    commands: strict({
      registerCommand(name, run) {
        seen.commands[name] = run;
        return { dispose() {} };
      },
      async executeCommand(...args) { seen.executed.push(args); },
    }, 'commands'),
  }, 'vscode');

  const context = strict({
    subscriptions: [],
    workspaceState: { get: (k) => seen.memory.get(k), update: async (k, v) => void seen.memory.set(k, v) },
  }, 'context');
  return { vscode, seen, context, dispose: () => { disposed = true; } };
}

// load loads the extension with that module as vscode, as VS Code does. Each
// call gives a new one.
function load(vscode) {
  const main = require.resolve('../src/extension.js');
  delete require.cache[main];
  const original = Module._load;
  Module._load = function (request, ...rest) {
    return request === 'vscode' ? vscode : original.call(this, request, ...rest);
  };
  try {
    return require(main);
  } finally {
    Module._load = original;
  }
}

module.exports = { fake, load };
