// One hgo process and the program it runs, from start to end.
'use strict';

const childProcess = require('node:child_process');
const { EventEmitter } = require('node:events');
const { EventReader, TextReader } = require('./events');

// How long stop waits, in milliseconds, before it asks a second time, on which
// hgo kills the program, and before it kills all of them. hgo kills a program
// that does not end after 5 seconds itself.
const PATIENT = { again: undefined, kill: 8000 };

// VS Code gives an extension 5 seconds when it closes.
const HURRIED = { again: 2000, kill: 4000 };

// Session runs hgo. It emits
//
//   'event', event    an event of hgo
//   'version', n      an event of a version that is not known
//   'text', text      what hgo and the program print
//   'end', how        hgo exited, and nothing follows: { code, signal, error,
//                     stopped }, as state.ended wants it
class Session extends EventEmitter {
  constructor({ command, args, cwd, env, platform = process.platform }) {
    super();
    this.windows = platform === 'win32';
    this.stopped = false;
    this.ended = new Promise((resolve) => this.once('end', resolve));
    this.child = childProcess.spawn(command, args, {
      cwd,
      env,
      shell: false,
      stdio: ['ignore', 'pipe', 'pipe'],
      windowsHide: true,
      // In a process group of their own, which reaches hgo, the program and
      // compilers that are left. On Windows it would open a console, and there
      // the program ends with hgo anyway (cmd/hgo/proc_windows.go).
      detached: !this.windows,
    });
    this.read();
  }

  read() {
    const { child } = this;
    const events = new EventReader();
    const text = new TextReader();
    let running = false; // the program, as far as hgo has said
    const tell = (lines) => {
      for (const l of lines) {
        if (l.event) {
          if (l.event.event === 'watching') running = true;
          else if (l.event.event === 'exited' || l.event.event === 'building') running = false;
          this.emit('event', l.event);
        } else if (l.version !== undefined) {
          this.emit('version', l.version);
        } else {
          this.emit('text', l.text + '\n');
        }
      }
    };
    const say = (t) => t && this.emit('text', t);
    child.stdout?.on('data', (chunk) => tell(events.push(chunk)));
    child.stderr?.on('data', (chunk) => say(text.push(chunk)));

    let over = false;
    const end = (how) => {
      if (over) return;
      over = true;
      clearTimeout(this.again);
      clearTimeout(this.kill);
      tell(events.end());
      say(text.end());
      // hgo was killed or crashed, and could not stop the program. (What a
      // program that has exited left behind is its own business.)
      if (running || how.signal) this.killAll();
      child.stdout?.destroy();
      child.stderr?.destroy();
      this.emit('end', { ...how, stopped: this.stopped });
    };
    child.on('error', (error) => {
      // Also for a signal that can't be sent; then it still runs.
      if (child.pid === undefined) end({ error });
    });
    child.on('exit', (code, signal) => {
      // A program that is left keeps the output open.
      const wait = setTimeout(end, 1000, { code, signal });
      child.on('close', () => {
        clearTimeout(wait);
        end({ code, signal });
      });
    });
  }

  // stop ends the program and hgo, and returns when they have.
  stop({ again, kill } = PATIENT) {
    const { child } = this;
    this.stopped = true;
    if (child.pid !== undefined && child.exitCode === null && child.signalCode === null) {
      // hgo passes this on to the program and waits for it. Windows has no
      // signals: Node ends hgo, and the system ends the program with it.
      child.kill('SIGTERM');
      clearTimeout(this.again);
      clearTimeout(this.kill);
      if (again !== undefined) this.again = setTimeout(() => child.kill('SIGTERM'), again);
      this.kill = setTimeout(() => this.killAll(), kill);
    }
    return this.ended;
  }

  killAll() {
    try {
      if (this.windows) this.child.kill('SIGKILL');
      else process.kill(-this.child.pid, 'SIGKILL');
    } catch {
      // Nothing is left.
    }
  }
}

module.exports = { Session, PATIENT, HURRIED };
