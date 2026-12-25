'use strict';

const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

// tempDir returns a folder that is removed after the test t, once stop has ended
// what runs in it: Windows does not remove the folder a process is in.
function tempDir(t, stop = () => {}) {
  // The real path: on macOS and Windows the temp folder has another name too.
  const dir = fs.realpathSync.native(fs.mkdtempSync(path.join(os.tmpdir(), 'hgv-')));
  t.after(async () => {
    await stop();
    await fs.promises.rm(dir, { recursive: true, force: true, maxRetries: 20, retryDelay: 100 });
  });
  return dir;
}

// writeFiles writes files, given by their path in dir with slashes.
function writeFiles(dir, files) {
  for (const [name, content] of Object.entries(files)) {
    const file = path.join(dir, ...name.split('/'));
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, content);
  }
}

// until waits until ok returns something, and returns that. what says what
// was missing, a text or a function. The first build on a new machine compiles
// the standard library, which can take minutes.
async function until(what, ok, seconds = 180) {
  for (const end = Date.now() + seconds * 1000; ; await new Promise((r) => setTimeout(r, 10))) {
    const v = ok();
    if (v) return v;
    if (Date.now() > end) throw new Error(`still not: ${typeof what === 'function' ? what() : what}`);
  }
}

// running reports whether there is a process pid.
function running(pid) {
  try {
    process.kill(pid, 0);
  } catch (e) {
    return e.code !== 'ESRCH';
  }
  if (process.platform === 'linux') { // it may be dead, with nobody to ask how it ended
    try {
      return !/^State:\s+Z/m.test(fs.readFileSync(`/proc/${pid}/status`, 'utf8'));
    } catch {
      return false;
    }
  }
  return true;
}

module.exports = { tempDir, writeFiles, until, running };
