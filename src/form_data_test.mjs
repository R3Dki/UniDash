// Tests of web/form-data.js, what a module's form means (docs/modules.md, Forms). go test runs them with the layout
// conformance suite (TestLayoutConformanceNode), when node is installed.
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { variantOf, pick, blank, shows, tidy, missing, columns, keysOf, field, problems, newKey, prune } from './web/form-data.js';

// a trigger like the scheduler's: once a time (text) or each day of a period (object), a repeat, or data changing
const when = {
  key: 'when', type: 'choice', variants: [
    { key: 'once', label: 'Once', field: { type: 'datetime', required: true, label: 'At' } },
    { key: 'once', label: 'Each day of a period', field: { type: 'group', fields: [{ key: 'from', type: 'date', required: true, label: 'From' }, { key: 'at', type: 'list', item: { type: 'time' }, default: ['08:00'] }] } },
    { key: 'every', label: 'Repeat', field: { type: 'group', fields: [{ key: 'n', type: 'number', default: 1 }, { key: 'unit', type: 'select', options: ['minute', 'day'], default: 'day' }] } },
    { key: 'data', label: 'Data changes', field: { type: 'select', from: 'feeds', label: 'Feed', required: true },
      fields: [{ type: 'choice', variants: [{ label: 'Right away' }, { key: 'for', label: 'A while', field: { type: 'duration' } }, { key: 'for', label: 'Readings', field: { type: 'group', fields: [{ key: 'readings', type: 'number', default: 3 }] } }] }, { key: 'again', type: 'duration', label: 'Again' }] },
  ],
};
const cond = { type: 'choice', variants: [
  { key: 'all', label: 'All of', field: { type: 'list', item: { type: 'ref', ref: 'cond' } } },
  { key: 'not', label: 'Not', field: { type: 'ref', ref: 'cond' } },
  { key: 'value', label: 'A value', field: { type: 'value', required: true, label: 'Value' }, fields: [{ type: 'choice', variants: [{ key: 'above', label: 'is above', field: { type: 'number' } }, { key: 'changed', label: 'changed', value: true }] }] },
] };
const form = { table: 'rules', defs: { cond }, fields: [{ key: 'name', type: 'text', label: 'Name' }, { key: 'enabled', type: 'bool', default: true }, when, { key: 'if', type: 'ref', ref: 'cond' }] };

test('a choice is the variant whose key it has, with a value of that variant’s kind', () => {
  assert.equal(variantOf(when, { once: '2026-12-01T08:00' }), 0);
  assert.equal(variantOf(when, { once: { from: '2026-12-21', at: ['08:00'] } }), 1);
  assert.equal(variantOf(when, { every: { n: 2 } }), 2);
  assert.equal(variantOf(when, { nothing: 1 }), -1);
  const inner = when.variants[3].fields[0];
  assert.equal(variantOf(inner, { data: 'a/b' }), 0, 'none of the keyed ones: the one without a key');
  assert.equal(variantOf(inner, { data: 'a/b', for: '5m' }), 1);
  assert.equal(variantOf(inner, { data: 'a/b', for: { readings: 3 } }), 2);
  assert.equal(variantOf(cond.variants[2].fields[0], { value: 'x y', changed: true }), 1, 'a constant variant by its key alone');
});

test('picking a variant takes away every variant’s keys and gives the new one its blank and defaults', () => {
  const o = { data: 'a/b', for: '5m', again: '1h', name: 'kept' };
  pick(when, o, 2);
  assert.deepEqual(o, { name: 'kept', every: { n: 1, unit: 'day' } });
  pick(when, o, 1);
  assert.deepEqual(o, { name: 'kept', once: { at: ['08:00'] } });
  pick(when, o, 3);
  assert.deepEqual(o.data, '');
  assert.equal('once' in o, false);
  pick(cond.variants[2].fields[0], o, 1);
  assert.equal(o.changed, true);
});

test('a ref is its def, with the key it’s used with; a choice’s blank is its first variant', () => {
  assert.equal(field({ type: 'ref', ref: 'cond', key: 'if' }, form.defs).type, 'choice');
  assert.equal(field({ type: 'ref', ref: 'cond', key: 'if' }, form.defs).key, 'if');
  assert.deepEqual(blank({ type: 'ref', ref: 'cond' }, form.defs), { all: [] });
  assert.equal(field({ type: 'ref', ref: 'nope' }, {}).type, 'json', 'a ref to nothing edits JSON');
});

test('keys: a field’s own, or an inline choice’s variants and their fields', () => {
  assert.deepEqual(keysOf({ type: 'group', fields: form.fields }, form.defs), ['name', 'enabled', 'when', 'if']);
  assert.deepEqual([...new Set(keysOf(when.variants[3].fields[0]))], ['for'], "a variant's field's own keys are inside its value");
});

test('show: a key there or not, a value, one of several', () => {
  assert.equal(shows({ show: 'op' }, { op: '>' }), true);
  assert.equal(shows({ show: 'op' }, { op: '' }), false);
  assert.equal(shows({ show: '!op' }, {}), true);
  assert.equal(shows({ show: { unit: ['day', 'week'] } }, { unit: 'week' }), true);
  assert.equal(shows({ show: { unit: ['day', 'week'] } }, { unit: 'hour' }), false);
  assert.equal(shows({ show: { send: true } }, { send: 'server/x' }), true);
});

test('tidy leaves out empty texts, lists and objects, keeps false and 0', () => {
  assert.deepEqual(tidy({ a: '', b: [], c: {}, d: false, e: 0, f: { g: '' }, h: ['', 'x'], i: NaN }), { d: false, e: 0, h: ['x'] });
});

test('missing names what a required field needs, with where it is', () => {
  assert.deepEqual(missing(form, { when: { once: '' }, if: { all: [{ value: '' }] } }), ['Once › At', 'All of › 1 › A value › Value']);
  assert.deepEqual(missing(form, { when: { data: 'a/b' }, if: {} }), []);
});

test('columns: each top field, tidied, and null for an empty one so it’s emptied; problems of durations and times', () => {
  assert.deepEqual(columns(form, { id: 'r1', name: 'Lights', enabled: false, when: { every: { n: 1, unit: '' } }, if: { all: [] } }, 'id'),
    { name: 'Lights', enabled: false, when: { every: { n: 1 } }, if: null });
  assert.deepEqual(problems(form, { when: { data: 'a/b', again: 'soon' } }), ['Again: like 30s, 15m, 2h or 1d']);
  assert.match(newKey('s'), /^s[0-9a-z]{9,12}$/);
});

test('prune takes out what hidden fields hold, unless a field that shows has the same key', () => {
  const every = { type: 'group', fields: [
    { key: 'unit', type: 'select' },
    { key: 'at', type: 'list', show: { unit: ['day', 'week'] } },
    { key: 'at', type: 'list', show: { unit: 'hour' } },
    { key: 'days', type: 'days', show: { unit: ['day'] } },
  ] };
  const f = { fields: [{ key: 'when', type: 'choice', variants: [{ key: 'every', field: every }] }] };
  assert.deepEqual(prune(f, { when: { every: { unit: 'minute', at: ['08:00'], days: ['mon'] } } }), { when: { every: { unit: 'minute' } } });
  assert.deepEqual(prune(f, { when: { every: { unit: 'hour', at: [':15'], days: ['mon'] } } }), { when: { every: { unit: 'hour', at: [':15'] } } });
});

test('a place is an object, empty when new, and needs a latitude and longitude on the earth', () => {
  const f = { fields: [{ key: 'place', type: 'place', label: 'Where', required: true, search: 'geocode' }] };
  assert.deepEqual(blank(f.fields[0]), {});
  assert.deepEqual(missing(f, { place: {} }), ['Where']);
  assert.deepEqual(problems(f, { place: { name: 'Berlin, Germany', lat: 52.52, lon: 13.41, tz: 'Europe/Berlin' } }), []);
  assert.deepEqual(problems(f, { place: { lat: -90, lon: 180 } }), []);
  for (const bad of [{ name: 'Berlin' }, { lat: 91, lon: 0 }, { lat: 0, lon: '13' }, { lat: NaN, lon: 0 }])
    assert.deepEqual(problems(f, { place: bad }), ['Where: search for it, or give a latitude from -90 to 90 and a longitude from -180 to 180'], JSON.stringify(bad));
  assert.deepEqual(columns(f, { place: { name: '', lat: 0, lon: 0 } }, 'id'), { place: { lat: 0, lon: 0 } });
});
