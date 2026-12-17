// Tests of web/settings-search.js, what the search bar of a settings page shows. go test runs them with the layout
// conformance suite (TestLayoutConformanceNode), when node is installed.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { fold, find, plan, leaves } from './web/settings-search.js';

// a page like Server settings: sections with a heading, fields, list rows, a hint under a field and a row of buttons
const page = () => ({ kids: [
  { text: 'Backups Copies of the data', kids: [{ text: 'Keep (days)' }, { text: 'Where to' }] },
  { text: 'Users', kids: [
    { kids: [{ text: 'admin Edit Remove' }, { text: 'Zoë Edit Remove' }] },
    { text: 'Session length' }, { text: 'How long a login lasts', pair: true },
    { keep: true },
  ] },
] });
const shown = n => n.kids ? [n.show, ...n.kids.map(shown)] : n.show;

test('an empty query shows everything', () => {
  const p = page();
  plan(p, '');
  assert.deepEqual(shown(p), [true, [true, true, true], [true, [true, true, true], true, true, true]]);
});

test('a matching heading shows the whole section', () => {
  const p = page();
  plan(p, fold('backup'));
  assert.deepEqual(shown(p), [true, [true, true, true], [false, [false, false, false], false, false, false]]);
});

test('a matching field shows only it, its hint and the buttons', () => {
  const p = page();
  plan(p, 'session');
  assert.deepEqual(shown(p), [true, [false, false, false], [true, [false, false, false], true, true, true]]);
});

test('a matching hint brings its field', () => {
  const p = page();
  plan(p, 'lasts');
  assert.deepEqual(shown(p)[2], [true, [false, false, false], true, true, true]);
});

test('list rows match on their own, accents ignored', () => {
  const p = page();
  plan(p, fold('ZOE'));
  assert.deepEqual(shown(p)[2], [true, [true, false, true], false, false, true]);
});

test('nothing matches', () => {
  const p = page();
  assert.equal(plan(p, 'zzz'), false);
  assert.equal(p.kids.some(k => k.show), false);
});

test('find marks the original text, case and accents ignored', () => {
  assert.deepEqual(find('Résumé and RESUME', fold('resume')), [[0, 6], [11, 17]]);
  assert.deepEqual(find('nothing', 'x'), []);
  assert.deepEqual(find('anything', ''), []);
  assert.equal(leaves(page()), 7);
});
