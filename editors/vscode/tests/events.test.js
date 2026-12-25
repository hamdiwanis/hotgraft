'use strict';

const assert = require('node:assert/strict');
const test = require('node:test');
const { parseLine, EventReader, TextReader } = require('../src/events');

test('a line is an event, one of another version, or text', () => {
  const event = { version: 1, time: '2026-12-25T09:30:00.120Z', event: 'exited', code: 0 };
  assert.deepEqual(parseLine(JSON.stringify(event)), { event });
  assert.deepEqual(parseLine('{"version":1,"event":"new","field":[1]}'), { event: { version: 1, event: 'new', field: [1] } });
  assert.deepEqual(parseLine('{"version":2,"event":"patched"}'), { version: 2 });
  for (const text of ['hello', '{"version":1,"event":"patched"', '{}', 'null', '1', '[]', '"a"', '{"version":1}', '{"event":"a"}', '{"version":"1","event":"a"}', '{"version":1,"event":2}']) {
    assert.deepEqual(parseLine(text), { text });
  }
  assert.equal(parseLine(''), undefined);
  assert.equal(parseLine(' '), undefined);
});

test('events in pieces of any size', () => {
  const events = [{ version: 1, event: 'a', name: 'größe 世界 🙂' }, { version: 1, event: 'b' }];
  const bytes = Buffer.from(JSON.stringify(events[0]) + '\nnot one\r\n\n' + JSON.stringify(events[1]) + '\r\nhalf');
  const want = [{ event: events[0] }, { text: 'not one' }, { event: events[1] }, { text: 'half' }];
  for (let size = 1; size <= bytes.length; size++) {
    const r = new EventReader();
    const got = [];
    for (let i = 0; i < bytes.length; i += size) got.push(...r.push(bytes.subarray(i, i + size)));
    assert.deepEqual(got, want.slice(0, 3), `pieces of ${size}`);
    assert.deepEqual([...got, ...r.end()], want, `pieces of ${size}`);
  }
});

test('text without terminal escapes, in pieces of any size', () => {
  const bytes = Buffer.from('\x1b[31mrot\x1b[0m ü🙂\n\x1b]0;title\x07a\x1b]8;;http://x\x1b\\b\x1b[1;2Hc [0m d\x1b[');
  for (let size = 1; size <= bytes.length; size++) {
    const r = new TextReader();
    let got = '';
    for (let i = 0; i < bytes.length; i += size) got += r.push(bytes.subarray(i, i + size));
    assert.equal(got + r.end(), 'rot ü🙂\nabc [0m d', `pieces of ${size}`);
  }
});
