// The layout conformance suite for the browser: the cases in testdata/layouts against web/layout-data.js, the same
// cases layout_conformance_test.go runs against reports. Run with `TZ=UTC node --test src/layout_conformance_test.mjs`
// (go test runs it too, as TestLayoutConformanceNode).
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import { modData, resolve, optList, historyKeys, recordTables, expand } from './web/layout-data.js';

process.env.TZ = 'UTC'; // times without a zone, and written times, as a report in UTC writes them

const dir = new URL('./testdata/layouts/', import.meta.url);

// match checks got against want: every key want has (got may have more), arrays item by item, numbers to a billionth.
function match(want, got, at) {
  if (Array.isArray(want)) {
    assert.ok(Array.isArray(got) && got.length === want.length, `${at}: want ${want.length} items, got ${JSON.stringify(got)}`);
    want.forEach((w, i) => match(w, got[i], `${at}[${i}]`));
  } else if (want !== null && typeof want === 'object') {
    assert.ok(got !== null && typeof got === 'object' && !Array.isArray(got), `${at}: want an object, got ${JSON.stringify(got)}`);
    for (const k of Object.keys(want)) match(want[k], got[k], `${at}.${k}`);
  } else if (typeof want === 'number') {
    assert.ok(typeof got === 'number' && Math.abs(got - want) <= 1e-9 * Math.max(1, Math.abs(want)), `${at}: want ${want}, got ${JSON.stringify(got)}`);
  } else {
    assert.equal(got, want, `${at}: want ${JSON.stringify(want)}, got ${JSON.stringify(got)}`);
  }
}

for (const f of readdirSync(dir).filter(f => f.endsWith('.json')).sort()) {
  for (const c of JSON.parse(readFileSync(new URL(f, dir), 'utf8'))) {
    test(`${f}/${c.name}`, () => {
      c.layout = expand(c.layout, c.elements); // the module's custom elements, as Go puts them in when it loads
      const md = modData({ ...c.data, options: c.options || [] }), json = v => JSON.parse(JSON.stringify(v)); // as JSON, like Go's: NaN is null
      match(c.expect, json(resolve(c.layout, md)), 'elements');
      if (c.opts) match(c.opts, json(md.opts), 'opts');
      if (c.lists) match(c.lists, json(Object.fromEntries((c.options || []).map(d => [d.key, optList(d, md)]))), 'lists');
      if (c.keys) match(c.keys, json(historyKeys(c.layout, md)), 'keys');
      if (c.tables) match(c.tables, recordTables(c.layout, md), 'tables');
    });
  }
}

// Custom elements beyond what the cases compare with reports: what a template's params become, a script element's
// params as the browser gets them, and what a wrong use becomes (Go refuses those when the module loads).
test('custom elements: params, script params, wrong uses', () => {
  const defs = {
    'pct-bar': { params: { value: null, warn: 80 }, layout: [{ element: 'bar', value: '{param.value}', warn: '{param.warn}', label: 'warn at {param.warn}' }] },
    'core-grid': { script: true, params: { cores: '{coreUse}', label: 'Cores {opt.host}' } },
    'loop-a': { params: {}, layout: [{ element: 'loop-b' }] },
    'loop-b': { params: {}, layout: [{ element: 'loop-a' }] },
  };
  assert.deepEqual(expand([{ element: 'pct-bar', value: 'cpu' }], defs), [{ element: 'bar', value: 'cpu', warn: 80, label: 'warn at 80' }]);
  const md = modData({ msgs: [{ coreUse: [1, 2] }], options: [{ key: 'host', type: 'text', default: 'desk' }] });
  const [s] = resolve(expand([{ element: 'core-grid' }], defs), md);
  assert.deepEqual(s.params, { cores: [1, 2], label: 'Cores desk' });
  assert.equal(expand([{ element: 'pct-bar' }], defs)[0].element, 'empty'); // value is needed
  assert.equal(expand([{ element: 'pct-bar', value: 'x', nope: 1 }], defs)[0].element, 'empty');
  assert.match(JSON.stringify(expand([{ element: 'loop-a' }], defs)), /nest up to 8 deep/);
});
