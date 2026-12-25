// What hgo is doing, from its events, and how the status bar says it.
'use strict';

// A state is never changed; next, ended and unknownVersion return a new one.
//
//   phase     idle, building, watching, patched, unchanged, held (by a
//             debugger), restarting, failed, stopped, or unknown (events of
//             another version)
//   package   what hgo runs, as in its messages: ./cmd/server
//   pid       the program's process id; undefined while none runs
//   errors    the compile errors that are not fixed yet
//   failure   what failed: 'compile error', 'crashed', 'not patched' or 'error'
//   message   why it failed
//   reasons   why the program was restarted, until something else happens
//   due       the restart that hgo is about, like those in restarts
//   restarts  the last restarts, newest first: { time, reasons }
//   code      the exit code of the program, or of hgo
const idle = { phase: 'idle', errors: [], reasons: [], restarts: [] };

// started is the state when hgo is started for a package.
function started(pkg) {
  return { ...idle, phase: 'building', package: pkg };
}

const list = (v) => (Array.isArray(v) ? v : []);
const RESTARTS = 5;

// lost adds the restart that was due to the last ones: the old program is gone.
// If the build fails before that, it goes on.
const lost = (s) => ({ due: undefined, restarts: s.due ? [s.due, ...s.restarts].slice(0, RESTARTS) : s.restarts });

// next returns the state after an event. One that it does not know changes
// nothing: hgo may have more of them than this code.
function next(s, e) {
  switch (e.event) {
    case 'building':
      // For a restart, the reasons are still what matters, and the old program
      // runs until the build is done, or on if it fails.
      return { ...s, phase: s.phase === 'restarting' ? s.phase : 'building', package: e.package ?? s.package };
    case 'watching':
      return { ...s, phase: 'watching', package: e.package ?? s.package, pid: e.pid, packages: e.packages, errors: [], ...lost(s),
        reasons: s.phase === 'restarting' ? s.reasons : [] };
    case 'patched':
      return { ...s, phase: 'patched', functions: [...list(e.functions), ...list(e.variables)], ms: e.duration_ms ?? 0, kept: list(e.kept_closures), startup: list(e.startup_only), old: [], errors: [], reasons: [] };
    case 'still_running': // a moment after patched
      return s.phase === 'patched' ? { ...s, old: list(e.functions) } : s;
    case 'unchanged':
      return { ...s, phase: 'unchanged', errors: [], reasons: [] };
    case 'compile_error':
      return { ...s, phase: 'failed', failure: 'compile error', message: e.message, errors: list(e.errors), reasons: [] };
    case 'error':
      return { ...s, phase: 'failed', failure: 'error', message: e.message, reasons: [] };
    case 'waiting_for_debugger':
      return { ...s, phase: 'held', reasons: [] };
    case 'refused': // a debugger has breakpoints in the way
      return { ...s, phase: 'failed', failure: 'not patched', message: e.message, functions: list(e.functions), errors: [], reasons: [] };
    case 'waiting': // comes after an error
      return { ...s, phase: 'failed', pid: undefined, ...lost(s) };
    case 'restarting': {
      const reasons = list(e.reasons);
      return { ...s, phase: 'restarting', reasons, due: { time: e.time, reasons } };
    }
    case 'crashed': // exited and waiting follow, or the build that is under way goes on
      return { ...s, phase: 'failed', failure: 'crashed', message: e.message, pid: undefined, errors: [], reasons: [] };
    case 'exited':
      if (s.phase === 'failed' && s.failure === 'crashed') return s; // which says more
      return { ...s, phase: 'stopped', pid: undefined, code: e.code, reasons: [] };
    default:
      return s;
  }
}

// unknownVersion is the state once hgo wrote an event of another version.
function unknownVersion(s) {
  return { ...s, phase: 'unknown', errors: [], reasons: [] };
}

// ended returns the state after hgo exited: with an exit code, by a signal, or
// because it could not be started (error). stopped: that was asked for.
function ended(s, { code, signal, error, stopped }) {
  s = { ...s, pid: undefined, reasons: [] };
  if (error) return { ...s, phase: 'failed', failure: 'error', message: error.message };
  // Nobody will tell when the errors are fixed.
  if (stopped) return { ...s, phase: 'stopped', code: undefined, errors: [] };
  // hgo ends after a failed first build. That it ended says less than why.
  if (s.phase === 'failed') return s;
  code = signal ?? code;
  if (s.phase === 'building' && code) { // a wrong flag, for one
    return { ...s, phase: 'failed', failure: 'error', message: `hgo exited (${code}), see the output` };
  }
  return { ...s, phase: 'stopped', code };
}

// shortName drops the package path of a function, up to the package's name:
// example.com/app/store.(*DB).Get is store.(*DB).Get, as in hgo's messages.
function shortName(name) {
  const end = name.search(/[[(]/);
  return name.slice(name.lastIndexOf('/', end < 0 ? undefined : end) + 1);
}

// some joins the first items: "a, b +3 more".
function some(items, n) {
  const more = items.length > n ? ` +${items.length - n} more` : '';
  return items.slice(0, n).join(', ') + more;
}

const duration = (ms) => `${ms < 10 ? ms.toFixed(1) : Math.round(ms)} ms`;

function cut(text, n) {
  return text.length > n ? text.slice(0, n - 1) + '…' : text;
}

const firstLine = (text) => String(text ?? '').split('\n', 1)[0];

// status returns what the status bar shows: an icon, text, a tooltip, and
// level, which is 'error', 'warning' or undefined.
function status(s) {
  const show = (icon, text, level) => ({ icon, text: cut(text, 90), tooltip: tooltip(s), level });
  const why = some(s.reasons, 1);
  switch (s.phase) {
    case 'building':
      return show('sync~spin', `building ${s.package}`);
    case 'watching':
      return why ? show('debug-restart', `restarted: ${why}`, 'warning') : show('eye', `watching ${s.package}`);
    case 'patched':
      if (s.old.length > 0) return show('info', `patched, but the old code still runs: ${some(s.old.map(shortName), 2)}`);
      if (s.startup.length > 0) return show('info', `patched, but only called at startup: ${some(s.startup.map(shortName), 2)}`);
      return show('check', `patched ${some(s.functions.map(shortName), 2)} · ${duration(s.ms)}`);
    case 'unchanged':
      return show('eye', 'saved, nothing to patch');
    case 'held':
      return show('debug-pause', 'waiting for the debugger to go on', 'warning');
    case 'restarting':
      return show('sync~spin', `restarting: ${why}`, 'warning');
    case 'failed': {
      if (s.failure === 'not patched') return show('warning', `not patched: breakpoint in ${some(s.functions.map(shortName), 2)}`, 'warning');
      const first = s.failure === 'error' || s.failure === 'crashed' ? `: ${firstLine(s.message)}` : '';
      return show('error', (s.failure ?? 'error') + first, 'error');
    }
    case 'unknown':
      return show('question', 'running (unknown events)', 'warning');
    case 'stopped':
      return s.code ? show('debug-stop', `exited (${s.code})`, 'warning') : show('debug-stop', 'stopped');
    default:
      return show('debug-stop', 'not started');
  }
}

function tooltip(s) {
  const lines = [];
  if (s.package) lines.push(`hgo run ${s.package}` + (s.pid ? ` · pid ${s.pid}` : ''));
  if (s.phase === 'failed') {
    lines.push(...String(s.message ?? '').split('\n').slice(0, 10));
    if (s.failure === 'compile error') lines.push(s.pid ? 'The program runs the last good code.' : 'No program runs.');
    if (s.failure === 'crashed') lines.push('The next save starts it again.');
  }
  if (s.phase === 'patched') {
    lines.push('Patched:', ...listed(s.functions));
    if (s.old.length > 0) lines.push('Still in a call of the old code, the next one is new:', ...listed(s.old));
    if (s.startup.length > 0) lines.push('Only called at startup, reload.OnPatch or a restart runs the new code:', ...listed(s.startup));
    if (s.kept.length > 0) lines.push('Closures that exist already keep their old code:', ...listed(s.kept));
  }
  if (s.phase === 'unknown') lines.push('This hgo writes events that the extension does not know. Update the extension.');
  if (s.restarts.length > 0) {
    lines.push('', 'Last restarts (state is lost):');
    for (const r of s.restarts) {
      const time = new Date(r.time);
      lines.push(`  ${isNaN(time) ? '' : time.toLocaleTimeString() + '  '}${some(r.reasons, 5)}`);
    }
  }
  return lines.join('\n');
}

function listed(names) {
  const lines = names.slice(0, 15).map((n) => `  ${shortName(n)}`);
  if (names.length > 15) lines.push(`  +${names.length - 15} more`);
  return lines;
}

// place returns where an error is, for an editor that counts lines and UTF-16
// units from 0: { line, start, end }. Go counts lines and bytes from 1, and
// has 0 for a column that it does not know. text is the line, if it can be
// read. The place ends with the word that it begins.
function place(error, text) {
  const line = Math.max(0, (error.line || 1) - 1);
  if (text === undefined) return { line, start: 0, end: 0 };
  if (!error.column) return { line, start: text.length - text.trimStart().length, end: text.length };
  const start = Buffer.from(text).subarray(0, error.column - 1).toString().length;
  const word = /^(?:[\p{L}\p{N}_]+|.)/u.exec(text.slice(start));
  return { line, start, end: start + (word ? word[0].length : 0) };
}

module.exports = { idle, started, next, unknownVersion, ended, shortName, status, place };
