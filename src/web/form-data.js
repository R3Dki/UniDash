// form-data.js: what a module's form means (docs/modules.md, Forms), without drawing it: which variant of a choice a
// value is, which fields show, what's missing, and the row it saves. ui-form.js draws it; the tests read it in node.
//
// A field edits holder[slot]: slot is its key in an object, or the index of a list's item; a group or a choice
// without a key edits the object it's in (inline). A choice's variants are told apart by the key each sets, and by
// what its field takes (a text or an object under the same key); a variant without a key is "none of the others".

export const FIELD_TYPES = new Set(['text', 'number', 'bool', 'select', 'days', 'monthDays', 'time', 'date', 'datetime', 'duration',
  'list', 'group', 'choice', 'ref', 'map', 'matchers', 'value', 'place', 'json']);

export const isObj = v => v !== null && typeof v === 'object' && !Array.isArray(v);

// field is f with its ref followed (to the form's defs), keeping the key and label it's used with.
export function field(f, defs) {
  for (let n = 0; f?.type === 'ref' && n < 20; n++) {
    const d = defs?.[f.ref];
    if (!isObj(d)) return { type: 'json', key: f.key, label: f.label };
    f = { ...d, ...'key' in f && { key: f.key }, ...'label' in f && { label: f.label }, ...'show' in f && { show: f.show } };
  }
  return f || {};
}

// keysOf are the keys a field sets in the object it's in: its own, or an inline group's or choice's fields'.
export function keysOf(f, defs) {
  f = field(f, defs);
  if (f.key != null) return [String(f.key)];
  if (f.type === 'group') return (f.fields || []).flatMap(x => keysOf(x, defs));
  if (f.type === 'choice') return (f.variants || []).flatMap(v => [...v.key != null ? [String(v.key)] : [], ...(v.fields || []).flatMap(x => keysOf(x, defs))]);
  return [];
}

// takes says whether a field can show a value, by its kind.
export function takes(f, v, defs) {
  f = field(f, defs);
  switch (f.type) {
    case 'number': return typeof v === 'number';
    case 'bool': return typeof v === 'boolean';
    case 'list': case 'days': case 'monthDays': return Array.isArray(v);
    case 'group': case 'map': case 'matchers': case 'choice': case 'place': return isObj(v);
    case 'select': return f.multi ? Array.isArray(v) : v == null || typeof v !== 'object';
    case 'json': return true;
    default: return typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean'; // texts, times, durations
  }
}

// variantOf is the index of the variant of choice f the object holds: the first whose key is there with a value its
// field takes (a constant variant's key alone), else the one without a key; -1 for none.
export function variantOf(f, obj, defs) {
  const vs = field(f, defs).variants || [];
  const i = vs.findIndex(v => v.key != null && isObj(obj) && Object.hasOwn(obj, v.key) && ('value' in v || !v.field || takes(v.field, obj[v.key], defs)));
  return i >= 0 ? i : vs.findIndex(v => v.key == null);
}

// blank is a new value for a field: its default, or empty of its kind (a choice gets its first variant).
export function blank(f, defs) {
  f = field(f, defs);
  if ('default' in f) return structuredClone(f.default);
  switch (f.type) {
    case 'list': case 'days': case 'monthDays': return [];
    case 'group': case 'map': case 'matchers': case 'place': { const o = {}; if (f.type === 'group') fill(f, o, defs); return o; }
    case 'choice': { const o = {}; if (f.variants?.length) pick(f, o, 0, defs); return o; }
    case 'bool': return false;
    case 'select': return f.multi ? [] : '';
    case 'number': return undefined;
    default: return '';
  }
}

// fill gives a group's fields that have defaults their values, where the object has none.
function fill(f, obj, defs) {
  for (const x of field(f, defs).fields || []) {
    const d = field(x, defs);
    if (d.key != null && !Object.hasOwn(obj, d.key) && 'default' in d) obj[d.key] = structuredClone(d.default);
    else if (d.key == null && d.type === 'group') fill(d, obj, defs);
  }
}

// pick switches the object (a choice's target) to variant i: every variant's keys go, then the new one's key gets
// its value (a constant variant's value, else its field's blank) and its fields their defaults.
export function pick(f, obj, i, defs) {
  f = field(f, defs);
  const vs = f.variants || [], v = vs[i];
  for (const x of vs) for (const k of keysOf({ type: 'choice', variants: [x] }, defs)) delete obj[k];
  if (!v) return obj;
  if (v.key != null) obj[v.key] = 'value' in v ? structuredClone(v.value) : v.field ? blank(v.field, defs) : true;
  if ('default' in v && isObj(v.default)) Object.assign(obj, structuredClone(v.default));
  fill({ type: 'group', fields: v.fields || [] }, obj, defs);
  return obj;
}

// shows says whether a field shows, by its show (as a layout's when) on the object it's in: a key that's there, or
// {key: value} or {key: [values]}, all of them; "!key" is a key that isn't there.
export function shows(f, obj) {
  const s = f?.show;
  if (s == null) return true;
  const there = k => isObj(obj) && obj[k] != null && obj[k] !== '' && !(Array.isArray(obj[k]) && !obj[k].length);
  if (typeof s === 'string') return s.startsWith('!') ? !there(s.slice(1)) : there(s);
  if (!isObj(s)) return true;
  return Object.entries(s).every(([k, want]) => {
    const v = isObj(obj) ? obj[k] : undefined;
    if (want === true) return there(k);
    if (want === false) return !there(k);
    return Array.isArray(want) ? want.some(w => same(w, v ?? '')) : same(want, v ?? '');
  });
}
const same = (a, b) => a === b || String(a) === String(b);

// tidy is a value without what's empty in it: empty texts, lists and objects, and missing numbers (false stays);
// undefined when nothing is left.
export function tidy(v) {
  if (Array.isArray(v)) {
    const l = v.map(tidy).filter(x => x !== undefined);
    return l.length ? l : undefined;
  }
  if (isObj(v)) {
    const o = {};
    for (const [k, x] of Object.entries(v)) {
      const t = tidy(x);
      if (t !== undefined) o[k] = t;
    }
    return Object.keys(o).length ? o : undefined;
  }
  if (v === '' || v == null || typeof v === 'number' && !Number.isFinite(v)) return undefined;
  return v;
}

// missing lists what a form needs before it saves: the labels of required fields left empty, with the labels of
// the groups, lists and variants they're in ("When › Feed").
export function missing(form, row, defs = form.defs) {
  const out = [];
  const empty = v => v == null || v === '' || Array.isArray(v) && !v.length || isObj(v) && !Object.keys(v).length;
  const walk = (fields, obj, at) => {
    for (const raw of fields || []) {
      const f = field(raw, defs);
      if (!shows(f, obj)) continue;
      const target = f.key != null ? obj?.[f.key] : obj;
      if (f.required && f.key != null && empty(target)) { out.push([...at, f.label || f.key].join(' › ')); continue; }
      inner(f, target, f.label ? [...at, f.label] : at);
    }
  };
  const inner = (f, v, at) => {
    if (f.type === 'group') walk(f.fields, v, at);
    else if (f.type === 'choice' && isObj(v)) {
      const i = variantOf(f, v, defs), vr = f.variants?.[i];
      if (!vr) return;
      const name = [...at, vr.label || vr.key || ''].filter(Boolean);
      if (vr.key != null && vr.field && !('value' in vr)) {
        const vf = field(vr.field, defs);
        if (vf.required && empty(v[vr.key])) out.push([...name, vf.label || ''].filter(Boolean).join(' › '));
        else inner(vf, v[vr.key], name);
      }
      walk(vr.fields, v, name);
    } else if (f.type === 'list' && Array.isArray(v)) v.forEach((x, i) => inner(field(f.item || { type: 'text' }, defs), x, [...at, String(i + 1)]));
  };
  walk(form.fields, row, []);
  return out;
}

// prune takes out the values of fields that don't show (a time of day once the unit is minutes), in place: a key
// goes unless a field that shows has it too. A choice's other variants' keys went when it was picked.
export function prune(form, row, defs = form.defs) {
  const walk = (fields, obj) => {
    if (!isObj(obj)) return;
    const shown = new Set(), hidden = new Set();
    for (const raw of fields || []) {
      const f = field(raw, defs), on = shows(f, obj);
      for (const k of keysOf(f, defs)) (on ? shown : hidden).add(k);
      if (on) inner(f, f.key != null ? obj[f.key] : obj);
    }
    for (const k of hidden) if (!shown.has(k)) delete obj[k];
  };
  const inner = (f, v) => {
    if (f.type === 'group') walk(f.fields, v);
    else if (f.type === 'list' && Array.isArray(v)) v.forEach(x => inner(field(f.item || { type: 'text' }, defs), x));
    else if (f.type === 'choice' && isObj(v)) {
      const vr = f.variants?.[variantOf(f, v, defs)];
      if (vr?.key != null && vr.field && !('value' in vr)) inner(field(vr.field, defs), v[vr.key]);
      walk(vr?.fields, v);
    }
  };
  walk(form.fields, row);
  return row;
}

// columns is what saving a row writes: each top-level field's column, tidied, null for one left empty (so it's
// emptied), and nothing for the key column.
export function columns(form, row, key) {
  const out = {};
  for (const k of keysOf({ type: 'group', fields: form.fields || [] }, form.defs)) {
    if (k === key) continue;
    const v = tidy(row?.[k]);
    out[k] = v === undefined ? null : v;
  }
  return out;
}

// newKey is a key for a new row: the prefix and the time in base 36, which sorts after older ones, and two random
// letters, so two made in the same millisecond don't meet.
export const newKey = (prefix = 'r') => prefix + Date.now().toString(36) + Math.random().toString(36).slice(2, 4);

// valid says what's wrong with a value a field's kind checks: a duration (30s, 15m, 2h, 1d, 1w), a time of day, a
// number out of its range, or a place without a latitude and longitude on the earth.
export function valid(f, v) {
  if (f.type === 'place' && isObj(v) && Object.keys(v).length) {
    const on = (x, lim) => typeof x === 'number' && Math.abs(x) <= lim;
    return on(v.lat, 90) && on(v.lon, 180) ? '' : `${f.label || 'Place'}: search for it, or give a latitude from -90 to 90 and a longitude from -180 to 180`;
  }
  if (v == null || v === '') return '';
  if (f.type === 'duration' && !/^\d+(\.\d+)?(ms|s|m|h|d|w)$/.test(String(v).trim())) return `${f.label || 'Duration'}: like 30s, 15m, 2h or 1d`;
  if (f.type === 'time' && !/^([01]?\d|2[0-3]):[0-5]\d$/.test(String(v))) return `${f.label || 'Time'}: like 07:30`;
  if (f.type === 'number' && typeof v === 'number' && (f.min != null && v < f.min || f.max != null && v > f.max)) return `${f.label || 'Number'}: from ${f.min ?? '…'} to ${f.max ?? '…'}`;
  return '';
}

// problems are the values a form's fields check that are wrong, walking it as missing does.
export function problems(form, row, defs = form.defs) {
  const out = [];
  const walk = (fields, obj) => {
    for (const raw of fields || []) {
      const f = field(raw, defs);
      if (!shows(f, obj)) continue;
      check(f, f.key != null ? obj?.[f.key] : obj);
    }
  };
  const check = (f, v) => {
    if (f.type === 'group') return walk(f.fields, v);
    if (f.type === 'list' && Array.isArray(v)) return v.forEach(x => check(field(f.item || { type: 'text' }, defs), x));
    if (f.type === 'choice' && isObj(v)) {
      const vr = f.variants?.[variantOf(f, v, defs)];
      if (vr?.key != null && vr.field && !('value' in vr)) check(field(vr.field, defs), v[vr.key]);
      return walk(vr?.fields, v);
    }
    const p = valid(f, v);
    if (p) out.push(p);
  };
  walk(form.fields, row);
  return out;
}
