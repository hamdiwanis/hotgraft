// The part of the extension that uses the API of VS Code: commands, the status
// bar, the Problems view and the output.
'use strict';

const fs = require('node:fs');
const path = require('node:path');
const vscode = require('vscode');
const command = require('./command');
const packages = require('./packages');
const { Session, HURRIED } = require('./session');
const state = require('./state');

const OUTDATED = 'This hgo is too old for the extension: hgo run has no -json. Install a newer one.';

// Controller runs one hgo at a time.
class Controller {
  constructor(context) {
    this.memory = context.workspaceState;
    this.state = state.idle;
    this.session = undefined; // while hgo runs
    this.target = undefined; // what it runs, or ran last: { folder, dir }
    this.turn = 0; // counts what the user asked for; the last one wins
    this.closed = false;

    this.output = vscode.window.createOutputChannel('hotgraft');
    this.problems = vscode.languages.createDiagnosticCollection('hotgraft');
    this.item = vscode.window.createStatusBarItem('hotgraft.status', vscode.StatusBarAlignment.Left);
    this.item.name = 'hotgraft';
    this.item.command = 'hotgraft.showOutput';
    const register = (name, run) => vscode.commands.registerCommand(name, run);
    context.subscriptions.push(
      this.output, this.problems, this.item,
      register('hotgraft.start', () => this.start()),
      register('hotgraft.stop', () => this.stop()),
      register('hotgraft.restart', () => this.restart()),
      register('hotgraft.showOutput', () => this.output.show(true)),
      vscode.workspace.onDidSaveTextDocument((doc) => {
        // Without hgo nobody says whether that fixed the errors in it.
        if (!this.session) this.problems.delete(doc.uri);
      }),
    );
  }

  // start runs hgo for a package that it finds or asks for.
  async start({ opened = false } = {}) {
    // VS Code does not load the extension there (package.json); this makes
    // sure of it.
    if (!vscode.workspace.isTrusted) {
      vscode.window.showWarningMessage('hotgraft runs programs only in a workspace that you trust.');
      return;
    }
    const target = await this.choose(opened);
    if (!target) return;
    if (this.session) {
      const pkg = this.state.package;
      const same = target.dir === this.target.dir;
      const go = same ? 'Restart' : 'Stop It and Start the Other';
      const answer = await vscode.window.showInformationMessage(
        same ? `hgo already runs ${pkg}.` : `hgo runs ${pkg}, and the extension runs one program at a time.`, go);
      if (answer !== go) return;
    }
    if (!opened) this.output.show(true);
    await this.launch(target);
  }

  async stop() {
    this.turn++;
    await this.halt(true);
  }

  async restart() {
    if (!this.target) return this.start();
    await this.launch(this.target);
  }

  // close stops hgo when the window closes or the extension is turned off.
  close() {
    this.closed = true;
    this.turn++;
    return this.session?.stop(HURRIED);
  }

  // halt stops hgo and waits until it is gone. A second time, if the user asks
  // for it, does not wait for the program.
  async halt(again) {
    if (!this.session) return;
    await (this.session.stopped && !again ? this.session.ended : this.session.stop());
  }

  // choose returns the package to run: { folder, dir }, or undefined.
  async choose(opened) {
    const folders = (vscode.workspace.workspaceFolders ?? []).filter((f) => f.uri.scheme === 'file').map((f) => f.uri.fsPath);
    const say = (text) => {
      if (opened) this.output.appendLine(`hotgraft: ${text}`);
      else vscode.window.showErrorMessage(text);
    };
    if (folders.length === 0) return say('Open the folder of a Go program first.');
    const last = this.memory.get('last');
    if (opened && last && folders.includes(last.folder) && await packages.isMain(last.dir)) return last;

    // The folder of the open file and the workspace folder, or else all.
    const found = new Map();
    const add = (folder, dir) => found.has(dir) || found.set(dir, { folder, dir });
    const uri = vscode.window.activeTextEditor?.document.uri;
    const here = uri?.scheme === 'file' ? vscode.workspace.getWorkspaceFolder(uri)?.uri.fsPath : undefined;
    if (here && await packages.isMain(path.dirname(uri.fsPath))) add(here, path.dirname(uri.fsPath));
    for (const folder of here ? [here] : folders) {
      if (await packages.isMain(folder)) add(folder, folder);
    }
    if (found.size === 0) {
      for (const folder of folders) for (const dir of await packages.findMain(folder)) add(folder, dir);
    }

    const all = [...found.values()];
    if (all.length === 0) return say('There is no Go main package in this workspace.');
    if (all.length === 1) return all[0];
    all.sort((a, b) => (b.dir === last?.dir) - (a.dir === last?.dir));
    const items = all.map((target) => ({
      label: command.packageArgument(target.folder, target.dir),
      description: folders.length > 1 ? path.basename(target.folder) : undefined,
      target,
    }));
    const picked = await vscode.window.showQuickPick(items, { placeHolder: 'Package to run with hgo' });
    return picked?.target;
  }

  // launch runs hgo for target, after the one that runs now.
  async launch(target) {
    const turn = ++this.turn;
    await this.halt();
    if (turn !== this.turn) return;
    this.target = target;
    this.memory.update('last', target);
    const cwd = target.folder;
    const pkg = command.packageArgument(cwd, target.dir);
    this.show(state.started(pkg));

    let session;
    try {
      const config = vscode.workspace.getConfiguration('hotgraft', vscode.Uri.file(target.dir));
      const settings = command.readSettings((name) => config.get(name));
      const env = command.environment(settings.env, cwd);
      const hgo = command.findHgo(settings.hgoPath, cwd, env);
      if (!hgo) {
        throw new Error(`${settings.hgoPath} was not found. Install it with "go install github.com/hamdiwanis/hotgraft/cmd/hgo@latest", or set hotgraft.hgoPath.`);
      }
      const args = command.hgoArguments(settings, pkg);
      this.output.appendLine(`hotgraft: ${[hgo, ...args].join(' ')} (in ${cwd})`);
      session = new Session({ command: hgo, args, cwd, env });
    } catch (error) {
      this.fail(error);
      return;
    }
    this.session = session;
    let events = 0;
    let head = ''; // the first of what it prints
    session.on('event', (e) => {
      events++;
      this.show(state.next(this.state, e));
    });
    session.on('version', (v) => {
      if (this.state.phase === 'unknown') return;
      this.show(state.unknownVersion(this.state));
      if (!this.closed) vscode.window.showWarningMessage(`This hgo writes events of version ${v}, which the extension does not know. The output is shown; update the extension for the rest.`);
    });
    session.on('text', (text) => {
      if (head.length < 1000) head += text;
      if (!this.closed) this.output.append(text);
    });
    session.on('end', (how) => {
      this.session = undefined;
      if (events === 0 && how.code === 2 && head.includes('not defined: -json')) how = { error: new Error(OUTDATED) };
      if (how.error) this.fail(how.error);
      else this.show(state.ended(this.state, how));
    });
  }

  // fail reports why hgo could not be started.
  async fail(error) {
    this.show(state.ended(this.state, { error }));
    if (this.closed) return;
    this.output.appendLine(`hotgraft: ${error.message}`);
    const settings = 'Open Settings';
    if (await vscode.window.showErrorMessage(error.message, settings) === settings) {
      vscode.commands.executeCommand('workbench.action.openSettings', 'hotgraft');
    }
  }

  // show makes the status bar and the Problems view show the state s.
  show(s) {
    const before = this.state;
    this.state = s;
    if (this.closed || s === before) return;
    const { icon, text, tooltip, level } = state.status(s);
    this.item.text = `$(${icon}) hgo: ${text.replaceAll('$(', '$ (')}`; // $( begins an icon
    this.item.tooltip = tooltip;
    this.item.backgroundColor = level && new vscode.ThemeColor(`statusBarItem.${level}Background`);
    this.item.show();
    if (s.errors !== before.errors) this.showProblems(s.errors);
  }

  showProblems(errors) {
    const files = new Map();
    for (const e of errors) {
      if (!files.has(e.file)) files.set(e.file, { lines: readLines(e.file), found: [] });
      const { lines, found } = files.get(e.file);
      const { line, start, end } = state.place(e, lines[e.line - 1]);
      const d = new vscode.Diagnostic(new vscode.Range(line, start, line, end), e.message, vscode.DiagnosticSeverity.Error);
      d.source = 'hgo';
      found.push(d);
    }
    this.problems.clear();
    for (const [file, { found }] of files) this.problems.set(vscode.Uri.file(file), found);
  }
}

function readLines(file) {
  try {
    return fs.readFileSync(file, 'utf8').split(/\r?\n/);
  } catch {
    return [];
  }
}

let controller;

function activate(context) {
  controller = new Controller(context);
  // Not returned: until activate is done, commands wait.
  if (vscode.workspace.getConfiguration('hotgraft').get('startOnOpen') === true) controller.start({ opened: true });
}

function deactivate() {
  return controller?.close();
}

module.exports = { activate, deactivate };
