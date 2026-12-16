// Tests of web/term-screen.js, the terminal's screen (docs/modules.md, Terminals). go test runs them with the layout
// conformance suite (TestLayoutConformanceNode), when node is installed.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { Screen, key } from './web/term-screen.js';

test('text, line breaks and wrapping', () => {
  const s = new Screen(10, 3);
  s.write('hello\r\nworld\r\n');
  assert.equal(s.text(), 'hello\nworld');
  s.write('0123456789ab');
  assert.equal(s.text(), 'world\n0123456789\nab', 'a full line wraps on the next character, scrolling');
  assert.deepEqual(s.back.map(l => l.map(c => c[0]).join('').trimEnd()), ['hello']);
  s.write('\x08\x08X');
  assert.equal(s.text().split('\n')[2], 'Xb');
});

test('cursor moves, erasing, inserting and deleting', () => {
  const s = new Screen(10, 4);
  s.write('aaaa\r\nbbbb\r\ncccc\r\ndddd');
  s.write('\x1b[2;3H\x1b[K');
  assert.equal(s.text(), 'aaaa\nbb\ncccc\ndddd');
  s.write('\x1b[1;1H\x1b[2P');
  assert.equal(s.text().split('\n')[0], 'aa');
  s.write('\x1b[3;2H\x1b[2@');
  assert.equal(s.text().split('\n')[2], 'c  ccc');
  s.write('\x1b[2;1H\x1b[L');
  assert.equal(s.text(), 'aa\n\nbb\nc  ccc', 'insert line pushes the rest down');
  s.write('\x1b[M');
  assert.equal(s.text(), 'aa\nbb\nc  ccc');
  s.write('\x1b[2J');
  assert.equal(s.text(), '');
  s.write('\x1b[3;5Hx\x1b[6n');
  assert.deepEqual([s.y, s.x], [2, 5]);
});

test('colors and styles', () => {
  const s = new Screen(10, 2);
  s.write('\x1b[1;31ma\x1b[38;5;200;48;2;1;2;3mb\x1b[0mc\x1b[7md\x1b[27;94me');
  const st = s.lines[0].slice(0, 5).map(c => c[1]);
  assert.deepEqual(st[0], { bold: true, fg: 1 });
  assert.deepEqual(st[1], { bold: true, fg: 200, bg: '#010203' });
  assert.deepEqual(st[2], {});
  assert.deepEqual(st[3], { inverse: true });
  assert.deepEqual(st[4], { fg: 12 });
});

test('a scroll region, the alternate screen, and answers', () => {
  const answers = [];
  const s = new Screen(10, 4, a => answers.push(a));
  s.write('1\r\n2\r\n3\r\n4');
  s.write('\x1b[?1049h\x1b[2;3r\x1b[3;1Hx\nyy');
  assert.equal(s.text(), '\nx\n yy', 'only lines 2 and 3 scroll; a line feed keeps the column');
  s.write('\x1b[?1049l');
  assert.equal(s.text(), '1\n2\n3\n4', 'leaving the alternate screen shows the shell again');
  s.write('\x1b[6n\x1b[c');
  assert.deepEqual(answers, ['\x1b[4;2R', '\x1b[?1;2c']);
  s.write('\x1b]0;a title\x07ok\x1b(0q\x1b(B');
  assert.match(s.text(), /ok─$/, 'titles are left out, line drawing drawn');
});

test('resizing keeps what is near the cursor', () => {
  const s = new Screen(10, 4);
  s.write('a\r\nb\r\nc\r\nd');
  s.resize(5, 2);
  assert.equal(s.text(), 'c\nd');
  assert.deepEqual([s.y, s.x], [1, 1]);
  s.resize(20, 5);
  assert.equal(s.lines.length, 5);
  assert.equal(s.lines[0].length, 20);
});

test('keys', () => {
  const k = (key, more = {}) => ({ key, shiftKey: false, altKey: false, ctrlKey: false, metaKey: false, ...more });
  assert.equal(key(k('ArrowUp')), '\x1b[A');
  assert.equal(key(k('ArrowUp'), true), '\x1bOA', 'application cursor keys');
  assert.equal(key(k('ArrowLeft', { ctrlKey: true })), '\x1b[1;5D');
  assert.equal(key(k('c', { ctrlKey: true })), '\x03');
  assert.equal(key(k('Enter')), '\r');
  assert.equal(key(k('Backspace')), '\x7f');
  assert.equal(key(k('b', { altKey: true })), '\x1bb');
  assert.equal(key(k('a')), '', 'text comes as input');
  assert.equal(key(k('PageDown')), '\x1b[6~');
});
