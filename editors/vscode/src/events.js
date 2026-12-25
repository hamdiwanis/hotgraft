// The output of hgo run -json: events on standard output, one JSON object per
// line, and text for people on standard error, from hgo and the program.
// docs/guide/cli.md of hotgraft describes the events.
'use strict';

const { StringDecoder } = require('node:string_decoder');

// VERSION is the version of the events that this code knows. It only changes
// if a field is removed or means something else.
const VERSION = 1;

// parseLine says what a line of standard output is: { event }, an event;
// { version }, an event of a version that this code does not know; or
// { text }, something else. It returns undefined for an empty line.
function parseLine(line) {
  if (line.trim() === '') return undefined;
  let value;
  try {
    value = JSON.parse(line);
  } catch {
    return { text: line };
  }
  if (value === null || typeof value !== 'object' || typeof value.event !== 'string' || typeof value.version !== 'number') {
    return { text: line };
  }
  return value.version === VERSION ? { event: value } : { version: value.version };
}

// EventReader reads events from the pieces that a stream comes in, which can
// end anywhere, also inside a character.
class EventReader {
  constructor() {
    this.decoder = new StringDecoder('utf8');
    this.rest = '';
  }

  // push returns what parseLine says about each line that chunk completes.
  push(chunk) {
    return this.lines(this.decoder.write(chunk));
  }

  // end returns the same for a last line without an end.
  end() {
    return this.lines(this.decoder.end() + '\n');
  }

  lines(text) {
    const lines = (this.rest + text).split('\n');
    this.rest = lines.pop();
    return lines.map((l) => parseLine(l.replace(/\r$/, ''))).filter(Boolean);
  }
}

// Colors, cursor movements and window titles; an output channel shows them as
// they are.
const ESCAPE = /\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-OQ-WYZ\\^_])/g;
const PART_OF_ESCAPE = /\x1b(?:\[[0-?]*[ -/]*|\][^\x07\x1b]*\x1b?)?$/;

// TextReader makes text without terminal escapes from the pieces of a stream.
class TextReader {
  constructor() {
    this.decoder = new StringDecoder('utf8');
    this.rest = '';
  }

  push(chunk) {
    return this.clean(this.decoder.write(chunk));
  }

  // end returns what is left at the end of the stream.
  end() {
    return this.clean(this.decoder.end());
  }

  clean(text) {
    text = (this.rest + text).replace(ESCAPE, '');
    const part = PART_OF_ESCAPE.exec(text);
    // A long one is not one.
    this.rest = part && part[0].length < 1000 ? part[0] : '';
    return this.rest ? text.slice(0, part.index) : text;
  }
}

module.exports = { VERSION, parseLine, EventReader, TextReader };
