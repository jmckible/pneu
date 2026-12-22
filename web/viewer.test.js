// node --test web/viewer.test.js — the pure parts of the attachment viewer
// (web/static/viewer.js). Lives outside web/static so the embed doesn't serve it.
'use strict';
process.env.TZ = 'UTC'; // before any Date: UTC times render in "local" time
const test = require('node:test');
const assert = require('node:assert/strict');
const V = require('./static/viewer.js');
const M = require('./static/mailframe.js');

test('charset: the label, else utf-8', () => {
  assert.equal(V.charset('text/plain; charset=ISO-8859-1'), 'ISO-8859-1');
  assert.equal(V.charset('text/csv;charset="windows-1252"'), 'windows-1252');
  assert.equal(V.charset('application/json'), 'utf-8');
  assert.equal(V.charset(null), 'utf-8');
});

test('decode: by charset, unknown labels fall back to utf-8', () => {
  assert.equal(V.decode(new Uint8Array([0x63, 0x61, 0x66, 0xe9]), 'text/plain; charset=iso-8859-1'), 'café');
  assert.equal(V.decode(new TextEncoder().encode('café'), 'text/plain; charset=x-no-such-thing'), 'café');
  assert.equal(V.decode(new TextEncoder().encode('﻿a,b'), 'text/csv'), 'a,b');
});

// parse with caps too high to matter.
const parse = (text, delim, maxRows) => V.parseCSV(text, delim, maxRows, 1000, 1e6);

test('parseCSV: quotes, escapes, CRLF, breaks inside quotes', () => {
  const text = 'Point,Note\r\nP1,"Iron pin, found"\r\nP3,"Fence ""old"" line"\r\nP4,"Two-line\r\nnote"\r\n';
  assert.deepEqual(parse(text, ',', 100), {
    rows: [['Point', 'Note'], ['P1', 'Iron pin, found'], ['P3', 'Fence "old" line'], ['P4', 'Two-line\r\nnote']],
    rowsCut: false,
    colsCut: false,
  });
  // LF, no trailing newline, empty fields, a quote mid-field is literal.
  assert.deepEqual(parse('a,,c\nx"y,"",z', ',', 100).rows, [['a', '', 'c'], ['x"y', '', 'z']]);
  assert.deepEqual(parse('a\tb,c\n1\t2', '\t', 100).rows, [['a', 'b,c'], ['1', '2']]);
  assert.deepEqual(parse('', ',', 100).rows, []);
  assert.deepEqual(parse('a,\n', ',', 100).rows, [['a', '']]);
});

test('parseCSV: stops at maxRows', () => {
  assert.deepEqual(parse('1\n2\n3\n', ',', 2), { rows: [['1'], ['2']], rowsCut: true, colsCut: false });
  assert.deepEqual(parse('1\n2\n', ',', 2), { rows: [['1'], ['2']], rowsCut: false, colsCut: false });
});

test('parseCSV: keeps maxCols of each row, and parses the rest', () => {
  // The skipped fields still quote: the comma and newline inside one don't
  // start a field or a row.
  assert.deepEqual(V.parseCSV('a,b,c,"d,\ne"\n1,2\n', ',', 100, 2, 100), {
    rows: [['a', 'b'], ['1', '2']], rowsCut: false, colsCut: true,
  });
  assert.deepEqual(V.parseCSV('a,b\n1,2', ',', 100, 2, 100).colsCut, false);
  // A line of 100,000 commas is maxCols cells, not 100,001.
  const wide = V.parseCSV(','.repeat(100000) + '\nx', ',', V.CSV_ROWS + 1, V.CSV_COLS, V.CSV_CELLS);
  assert.equal(wide.rows[0].length, V.CSV_COLS);
  assert.deepEqual(wide.rows[1], ['x']);
  assert.equal(wide.colsCut, true);
  assert.equal(wide.rowsCut, false);
});

test('parseCSV: stops at maxCells', () => {
  // Three rows of three: the budget of 7 ends in the third row.
  assert.deepEqual(V.parseCSV('1,2,3\n4,5,6\n7,8,9\n', ',', 100, 10, 7), {
    rows: [['1', '2', '3'], ['4', '5', '6'], ['7']], rowsCut: true, colsCut: false,
  });
  // Spent exactly at a row's end, with more to come.
  assert.deepEqual(V.parseCSV('1,2\n3,4\n5,6', ',', 100, 10, 4), {
    rows: [['1', '2'], ['3', '4']], rowsCut: true, colsCut: false,
  });
  assert.deepEqual(V.parseCSV('1,2\n3,4\n', ',', 100, 10, 4).rowsCut, false);
  // The real caps: no more than CSV_CELLS cells, however the file is shaped.
  const line = Array(V.CSV_COLS).fill('x').join(',') + '\n';
  const big = V.parseCSV(line.repeat(V.CSV_ROWS), ',', V.CSV_ROWS + 1, V.CSV_COLS, V.CSV_CELLS);
  assert.equal(big.rows.reduce((n, r) => n + r.length, 0), V.CSV_CELLS);
  assert.equal(big.rows.length, V.CSV_CELLS / V.CSV_COLS);
  assert.equal(big.rowsCut, true);
});

test('icsFields: folded lines, escapes, TZID, organizer', () => {
  const ics = [
    'BEGIN:VCALENDAR', 'METHOD:REQUEST',
    'BEGIN:VEVENT',
    'DTSTART;TZID=America/Los_Angeles:20261003T093000',
    'DTEND;TZID=America/Los_Angeles:20261003T110000',
    'SUMMARY:Site visit\\, lot 14',
    'LOCATION:Gate\\; by the mailbox',
    'ORGANIZER;CN="Whitaker: Dana":mailto:dana@larkspur-survey.example',
    'DESCRIPTION:Walk the line.\\nBring boots\\, it may be ',
    ' muddy.',
    'BEGIN:VALARM', 'DESCRIPTION:Reminder', 'END:VALARM',
    'END:VEVENT', 'END:VCALENDAR', '',
  ].join('\r\n');
  assert.deepEqual(V.icsFields(ics), [
    ['Event', 'Site visit, lot 14'],
    ['Starts', 'Sat, Oct 3, 2026, 9:30 AM (America/Los_Angeles)'],
    ['Ends', 'Sat, Oct 3, 2026, 11:00 AM (America/Los_Angeles)'],
    ['Where', 'Gate; by the mailbox'],
    ['Organizer', 'Whitaker: Dana <dana@larkspur-survey.example>'],
    ['Details', 'Walk the line.\nBring boots, it may be muddy.'],
  ]);
});

test('icsFields: UTC and all-day', () => {
  const utc = 'BEGIN:VEVENT\nSUMMARY:Call\nDTSTART:20260105T233000Z\nEND:VEVENT\n';
  assert.deepEqual(V.icsFields(utc), [['Event', 'Call'], ['Starts', 'Mon, Jan 5, 2026, 11:30 PM']]);
  const day = 'BEGIN:VEVENT\nDTSTART;VALUE=DATE:20261003\nDTEND;VALUE=DATE:20261004\nEND:VEVENT';
  assert.deepEqual(V.icsFields(day), [['Date', 'Sat, Oct 3, 2026']]);
  const days = 'BEGIN:VEVENT\nDTSTART;VALUE=DATE:20261003\nDTEND;VALUE=DATE:20261006\nEND:VEVENT';
  assert.deepEqual(V.icsFields(days), [['Date', 'Sat, Oct 3, 2026'], ['Until', 'Mon, Oct 5, 2026']]);
  assert.equal(V.icsFields('BEGIN:VCALENDAR\nEND:VCALENDAR'), null);
});

test('size', () => {
  assert.equal(V.size(900), '900 B');
  assert.equal(V.size(2048), '2.0 KB');
  assert.equal(V.size(3.5 * 1024 * 1024), '3.5 MB');
});

test('partPrefix: the message prefix of a server-rendered part link, else nothing', () => {
  assert.equal(V.partPrefix('/part/personal/lot14-survey-1%40larkspur-survey.example/5'), '/part/personal/lot14-survey-1%40larkspur-survey.example/');
  for (const bad of ['/part/personal/5', '/part/personal/m%40x/5/6', '/part/personal/m%40x/', '/part/personal/m%40x/5?x=1',
    '/part/personal/m%40x/5#a', 'https://evil.example/part/a/b/5', '/status/a/b/5', '/part/a/b/x', '', undefined, null]) {
    assert.equal(V.partPrefix(bad), undefined, String(bad));
  }
});

test('imagesAsk: the POST /img path and part of a server-rendered part link, else nothing', () => {
  assert.deepEqual(V.imagesAsk('/part/personal/lot14-survey-1%40larkspur-survey.example/5'),
    { path: '/img/personal/lot14-survey-1%40larkspur-survey.example', part: 5 });
  assert.deepEqual(V.imagesAsk('/part/a/b/0'), { path: '/img/a/b', part: 0 });
  for (const bad of ['/part/a/b/05', '/part/a/b/x', '/part/a/b/', '/part/a/5', '/part/a/b/c/5', '/img/a/b/5', 'https://x.example/part/a/b/5',
    '/part/a/b/5?x', '/part/a/b/5#x', '/part/a/b/1234567890', null, undefined, '']) {
    assert.equal(V.imagesAsk(bad), null, String(bad));
  }
});

// D13 (docs/trackers.md 4d): an attachment's frame gets an image base, a
// map and an ask only once partBaseFor has taken the prefix its link
// gave, on the desk's origin and the phone's alike.
test('frameScope: an image base, a map and an ask only with a valid part prefix', () => {
  const gen = 'cd'.repeat(32);
  const images = { 'https://remote.example/a.png': '/img/personal/' + gen + '/0' };
  for (const origin of ['http://pneu.localhost:7317', 'https://host.tailnet-example.ts.net:7321']) {
    const ok = V.frameScope(M, '/part/personal/m%40x.example/5', origin, images, gen);
    assert.deepEqual(ok, { partBase: '/part/personal/m%40x.example/', imgBase: '/img/personal/' + gen + '/', images,
      ask: { path: '/img/personal/m%40x.example', part: 5 } });
    assert.equal(V.frameScope(M, '/part/personal/m%40x.example/5', origin, {}, '').imgBase, '');
    // partPrefix takes each of these; partBaseFor refuses it.
    for (const href of ['/part/personal/../5', '/part/personal/%2e%2e/5', '/part/personal/m%40x%2/5', '/part/personal/m x/5',
      "/part/personal/m'/5", '/part/personal/m;x/5']) {
      assert.ok(V.partPrefix(href), href);
      assert.deepEqual(V.frameScope(M, href, origin, images, gen), { partBase: '', imgBase: '', images: {}, ask: null }, href);
    }
    for (const href of ['/part/personal/5', 'https://evil.example/part/a/b/5', null, undefined]) {
      assert.deepEqual(V.frameScope(M, href, origin, images, gen), { partBase: '', imgBase: '', images: {}, ask: null }, String(href));
    }
  }
});

// The phone's Share: the file alone, fetched once, and a tap WebKit has let
// lapse by the time the file is here is answered by the next one.
test('sharer: shares the file, keeps it for a second tap, and says what failed', async () => {
  const named = (name) => Object.assign(new Error(name), { name });
  const rig = (over) => {
    const r = { said: [], shared: [], gets: 0, fail: [], getFail: 0 };
    const nav = Object.assign({
      canShare: () => true,
      share: (d) => { r.shared.push(d); const e = r.fail.shift(); return e ? Promise.reject(e) : Promise.resolve(); },
    }, over);
    r.s = V.sharer(nav, () => { r.gets++; return r.getFail-- > 0 ? Promise.reject(new Error('HTTP 500')) : Promise.resolve('FILE'); },
      (t) => r.said.push(t));
    return r;
  };
  let r = rig();
  await r.s.load();
  await r.s.tap();
  assert.deepEqual(r.shared, [{ files: ['FILE'] }]);
  assert.equal(r.gets, 1);
  assert.equal(r.said.at(-1), '');

  r = rig();
  r.fail = [named('NotAllowedError')];
  await r.s.tap();
  assert.equal(r.said.at(-1), 'Ready. Tap Share again.');
  await r.s.tap();
  assert.equal(r.shared.length, 2);
  assert.equal(r.gets, 1);

  r = rig();
  r.fail = [named('AbortError')];
  await r.s.tap();
  assert.equal(r.said.at(-1), '');

  r = rig();
  r.getFail = 1;
  await r.s.tap();
  assert.match(r.said.at(-1), /Could not get/);
  await r.s.tap();
  assert.equal(r.shared.length, 1);

  r = rig();
  await Promise.all([r.s.tap(), r.s.tap()]);
  assert.equal(r.shared.length, 1);

  for (const over of [{ share: undefined }, { canShare: undefined }, { canShare: () => false }]) {
    r = rig(over);
    await r.s.tap();
    assert.match(r.said.at(-1), /can’t share/);
    assert.equal(r.shared.length, 0);
  }
});
