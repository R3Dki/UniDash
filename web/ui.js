// UniDash's standard UI elements. Widgets build their inputs and outputs from these, so every widget looks
// and behaves the same and follows the dashboard's style (colors, corners, font) by itself.
//
//   import * as ui from '/static/ui.js';
//   const cpu = ui.bar(0, { label: 'CPU', warn: 70, bad: 90 });
//   cpu.set(42);                       // outputs update in place as data arrives
//   ui.toggle('Lights', true, on => this.act(on ? 'on' : 'off'));   // inputs call back with the new value
//
// Every element is a plain DOM element. Inputs have set(v) and a value property; set() doesn't call back.
// Colors come in tones: accent, good, warn, bad, neutral and off. /static/ui.html shows them all.

// h('a', {href, onclick}, 'text', child, [more]) builds an element.
export function h(tag, attrs = {}, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false && k !== 'spellcheck') continue; // spellcheck: false turns it off
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'class') el.className = v;
    else if (k in el && k !== 'list') el[k] = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  el.append(...kids.flat(Infinity).filter(k => k != null && k !== false));
  return el;
}

export function addStyle(css) {
  document.head.append(h('style', {}, css));
}

const svg = (tag, attrs = {}) => {
  const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [k, v] of Object.entries(attrs)) if (v != null) el.setAttribute(k, v);
  return el;
};

export const ICONS = {
  menu: '<path d="M4 6h16M4 12h16M4 18h16"/>',
  x: '<path d="M18 6 6 18M6 6l12 12"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  minus: '<path d="M5 12h14"/>',
  check: '<path d="M20 6 9 17l-5-5"/>',
  'chevron-down': '<path d="m6 9 6 6 6-6"/>',
  'chevron-up': '<path d="m18 15-6-6-6 6"/>',
  'chevron-right': '<path d="m9 18 6-6-6-6"/>',
  'arrow-up': '<path d="M12 19V5M5 12l7-7 7 7"/>',
  'arrow-down': '<path d="M12 5v14M19 12l-7 7-7-7"/>',
  pencil: '<path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/>',
  trash: '<path d="M3 6h18M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/>',
  grid: '<rect x="3" y="3" width="7" height="7" rx="1"/><rect x="14" y="3" width="7" height="7" rx="1"/><rect x="3" y="14" width="7" height="7" rx="1"/><rect x="14" y="14" width="7" height="7" rx="1"/>',
  grip: '<circle cx="9" cy="6" r="1"/><circle cx="15" cy="6" r="1"/><circle cx="9" cy="12" r="1"/><circle cx="15" cy="12" r="1"/><circle cx="9" cy="18" r="1"/><circle cx="15" cy="18" r="1"/>',
  refresh: '<path d="M21 12a9 9 0 1 1-3-6.7L21 8"/><path d="M21 3v5h-5"/>',
  resize: '<path d="M21 11v10H11"/>',
  maximize: '<path d="M15 3h6v6M9 21H3v-6M21 3l-7 7M3 21l7-7"/>',
  search: '<circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/>',
  sliders: '<path d="M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6"/>',
  server: '<rect x="3" y="3" width="18" height="8" rx="2"/><rect x="3" y="13" width="18" height="8" rx="2"/><path d="M7 7h.01M7 17h.01"/>',
  cpu: '<rect x="5" y="5" width="14" height="14" rx="2"/><path d="M9 9h6v6H9zM9 2v3M15 2v3M9 19v3M15 19v3M2 9h3M2 15h3M19 9h3M19 15h3"/>',
  disk: '<path d="M22 12H2M5.5 5.1 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.5-6.9A2 2 0 0 0 16.8 4H7.2a2 2 0 0 0-1.7 1.1ZM6 16h.01M10 16h.01"/>',
  wifi: '<path d="M5 12.6a10 10 0 0 1 14 0M8.5 16.1a5 5 0 0 1 7 0M2 8.8a15 15 0 0 1 20 0M12 20h.01"/>',
  activity: '<path d="M22 12h-4l-3 9L9 3l-3 9H2"/>',
  power: '<path d="M12 2v10"/><path d="M18.4 6.6a9 9 0 1 1-12.8 0"/>',
  bolt: '<path d="M13 2 3 14h9l-1 8 10-12h-9l1-8Z"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/>',
  cloud: '<path d="M17.5 19H9a7 7 0 1 1 6.7-9h1.8a4.5 4.5 0 1 1 0 9Z"/>',
  thermometer: '<path d="M14 4v10.5a4 4 0 1 1-4 0V4a2 2 0 0 1 4 0Z"/>',
  clock: '<circle cx="12" cy="12" r="10"/><path d="M12 6v6l4 2"/>',
  bell: '<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.9 1.9 0 0 0 3.4 0"/>',
  lock: '<rect x="4" y="11" width="16" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/>',
  home: '<path d="m3 10 9-7 9 7v10a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1Z"/>',
  play: '<path d="M7 4v16l13-8Z"/>',
  pause: '<rect x="6" y="4" width="4" height="16" rx="1"/><rect x="14" y="4" width="4" height="16" rx="1"/>',
  stop: '<rect x="5" y="5" width="14" height="14" rx="2"/>',
  info: '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>',
  alert: '<path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z"/><path d="M12 9v4M12 17h.01"/>',
  'check-circle': '<circle cx="12" cy="12" r="10"/><path d="m9 12 2 2 4-4"/>',
  'x-circle': '<circle cx="12" cy="12" r="10"/><path d="m15 9-6 6M9 9l6 6"/>',
  logout: '<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9"/>',
  login: '<path d="M15 3h4a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2h-4M10 17l5-5-5-5M15 12H3"/>',
  'chevron-left': '<path d="m15 18-6-6 6-6"/>',
  more: '<circle cx="5" cy="12" r="1"/><circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/>',
  help: '<circle cx="12" cy="12" r="10"/><path d="M9.1 9a3 3 0 0 1 5.8 1c0 2-3 3-3 3M12 17h.01"/>',
  calendar: '<rect x="3" y="4" width="18" height="18" rx="2"/><path d="M16 2v4M8 2v4M3 10h18"/>',
  upload: '<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4M17 8l-5-5-5 5M12 3v12"/>',
  download: '<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4M7 10l5 5 5-5M12 15V3"/>',
  file: '<path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8Z"/><path d="M14 2v6h6"/>',
  copy: '<rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/>',
  external: '<path d="M15 3h6v6M10 14 21 3M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>',
  image: '<rect x="3" y="3" width="18" height="18" rx="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-5-5L5 21"/>',
  mic: '<rect x="9" y="2" width="6" height="12" rx="3"/><path d="M19 10v1a7 7 0 0 1-14 0v-1M12 18v4"/>',
  'mic-off': '<path d="m2 2 20 20M15 9.3V5a3 3 0 0 0-5.7-1.3M9 9v2a3 3 0 0 0 5.1 2.1M19 10v1a7 7 0 0 1-1.1 3.8M5 10v1a7 7 0 0 0 11.6 5.3M12 18v4"/>',
};

// icon('pencil', 14) is one of the line icons in ICONS, drawn in the current text color.
export function icon(name, size = 16) {
  const s = svg('svg', { viewBox: '0 0 24 24', width: size, height: size, class: 'ic', 'aria-hidden': 'true' });
  s.innerHTML = ICONS[name] || '';
  return s;
}

// fill colors a range input's track up to its value (style.css reads --p). Inputs get it as they move.
export function fill(r) {
  const min = +r.min || 0, max = r.max === '' ? 100 : +r.max;
  r.style.setProperty('--p', ((r.value - min) / (max - min || 1)) * 100 + '%');
}
addEventListener('input', e => e.target.type === 'range' && fill(e.target), true);

// Style presets: every color of the theme at once. glow and base are the background's two colors.
export const PRESETS = {
  Midnight: { base: '#0a0d14', glow: '#1f2b47', cardColor: '#121826', text: '#e9edf5', accent: '#7c9cff', good: '#4ade80', warn: '#fbbf24', bad: '#f87171' },
  Daylight: { base: '#eef1f7', glow: '#ffffff', cardColor: '#ffffff', text: '#1a2130', accent: '#3b6cf6', good: '#16a34a', warn: '#d97706', bad: '#dc2626' },
  Ember: { base: '#140d0a', glow: '#43210f', cardColor: '#1e1512', text: '#f5ebe6', accent: '#ff8a4c', good: '#86efac', warn: '#fbbf24', bad: '#fb7185' },
  Forest: { base: '#0b120f', glow: '#1d3a2c', cardColor: '#121c17', text: '#e6f0ea', accent: '#5eead4', good: '#86efac', warn: '#fbbf24', bad: '#fca5a5' },
  Mono: { base: '#0c0c0c', glow: '#2a2a2a', cardColor: '#171717', text: '#f2f2f2', accent: '#f2f2f2', good: '#d4d4d4', warn: '#e5e5e5', bad: '#a3a3a3' },
};

// ---- helpers

// format shows a number with a unit: format(11.24, { unit: 'GB' }) is "11.2 GB", format(23, { unit: '%' }) is "23%".
// digits defaults to none for whole numbers and 100 or more, one decimal otherwise. Missing values are "—".
export function format(v, { digits, unit = '' } = {}) {
  if (v == null || v === '' || typeof v === 'number' && !Number.isFinite(v)) return '—';
  if (typeof v === 'number') {
    const d = digits ?? (Number.isInteger(v) || Math.abs(v) >= 100 ? 0 : 1);
    v = v.toLocaleString(undefined, { minimumFractionDigits: d, maximumFractionDigits: d });
  }
  return unit ? v + (/^[%°]/.test(unit) ? '' : ' ') + unit : String(v);
}

// level is the tone a value has passed: 'bad' past bad, 'warn' past warn, else undefined. Higher is worse,
// unless bad is set below warn, like a battery: level(12, { warn: 30, bad: 15 }) is 'bad'.
export function level(v, { warn, bad } = {}) {
  if (v == null || !Number.isFinite(+v)) return undefined;
  const up = !(warn != null && bad != null && bad < warn);
  const past = t => t != null && (up ? v >= t : v <= t);
  return past(bad) ? 'bad' : past(warn) ? 'warn' : undefined;
}

const setTone = (el, t) => t ? (el.dataset.tone = t) : delete el.dataset.tone;
const isOpts = x => x && typeof x === 'object' && !(x instanceof Node) && !Array.isArray(x);
// choices turns ['a', 'b'], [['a', 'A'], ['b', 'B']] or [{ value, label, icon }] into [value, text, icon].
const choices = list => (list || []).map(o => Array.isArray(o) ? o : isOpts(o) ? [o.value, o.label ?? o.value, o.icon] : [o, o]);
const same = (a, b) => String(a) === String(b);
let uid = 0;

// wire gives an element a value property and set(v), which returns the element.
function wire(el, get, set) {
  Object.defineProperty(el, 'value', { get, set, configurable: true });
  el.set = v => {
    set(v);
    return el;
  };
  return el;
}

// ---- layout and text

// col(...kids) stacks them, row(...kids) puts them side by side (wrapping), spread(...kids) pushes them to
// both ends, like a name and its value. Pass { gap: 4 } first to change the spacing in pixels.
const layout = cls => (...kids) => {
  const o = isOpts(kids[0]) ? kids.shift() : {};
  return h('div', { class: cls, style: o.gap != null ? `gap: ${o.gap}px` : null }, kids);
};
export const col = layout('ui-col');
export const row = layout('ui-row');
export const spread = layout('ui-spread');
// grid(3, ...kids) lays them out in 3 equal columns.
export const grid = (n, ...kids) => h('div', { class: 'ui-grid', style: `--n: ${n}` }, kids);
export const divider = () => h('hr', { class: 'ui-divider' });

// label is a small uppercase caption, like a widget's title.
export const label = (text, ic) => h('span', { class: 'ui-label' }, ic && icon(ic, 12), text);

// text is a line of text: size sm, md, lg or xl; tone colors it; muted dims it; mono uses the monospace font.
export function text(content, { size, tone, muted, mono, weight } = {}) {
  const el = h('span', { class: ['ui-text', muted && 'muted', mono && 'mono'].filter(Boolean).join(' '), 'data-size': size, style: weight ? `font-weight: ${weight}` : null });
  setTone(el, tone);
  el.set = (v, t) => {
    el.replaceChildren(v ?? '');
    if (t !== undefined) setTone(el, t);
    return el;
  };
  return el.set(content);
}

// field puts a label above a control, with an optional hint below.
export const field = (label, control, hint) => h('label', { class: 'ui-field' }, h('span', {}, label), control, hint && h('small', {}, hint));

// ---- inputs

// button runs onclick. kind is primary, danger, ghost or soft; without text it's an icon button (give it a
// title). When onclick returns a promise, the button shows it's busy until it settles. confirm asks first.
export function button(text, onclick, { kind, icon: ic, title, small, disabled, confirm: ask } = {}) {
  const b = h('button', {
    type: 'button', class: [kind, small && 'small', !text && 'icon'].filter(Boolean).join(' ') || null,
    title, 'aria-label': text ? null : title, disabled,
  }, ic && icon(ic, small ? 14 : 16), text || null);
  b.addEventListener('click', async e => {
    if (!onclick || b.classList.contains('busy') || ask && !confirm(ask)) return;
    const r = onclick(e);
    if (typeof r?.then !== 'function') return;
    const spin = spinner();
    b.classList.add('busy');
    b.disabled = true;
    b.prepend(spin);
    try {
      await r;
    } catch {
      // the caller shows its own errors
    } finally {
      spin.remove();
      b.classList.remove('busy');
      b.disabled = !!disabled;
    }
  });
  return b;
}

// actions is a row of buttons for a widget's module actions, or nothing when the viewer may not use them.
// Actions that ask for confirmation are shown as dangerous.
export function actions(widget, { small } = {}) {
  const list = (widget.canControl && widget.manifest?.actions) || [];
  return list.length ? row(...list.map(a => button(a.label || a.name, () => widget.act(a.name), { small, kind: a.confirm ? 'danger' : undefined }))) : null;
}

const check = cls => (text, checked, onchange, { disabled } = {}) => {
  const input = h('input', { type: 'checkbox', class: cls, checked: !!checked, disabled, onchange: () => onchange?.(input.checked) });
  return wire(h('label', { class: 'check' }, input, text), () => input.checked, v => (input.checked = !!v));
};
// checkbox and toggle (a switch) call onchange with true or false.
export const checkbox = check(null);
export const toggle = check('switch');

// radios lets one of the options be picked; options are values, [value, text] pairs or { value, label, icon }.
// inline: false stacks them. segmented is the same as one bar of buttons.
export function radios(options, value, onchange, { label, inline = true, kind, round } = {}) {
  const name = 'ui' + ++uid, seg = kind === 'segmented', btn = seg || kind === 'buttons', inputs = [];
  const el = h('div', { class: seg ? 'seg' : btn ? 'ui-choice' + (round ? ' round' : '') : 'ui-radios' + (inline ? ' inline' : ''), role: 'radiogroup', 'aria-label': label },
    choices(options).map(([v, t, ic]) => {
      const i = h('input', { type: 'radio', name, value: v, checked: same(v, value), onchange: () => onchange?.(v) });
      inputs.push([i, v]);
      return h('label', { class: btn ? null : 'check' }, i,
        !btn ? t : round ? [h('span', { class: 'face' }, ic && icon(ic, 22)), h('small', {}, t)] : h('span', {}, ic && icon(ic, 16), t));
    }));
  return wire(el, () => inputs.find(([i]) => i.checked)?.[1], v => inputs.forEach(([i, x]) => (i.checked = same(x, v))));
}
export const segmented = (options, value, onchange, o = {}) => radios(options, value, onchange, { ...o, kind: 'segmented' });
// choice is the same as separate buttons, only one of them pressed, each with an icon ({ value, label, icon }).
// round: true makes them big round buttons with the label below, like a phone's call controls.
export const choice = (options, value, onchange, o = {}) => radios(options, value, onchange, { ...o, kind: 'buttons' });

// select is a drop-down list (combobox). onchange gets the option's value as given.
export function select(options, value, onchange, { label, placeholder, disabled } = {}) {
  const list = choices(options);
  const el = h('select', { 'aria-label': label, disabled },
    placeholder != null && h('option', { value: '', disabled: true, selected: value == null || value === '' }, placeholder),
    list.map(([v, t]) => h('option', { value: v, selected: same(v, value) }, t)));
  const pick = () => list.find(([v]) => same(v, el.options[el.selectedIndex]?.value))?.[0]; // not el.value: wire replaces it
  el.addEventListener('change', () => onchange?.(pick()));
  return wire(el, pick, v => { el.selectedIndex = list.findIndex(([x]) => same(x, v)) + (placeholder != null ? 1 : 0); });
}

// input is a text box: type text, number, password, search, email, time or date. A number box calls back
// with a number (null when empty) and can show a unit. suggestions offers values to pick while typing.
// It calls back when the value is committed (Enter or leaving it), or as you type with live: true.
export function input(value, onchange, { type = 'text', label, placeholder, unit, min, max, step, suggestions, live } = {}) {
  const id = suggestions?.length ? 'ui' + ++uid : null;
  const box = h('input', { type, value: value ?? '', placeholder, min, max, step, 'aria-label': label, list: id });
  const read = () => type === 'number' ? (box.value === '' ? null : +box.value) : box.value;
  box.addEventListener(live ? 'input' : 'change', () => onchange?.(read()));
  const el = h('span', { class: 'ui-input' }, box, unit && h('span', { class: 'unit' }, unit),
    id && h('datalist', { id }, suggestions.map(s => h('option', { value: s }))));
  el.input = box;
  return wire(el, read, v => (box.value = v ?? ''));
}

// slider picks a number between min and max and shows it with its unit.
export function slider(value, onchange, { min = 0, max = 100, step = 1, unit = '', digits, label, live = true } = {}) {
  const r = h('input', { type: 'range', min, max, step, value: value ?? min, 'aria-label': label });
  const out = h('output');
  const show = () => {
    out.textContent = format(+r.value, { unit, digits });
    fill(r);
  };
  r.addEventListener('input', () => {
    show();
    if (live) onchange?.(+r.value);
  });
  if (!live) r.addEventListener('change', () => onchange?.(+r.value));
  show();
  return wire(h('div', { class: 'ui-slider' }, r, out), () => +r.value, v => {
    r.value = v;
    show();
  });
}

// stepper is a number with − and + buttons, like a thermostat's set point.
export function stepper(value, onchange, { min = -Infinity, max = Infinity, step = 1, unit = '', digits, label } = {}) {
  let v = +value || 0;
  const out = h('output', { 'aria-live': 'polite' });
  const go = d => {
    v = Math.min(max, Math.max(min, +(v + d * step).toFixed(6)));
    show();
    onchange?.(v);
  };
  const less = button('', () => go(-1), { icon: 'minus', title: 'Less' }), more = button('', () => go(1), { icon: 'plus', title: 'More' });
  const show = () => {
    out.textContent = format(v, { unit, digits });
    less.disabled = v - step < min;
    more.disabled = v + step > max;
  };
  show();
  return wire(h('div', { class: 'ui-stepper', role: 'group', 'aria-label': label }, less, out, more), () => v, x => {
    v = +x || 0;
    show();
  });
}

// ---- outputs

const toneOf = s => s === true ? 'good' : s === false || s == null ? 'off' : s;

// indicator is a status light in the state's tone, with an optional label. state is a tone, or true (good),
// false or null (off). shape is dot, square, ring, led, bar or icon (with icon: 'power'); pulse animates it.
// set(state, label) changes it.
export function indicator(state, { shape = 'dot', icon: ic, label, size, pulse } = {}) {
  const words = h('span', { class: 'label' });
  const el = h('span', { class: 'ui-ind' + (pulse ? ' pulse' : ''), 'data-shape': shape, style: size ? `--size: ${size}px` : null },
    shape === 'icon' ? icon(ic || 'info', size || 16) : h('i', { class: 'mark' }));
  el.set = (s, l) => {
    el.dataset.tone = toneOf(s);
    if (l !== undefined) words.replaceChildren(l ?? '');
    if (words.childNodes.length && !words.isConnected) el.append(words);
    words.childNodes.length ? el.removeAttribute('aria-label') : el.setAttribute('aria-label', el.dataset.tone);
    return el;
  };
  return el.set(state, label);
}

// badge is a small pill of text in a tone (with a dot), or with an icon instead of the dot.
export function badge(text, tone, { icon: ic } = {}) {
  const words = h('span', {});
  const el = h('span', { class: 'badge' + (ic ? ' has-icon' : '') }, ic && icon(ic, 12), words);
  el.set = (t, tn) => {
    words.textContent = t ?? '';
    if (tn !== undefined) setTone(el, tn);
    return el;
  };
  return el.set(text, tone);
}

// bar is a progress bar between min and max with a label and the value (or detail) beside it. It turns warn
// or bad past those levels; detail: false hides the value. A value of null shows it busy, moving.
// set(value, detail) updates it.
export function bar(value, { min = 0, max = 100, label, detail, unit = '%', digits, tone, warn, bad, thin } = {}) {
  const fillEl = h('i'), info = h('span', { class: 'v' });
  const track = h('div', { class: 'meter' + (thin ? ' thin' : ''), role: 'progressbar', 'aria-valuemin': min, 'aria-valuemax': max, 'aria-label': label }, fillEl);
  const el = h('div', { class: 'ui-bar' }, (label != null || detail != null && detail !== false) && h('div', { class: 'ui-spread' }, h('span', {}, label), info), track);
  el.set = (v, d = detail) => {
    const busy = v == null || !Number.isFinite(+v);
    track.classList.toggle('busy', busy);
    fillEl.style.width = busy ? '' : Math.min(100, Math.max(0, (v - min) / (max - min) * 100)) + '%';
    busy ? track.removeAttribute('aria-valuenow') : track.setAttribute('aria-valuenow', v);
    setTone(el, busy ? tone : level(v, { warn, bad }) || tone);
    info.textContent = d === false ? '' : d != null ? d : busy ? '' : format(+v, { unit, digits });
    return el;
  };
  return el.set(value);
}

const SERIES = ['accent', 'good', 'warn', 'bad', 'neutral'];

// stackedBar shows parts of a whole side by side in one bar, like disk space by kind, with a legend.
// parts are { label, value, tone }; max defaults to their sum. set(parts) updates it.
export function stackedBar(parts, { max, unit = '', digits, legend = true } = {}) {
  const track = h('div', { class: 'meter ui-stack' }), keys = h('div', { class: 'ui-legend' });
  const el = h('div', { class: 'ui-bar' }, track, legend && keys);
  el.set = list => {
    list ||= [];
    const total = max ?? (list.reduce((s, p) => s + (+p.value || 0), 0) || 1);
    const tone = (p, i) => p.tone || SERIES[i % SERIES.length];
    track.replaceChildren(...list.map((p, i) => h('i', { 'data-tone': tone(p, i), style: `width: ${Math.max(0, (+p.value || 0) / total * 100)}%`, title: `${p.label}: ${format(p.value, { unit, digits })}` })));
    keys.replaceChildren(...list.map((p, i) => h('span', { 'data-tone': tone(p, i) }, h('i'), p.label, h('b', {}, format(p.value, { unit, digits })))));
    return el;
  };
  return el.set(parts);
}

// gauge is a round dial from min to max with the value in the middle. set(value) updates it.
export function gauge(value, { min = 0, max = 100, label, unit = '%', digits, tone, warn, bad, size = 120 } = {}) {
  const d = 'M 21.7 78.3 A 40 40 0 1 1 78.3 78.3'; // 270°, open at the bottom
  const val = svg('path', { d, pathLength: 100, class: 'val' }), dial = svg('svg', { viewBox: '0 0 100 100', class: 'ui-arc', 'aria-hidden': 'true' });
  dial.append(svg('path', { d, pathLength: 100, class: 'track' }), val);
  const num = h('b');
  const el = h('div', { class: 'ui-gauge', role: 'meter', 'aria-label': label, 'aria-valuemin': min, 'aria-valuemax': max, style: `--size: ${size}px` },
    dial, h('div', { class: 'in' }, num, label != null && h('small', {}, label)));
  el.set = v => {
    const p = Number.isFinite(+v) && v != null ? Math.min(100, Math.max(0, (v - min) / (max - min) * 100)) : 0;
    val.style.strokeDasharray = `${p} 100`;
    val.style.opacity = p > 0 ? 1 : 0;
    el.setAttribute('aria-valuenow', v ?? '');
    setTone(el, level(v, { warn, bad }) || tone);
    num.textContent = format(v == null ? v : +v, { unit, digits: digits ?? (max - min >= 10 ? 0 : undefined) }); // whole numbers read best on a dial
    return el;
  };
  return el.set(value);
}

// sparkline is a small line chart of recent values. set(values) replaces them; push(v) adds one, keeping the
// last keep values. min and max default to the values' own range.
export function sparkline(values, { min, max, tone, area = true, height = 40, keep = 60 } = {}) {
  const line = svg('path', { class: 'line' }), under = svg('path', { class: 'area' });
  const chart = svg('svg', { viewBox: `0 0 100 ${height}`, preserveAspectRatio: 'none', height, 'aria-hidden': 'true' });
  chart.append(under, line);
  const el = h('div', { class: 'ui-sparkline' }, chart);
  setTone(el, tone);
  let data = [];
  const draw = () => {
    const n = data.length;
    if (n < 2) return [line, under].forEach(p => p.setAttribute('d', ''));
    const lo = min ?? Math.min(...data), span = (max ?? Math.max(...data)) - lo || 1;
    const pts = data.map((v, i) => `${(i / (n - 1) * 100).toFixed(2)} ${(height - 2 - (v - lo) / span * (height - 4)).toFixed(2)}`);
    line.setAttribute('d', 'M' + pts.join(' L'));
    under.setAttribute('d', area ? `M0 ${height} L${pts.join(' L')} L100 ${height} Z` : '');
  };
  el.set = list => {
    data = (list || []).map(Number).filter(Number.isFinite).slice(-keep);
    draw();
    return el;
  };
  el.push = v => el.set([...data, v]);
  return el.set(values);
}

// columns is a small bar chart, one column per value, optionally labelled below. Columns past warn or bad
// take those tones. set(values) updates it.
export function columns(values, { max, labels, tone, warn, bad, height = 64, unit = '', digits } = {}) {
  const el = h('div', { class: 'ui-columns' + (labels ? ' labeled' : ''), style: `height: ${height}px` });
  el.set = list => {
    list ||= [];
    const hi = max ?? (Math.max(0, ...list) || 1);
    el.replaceChildren(...list.map((v, i) => h('span', { style: `--p: ${Math.min(1, Math.max(0, v / hi))}`, title: (labels?.[i] != null ? labels[i] + ': ' : '') + format(v, { unit, digits }) },
      h('i', { 'data-tone': level(v, { warn, bad }) || tone }), labels && h('small', {}, labels[i]))));
    return el;
  };
  return el.set(values);
}

// ---- charts

const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const num = v => v == null || v === '' ? NaN : +v;
const textW = s => String(s).length * 6.4 + 2; // about how wide 11px text is
const STATUS_INK = 'light-dark(#fff, #0b0b0b)';
const TONES = { accent: 'var(--accent)', good: 'var(--good)', warn: 'var(--warn)', bad: 'var(--bad)', neutral: 'var(--muted)', off: 'color-mix(in srgb, var(--text) 25%, transparent)' };

// paint is [color, text color on it] for series i of n: its tone, the accent when it's alone, else one of the eight
// chart colors (--s1…--s8 in style.css, in an order checked for color blindness). They're never reused.
function paint(tone, i, n) {
  if (tone) return [TONES[tone] || tone, tone === 'accent' ? 'var(--on-accent)' : /^(good|warn|bad)$/.test(tone) ? STATUS_INK : 'var(--base)'];
  if (n === 1) return ['var(--accent)', 'var(--on-accent)'];
  return i < 8 ? [`var(--s${i + 1})`, i === 3 ? 'light-dark(#0b0b0b, #fff)' : '#fff'] : ['var(--muted)', 'var(--base)'];
}

// ticks picks round values (steps of 1, 2, 2.5 or 5 × 10ⁿ) from lo to hi in about n steps. The ends are rounded
// outwards, unless fixLo or fixHi keeps them where they are.
function ticks(lo, hi, n, fixLo, fixHi) {
  const raw = (hi - lo) / Math.max(1, n), p = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].map(m => m * p).find(s => s >= raw * 0.999);
  const a = fixLo ? Math.ceil(lo / step - 1e-9) : Math.floor(lo / step + 1e-9);
  const b = fixHi ? Math.floor(hi / step + 1e-9) : Math.ceil(hi / step - 1e-9);
  const out = [];
  for (let k = a; k <= b && out.length < 60; k++) out.push(+(k * step).toPrecision(12));
  return { out, step, lo: fixLo ? lo : a * step, hi: fixHi ? hi : b * step };
}
const compact = new Intl.NumberFormat(undefined, { notation: 'compact', maximumFractionDigits: 1 });
const tickText = (v, step, unit) => format(Math.abs(v) >= 1e4 ? compact.format(v) : v,
  { unit, digits: Math.min(4, (String(+step.toPrecision(6)).split('.')[1] || '').length) });

// curvePath is an SVG path through points: straight, smooth (never overshooting) or in steps. join 'L' continues a
// path; back says the points run right to left, for the lower edge of a band.
function curvePath(p, curve, join = 'M', back = false) {
  const xy = q => `${q[0].toFixed(1)} ${q[1].toFixed(1)}`;
  if (curve === 'step') return join + p.map((q, i) => !i ? xy(q) : back ? `V${q[1].toFixed(1)}H${q[0].toFixed(1)}` : `H${q[0].toFixed(1)}V${q[1].toFixed(1)}`).join('');
  if (curve !== 'smooth' || p.length < 3) return join + p.map(xy).join('L');
  const n = p.length, d = [], m = [];
  for (let i = 0; i < n - 1; i++) d[i] = (p[i + 1][1] - p[i][1]) / (p[i + 1][0] - p[i][0] || 1);
  for (let i = 0; i < n; i++) m[i] = !i ? d[0] : i === n - 1 ? d[n - 2] : d[i - 1] * d[i] <= 0 ? 0 : 2 / (1 / d[i - 1] + 1 / d[i]);
  let s = join + xy(p[0]);
  for (let i = 0; i < n - 1; i++) {
    const k = (p[i + 1][0] - p[i][0]) / 3;
    s += `C${xy([p[i][0] + k, p[i][1] + m[i] * k])} ${xy([p[i + 1][0] - k, p[i + 1][1] - m[i + 1] * k])} ${xy(p[i + 1])}`;
  }
  return s;
}

// segments splits points into runs without gaps (missing values), pairing each with the same point of b.
function segments(a, b = a) {
  const out = [];
  let run = null;
  a.forEach((p, i) => {
    if (!Number.isFinite(p[1]) || !Number.isFinite(b[i][1])) return void (run = null);
    if (!run) out.push(run = []);
    run.push([p, b[i]]);
  });
  return out;
}

// barPath is a bar from base y0 to the value's end y1, rounded at that end only; hbarPath is the same sideways.
function barPath(x, y0, y1, w, r) {
  const s = y1 < y0 ? 1 : -1;
  r = Math.min(r, w / 2, Math.abs(y0 - y1));
  return `M${x} ${y0}V${y1 + s * r}Q${x} ${y1} ${x + r} ${y1}H${x + w - r}Q${x + w} ${y1} ${x + w} ${y1 + s * r}V${y0}Z`;
}
function hbarPath(x0, x1, y, h, r) {
  const s = x1 > x0 ? -1 : 1;
  r = Math.min(r, h / 2, Math.abs(x1 - x0));
  return `M${x0} ${y}H${x1 + s * r}Q${x1} ${y} ${x1} ${y + r}V${y + h - r}Q${x1} ${y + h} ${x1 + s * r} ${y + h}H${x0}Z`;
}

// arc is a pie slice from angle a0 to a1, or a ring's when r (the hole) is set.
function arc(cx, cy, R, r, a0, a1) {
  a1 = Math.min(a1, a0 + 2 * Math.PI - 1e-4); // a whole circle isn't one arc
  const p = (rad, a) => `${(cx + rad * Math.cos(a)).toFixed(1)} ${(cy + rad * Math.sin(a)).toFixed(1)}`, big = a1 - a0 > Math.PI ? 1 : 0;
  return `M${p(R, a0)}A${R} ${R} 0 ${big} 1 ${p(R, a1)}` + (r ? `L${p(r, a1)}A${r} ${r} 0 ${big} 0 ${p(r, a0)}Z` : `L${cx} ${cy}Z`);
}

const stepKey = (c, k, n) => {
  const d = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 }[k];
  if (d) return c == null ? (d > 0 ? 0 : n - 1) : clamp(c + d, 0, n - 1);
  return k === 'Home' ? 0 : k === 'End' ? n - 1 : undefined;
};

// chart draws data as a line, area, bar, hbar (bars sideways), scatter, pie, donut, radar or heatmap chart. data is
// a list of numbers (one series), or of rows: objects with an x value and a value for each series.
//   ui.chart([{ day: 'Mon', solar: 3.1, grid: 1.2 }, …], { type: 'bar', x: 'day', unit: 'kWh', values: 'over' })
// Options:
//   x        the rows' key for x: a label, a number or a Date (line, area and scatter charts space those by value)
//   series   keys, or { key, label, tone, unit, type, curve, band: [lowKey, highKey] }; default every number in the
//            rows. type mixes kinds (bars with a line); band shades the range around a line, like lowest to highest
//   curve    linear, smooth or step, for lines and areas
//   stacked  stacks bars and areas
//   values   shows each value: 'over' the bar or point, 'inside' the bar near its end, or 'under' the chart; pies and
//            heatmaps take true. A value that doesn't fit is left to the hover readout
//   grid     gridlines at round values that follow the data's range and the chart's size (default true)
//   hover    under the pointer (or with the arrow keys once focused), a crosshair or highlight and every series'
//            value there (default true)
//   detail   a button that opens a larger view, with a table of the data; a function returns other data for it,
//            like a longer history, or a promise of it
//   legend   shown for two or more series (or pie slices); clicking a key hides or shows that series
//   min, max, unit, digits, warn and bad (bars past them take those tones), height (px, default 160), label (what
//   it shows, for screen readers and the detail view), xFormat(x) for x labels, keep (rows kept, default 1000)
// set(data) redraws it; push(row) adds a row.
export function chart(data, o = {}) {
  const type = o.type || 'line', round = type === 'pie' || type === 'donut', X = o.x;
  const plot = svg('svg', { class: 'plot', role: 'img' }), tip = h('div', { class: 'ui-tip', hidden: true, 'aria-live': 'polite' });
  const box = h('div', { class: 'box', style: `height: ${o.height ?? 160}px` }, plot, tip), keys = h('div', { class: 'ui-legend' });
  const el = h('div', { class: 'ui-chart' }, box, keys);
  let rows = [], S = [], G = null, cur = null, hov = null, span = 0;
  const off = new Set();
  const shown = () => S.filter(s => !off.has(s.key));
  const fv = (v, s) => format(v, { unit: s?.unit ?? o.unit ?? '', digits: o.digits });
  const xText = v => o.xFormat ? o.xFormat(v) : v instanceof Date
    ? span > 2 * 864e5 ? v.toLocaleDateString([], { month: 'short', day: 'numeric' }) : v.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
    : typeof v === 'number' ? format(v) : String(v ?? '');
  const lab = i => X != null ? xText(rows[i][X]) : String(i + 1);
  const put = (parent, tag, attrs, text) => {
    const e = svg(tag, attrs);
    if (text != null) e.textContent = text;
    parent.append(e);
    return e;
  };
  const add = (tag, attrs, text) => put(plot, tag, attrs, text);
  const val = (x, y, t, anchor = 'middle', ink) => add('text', { class: 'val' + (ink ? ' in' : ''), x, y, 'text-anchor': anchor, style: ink ? `fill: ${ink}` : null }, t);

  // xLabels writes the x labels that fit along the bottom, always including the last.
  const stride = (left, right) => {
    let w = 0;
    for (let i = 0; i < rows.length; i += Math.ceil(rows.length / 40)) w = Math.max(w, textW(lab(i)));
    return Math.max(1, Math.ceil(rows.length * (w + 10) / (right - left)));
  };
  const xLabels = (P, left, right, y) => {
    let edge = Infinity; // the left end of the label placed last, to its right
    for (let i = rows.length - 1, k = stride(left, right); i >= 0; i -= k) {
      const t = lab(i), half = textW(t) / 2, x = clamp(P[i], left + half, Math.max(left + half, right - half));
      if (x + half > edge - 6) continue;
      add('text', { class: 'tick', x, y, 'text-anchor': 'middle' }, t);
      edge = x - half;
    }
  };
  // fit is the value with its unit if that fits in w pixels, else without it, else null.
  const fit = (v, s, w) => [fv(v, s), format(v, { digits: o.digits })].find(t => textW(t) <= w) ?? null;
  // stack gives each series its [from, to] per row: from is the stack under it, NaN when it isn't stacked.
  const stack = (vis, stacks) => {
    const runs = {};
    return new Map(vis.map(s => {
      const k = stacks(s), st = k && (runs[k] ||= rows.map(() => 0));
      return [s, rows.map((r, i) => {
        const v = num(r[s.key]);
        if (!st) return [NaN, v];
        const b = st[i];
        st[i] += Number.isFinite(v) ? v : 0;
        return [b, st[i]];
      })];
    }));
  };

  function cartesian(W, H) {
    const vis = shown(), n = rows.length, V = o.values;
    const kind = s => s.type || (type === 'bar' || type === 'area' || type === 'scatter' ? type : 'line');
    const xs = rows.map((r, i) => X != null ? r[X] : i);
    const cat = vis.some(s => kind(s) === 'bar') || !xs.every(v => typeof v === 'number' || v instanceof Date);
    const ends = stack(vis, s => o.stacked && (kind(s) === 'bar' || kind(s) === 'area') && kind(s));
    const vals = [...ends.values()].flat(2);
    for (const s of vis) if (s.band) for (const r of rows) vals.push(num(r[s.band[0]]), num(r[s.band[1]]));
    const zero = vis.some(s => kind(s) === 'bar' || kind(s) === 'area'), fin = vals.filter(Number.isFinite).concat(zero ? [0] : []);
    let lo = o.min ?? (fin.length ? Math.min(...fin) : 0), hi = o.max ?? (fin.length ? Math.max(...fin) : 1);
    if (hi <= lo) {
      if (o.max == null) hi = lo + 1;
      if (o.min == null && !zero) lo -= 1;
      if (hi <= lo) hi = lo + 1;
    }
    const top = V === 'over' ? 22 : 8, bottom = H - (X != null ? 20 : 4) - (V === 'under' ? 16 : 0);
    const tk = ticks(lo, hi, Math.max(1, Math.floor((bottom - top) / 34)), o.min != null, o.max != null);
    lo = tk.lo;
    hi = tk.hi;
    const unit = o.unit ?? vis[0]?.unit ?? '', grid = o.grid !== false;
    const labels = tk.out.map((v, i) => tickText(v, tk.step, i === tk.out.length - 1 ? unit : ''));
    const left = grid ? 6 + Math.max(...labels.map(textW)) : 4, right = W - 6;
    const y = v => bottom - (v - lo) / (hi - lo) * (bottom - top);
    const xn = xs.map(Number), x0 = Math.min(...xn), x1 = Math.max(...xn), band = (right - left) / n;
    const P = xn.map((v, i) => cat ? left + band * (i + 0.5) : x1 === x0 ? (left + right) / 2 : left + (v - x0) / (x1 - x0) * (right - left));
    const base = y(clamp(0, lo, hi));
    if (grid) tk.out.forEach((v, i) => {
      add('line', { class: 'rule', x1: left, x2: right, y1: y(v), y2: y(v) });
      add('text', { class: 'tick', x: left - 6, y: y(v) + 4, 'text-anchor': 'end' }, labels[i]);
    });
    if (zero) add('line', { class: 'axis', x1: left, x2: right, y1: base, y2: base });
    if (X != null) xLabels(P, left, right, H - 6);

    for (const s of vis) {
      const E = ends.get(s), k = kind(s), c = `--c: ${s.paint[0]}`, curve = s.curve ?? o.curve;
      if (s.band) {
        const up = rows.map((r, i) => [P[i], y(num(r[s.band[1]]))]), down = rows.map((r, i) => [P[i], y(num(r[s.band[0]]))]);
        for (const run of segments(up, down)) add('path', { class: 'band', style: c, d: curvePath(run.map(q => q[0]), curve) + curvePath(run.map(q => q[1]).reverse(), curve, 'L', true) + 'Z' });
      }
      if (k === 'area') {
        const up = E.map((e, i) => [P[i], y(e[1])]), down = E.map((e, i) => [P[i], o.stacked ? y(e[0]) : base]);
        for (const run of segments(up, down)) add('path', { class: 'area', style: c, d: curvePath(run.map(q => q[0]), curve) + curvePath(run.map(q => q[1]).reverse(), curve, 'L', true) + 'Z' });
      }
    }

    const bars = vis.filter(s => kind(s) === 'bar'), groups = o.stacked ? Math.min(1, bars.length) : bars.length;
    const inside = V === 'inside' ? Math.max(0, ...bars.flatMap(s => rows.map(r => textW(fv(num(r[s.key]), s))))) + 8 : 0;
    const bw = Math.max(1, Math.min(Math.max(24, inside), (band * 0.8 - 2 * (groups - 1)) / (groups || 1)));
    const room = groups > 1 ? bw + 2 : band;
    const topBar = rows.map(r => bars.findLast(s => num(r[s.key])));
    bars.forEach((s, j) => {
      const E = ends.get(s), shift = o.stacked ? 0 : (j - (groups - 1) / 2) * (bw + 2);
      rows.forEach((r, i) => {
        const v = num(r[s.key]);
        if (!Number.isFinite(v)) return;
        const [b, t] = E[i], y0 = o.stacked ? y(b) - (b > 0 ? 2 : 0) : base, y1 = y(o.stacked ? t : v);
        if (o.stacked && y0 - y1 < 0.5) return;
        const tone = bars.length === 1 && level(v, o), [fill, ink] = tone ? paint(tone) : s.paint, cx = P[i] + shift;
        add('path', { class: 'bar', style: `--c: ${fill}`, d: barPath(cx - bw / 2, y0, y1, bw, !o.stacked || topBar[i] === s ? 4 : 0) });
        if (!V) return;
        const total = o.stacked && V !== 'inside', amount = total ? t : v, up = y1 <= y0;
        if (total && topBar[i] !== s) return;
        const inner = V === 'inside' && Math.abs(y0 - y1) >= 18 && fit(amount, s, bw - 2), outer = fit(amount, s, room);
        if (inner) val(cx, up ? y1 + 13 : y1 - 5, inner, 'middle', ink);
        else if (V === 'under') outer && val(cx, bottom + 14, outer);
        else if (!(o.stacked && V === 'inside') && outer && (up ? y1 - 5 > 10 : y1 + 13 < bottom)) val(cx, up ? y1 - 5 : y1 + 13, outer);
      });
    });

    const every = stride(left, right);
    for (const s of vis) {
      const E = ends.get(s), k = kind(s), c = `--c: ${s.paint[0]}`;
      if (k === 'bar') continue;
      const pts = E.map((e, i) => [P[i], y(e[1])]);
      if (k !== 'scatter') for (const run of segments(pts)) {
        add('path', { class: 'line', style: c, d: curvePath(run.map(q => q[0]), s.curve ?? o.curve) });
        if (run.length === 1) add('circle', { class: 'pt', style: c, cx: run[0][0][0], cy: run[0][0][1], r: 3 });
      }
      else pts.forEach(p => Number.isFinite(p[1]) && add('circle', { class: 'pt', style: c, cx: p[0], cy: p[1], r: 4 }));
      if (V) for (let i = n - 1; i >= 0; i -= every) if (Number.isFinite(pts[i][1])) val(P[i], V === 'under' ? bottom + 14 : pts[i][1] - 8, fv(num(rows[i][s.key]), s));
    }

    return {
      n,
      pick(mx, my) {
        let best = 0, d = Infinity;
        P.forEach((p, i) => {
          const e = type === 'scatter' ? Math.min(...vis.map(s => (p - mx) ** 2 + (y(num(rows[i][s.key])) - my) ** 2).filter(Number.isFinite)) : Math.abs(p - mx);
          if (e < d) [best, d] = [i, e];
        });
        return best;
      },
      mark(i) {
        if (bars.length) put(hov, 'rect', { class: 'wash', x: P[i] - band / 2, y: top, width: band, height: bottom - top });
        else put(hov, 'line', { class: 'cross', x1: P[i], x2: P[i], y1: top, y2: bottom });
        let at = bars.length ? top + 12 : bottom;
        for (const s of vis) {
          const v = ends.get(s)[i][1];
          if (kind(s) === 'bar' || !Number.isFinite(v)) continue;
          put(hov, 'circle', { class: 'pt', style: `--c: ${s.paint[0]}`, cx: P[i], cy: y(v), r: 4 });
          at = Math.min(at, y(v));
        }
        return {
          x: P[i], y: at, title: X != null ? lab(i) : null,
          lines: vis.map(s => [s.paint[0], fv(num(rows[i][s.key]), s),
            s.label + (s.band ? ` (${fv(num(rows[i][s.band[0]]), s)} – ${fv(num(rows[i][s.band[1]]), s)})` : '')]),
        };
      },
    };
  }

  function hbars(W, H) {
    const vis = shown(), n = rows.length, V = o.values, grid = o.grid !== false, groups = o.stacked ? 1 : vis.length;
    const ends = stack(vis, () => o.stacked && 'bar');
    const fin = [...ends.values()].flat(2).filter(Number.isFinite).concat(0);
    const texts = vis.flatMap(s => ends.get(s).map(e => fv(e[1], s)));
    const room = V === 'over' || V === 'under' ? Math.max(...texts.map(textW)) + 8 : 0;
    const left = X != null ? Math.min(W * 0.4, Math.max(...rows.map((_, i) => textW(lab(i)))) + 8) : 4;
    const right = W - 8 - room, top = 4, bottom = H - (grid ? 20 : 4);
    let lo = o.min ?? Math.min(...fin), hi = o.max ?? Math.max(...fin);
    if (hi <= lo) hi = lo + 1;
    const tk = ticks(lo, hi, Math.max(1, Math.floor((right - left) / 64)), o.min != null, o.max != null);
    const x = v => left + (v - tk.lo) / (tk.hi - tk.lo) * (right - left), base = x(clamp(0, tk.lo, tk.hi));
    const unit = o.unit ?? vis[0]?.unit ?? '', band = (bottom - top) / n, bh = Math.max(1, Math.min(24, (band * 0.8 - 2 * (groups - 1)) / (groups || 1)));
    if (grid) tk.out.forEach((v, i) => {
      const t = tickText(v, tk.step, i === tk.out.length - 1 ? unit : ''), half = textW(t) / 2;
      add('line', { class: 'rule', x1: x(v), x2: x(v), y1: top, y2: bottom });
      add('text', { class: 'tick', x: clamp(x(v), half, W - half), y: H - 6, 'text-anchor': 'middle' }, t);
    });
    add('line', { class: 'axis', x1: base, x2: base, y1: top, y2: bottom });
    const topBar = rows.map(r => vis.findLast(s => num(r[s.key])));
    rows.forEach((r, i) => {
      if (X == null) return;
      let t = lab(i);
      while (t.length > 1 && textW(t) > left - 4) t = t.slice(0, -2) + '…';
      add('text', { class: 'tick', x: left - 6, y: top + band * (i + 0.5) + 4, 'text-anchor': 'end' }, t);
    });
    vis.forEach((s, j) => ends.get(s).forEach(([b, t], i) => {
      const v = num(rows[i][s.key]);
      if (!Number.isFinite(v)) return;
      const cy = top + band * (i + 0.5) + (o.stacked ? 0 : (j - (groups - 1) / 2) * (bh + 2));
      const x0 = o.stacked ? x(b) + (b > 0 ? 2 : 0) : base, x1 = x(o.stacked ? t : v);
      if (o.stacked && x1 - x0 < 0.5) return;
      const tone = vis.length === 1 && level(v, o), [fill, ink] = tone ? paint(tone) : s.paint;
      add('path', { class: 'bar', style: `--c: ${fill}`, d: hbarPath(x0, x1, cy - bh / 2, bh, !o.stacked || topBar[i] === s ? 4 : 0) });
      if (!V) return;
      const total = o.stacked && V !== 'inside', txt = fv(total ? t : v, s), fwd = x1 >= x0;
      if (total && topBar[i] !== s) return;
      const inner = V === 'inside' && bh >= 14 && fit(v, s, Math.abs(x1 - x0) - 8);
      if (inner) val(fwd ? x1 - 6 : x1 + 6, cy + 4, inner, fwd ? 'end' : 'start', ink);
      else if (V === 'under') (groups === 1 || bh >= 12) && val(W - 4, cy + 4, txt, 'end');
      else if (!(o.stacked && V === 'inside') && (groups === 1 || bh >= 12)) val(fwd ? x1 + 5 : x1 - 5, cy + 4, txt, fwd ? 'start' : 'end');
    }));
    return {
      n,
      pick: (mx, my) => clamp(Math.floor((my - top) / band), 0, n - 1),
      mark(i) {
        put(hov, 'rect', { class: 'wash', x: left, y: top + band * i, width: right - left, height: band });
        return { x: Math.max(...vis.map(s => x(ends.get(s)[i][1])).filter(Number.isFinite), base), y: top + band * (i + 0.5), title: X != null ? lab(i) : null, lines: vis.map(s => [s.paint[0], fv(num(rows[i][s.key]), s), s.label]) };
      },
    };
  }

  function pie(W, H) {
    const s = shown()[0] || S[0], n = rows.length, color = i => paint(null, i, n);
    const vals = rows.map((r, i) => off.has('#' + i) ? 0 : Math.max(0, num(r[s.key]) || 0)), total = vals.reduce((a, b) => a + b, 0);
    const cx = W / 2, cy = H / 2, R = Math.max(10, Math.min(W, H) / 2 - 8), r0 = type === 'donut' ? R * 0.62 : 0, A = [];
    const pct = i => total ? Math.round(vals[i] / total * 100) + '%' : '';
    vals.reduce((a, v) => (A.push([a, a + (total ? v / total * 2 * Math.PI : 0)]), A.at(-1)[1]), -Math.PI / 2);
    if (!total) add('circle', { class: 'rule', cx, cy, r: R });
    A.forEach(([a0, a1], i) => {
      if (a1 <= a0) return;
      add('path', { class: 'slice', style: `--c: ${color(i)[0]}`, d: arc(cx, cy, R, r0, a0, a1) });
      const m = (a0 + a1) / 2, rr = r0 ? (R + r0) / 2 : R * 0.62;
      if (o.values && (a1 - a0) * rr > 30) val(cx + rr * Math.cos(m), cy + rr * Math.sin(m) + 4, pct(i), 'middle', color(i)[1]);
    });
    if (r0) {
      add('text', { class: 'total', x: cx, y: cy + (o.label ? 3 : 7), 'text-anchor': 'middle' }, fv(total, s));
      if (o.label) add('text', { class: 'tick', x: cx, y: cy + 19, 'text-anchor': 'middle' }, o.label);
    }
    return {
      n,
      pick(mx, my) {
        const d = Math.hypot(mx - cx, my - cy);
        let a = Math.atan2(my - cy, mx - cx);
        if (a < -Math.PI / 2) a += 2 * Math.PI;
        const i = A.findIndex(([a0, a1]) => a >= a0 && a < a1);
        return d > R + 8 || d < r0 - 4 || i < 0 ? null : i;
      },
      mark(i) {
        const [a0, a1] = A[i], m = (a0 + a1) / 2;
        if (a1 > a0) put(hov, 'path', { class: 'slice lift', style: `--c: ${color(i)[0]}`, d: arc(cx + 4 * Math.cos(m), cy + 4 * Math.sin(m), R, r0, a0, a1) });
        return { x: cx + R * Math.cos(m), y: cy + R * Math.sin(m), title: lab(i), lines: [[color(i)[0], fv(num(rows[i][s.key]), s), pct(i)]] };
      },
    };
  }

  function radar(W, H) {
    const vis = shown(), n = rows.length, grid = o.grid !== false;
    const vals = vis.flatMap(s => rows.map(r => num(r[s.key]))).filter(Number.isFinite);
    const tk = ticks(o.min ?? 0, o.max ?? Math.max(1e-9, ...vals), 4, true, o.max != null);
    const lw = X != null ? Math.max(...rows.map((_, i) => textW(lab(i)))) : 0;
    const cx = W / 2, cy = H / 2, R = Math.max(10, Math.min(W / 2 - lw - 10, H / 2 - 16));
    const ang = i => -Math.PI / 2 + i * 2 * Math.PI / n;
    const pt = (i, v) => {
      const r = (clamp(v, tk.lo, tk.hi) - tk.lo) / (tk.hi - tk.lo) * R;
      return [cx + r * Math.cos(ang(i)), cy + r * Math.sin(ang(i))];
    };
    const ring = (f) => 'M' + rows.map((r, i) => pt(i, f(r)).map(c => c.toFixed(1)).join(' ')).join('L') + 'Z';
    if (grid) tk.out.forEach((v, k) => {
      if (v <= tk.lo) return;
      add('path', { class: 'rule', d: ring(() => v) });
      add('text', { class: 'tick', x: cx + 4, y: pt(0, v)[1] + 11 }, tickText(v, tk.step, k === tk.out.length - 1 ? o.unit ?? '' : ''));
    });
    rows.forEach((_, i) => {
      const [ex, ey] = pt(i, tk.hi), c = Math.cos(ang(i)), sn = Math.sin(ang(i));
      add('line', { class: 'rule', x1: cx, y1: cy, x2: ex, y2: ey });
      if (X != null) add('text', { class: 'tick', x: cx + (R + 8) * c, y: cy + (R + 8) * sn + 4 + sn * 5, 'text-anchor': c > 0.3 ? 'start' : c < -0.3 ? 'end' : 'middle' }, lab(i));
    });
    for (const s of vis) add('path', { class: 'shape', style: `--c: ${s.paint[0]}`, d: ring(r => num(r[s.key]) || 0) });
    return {
      n,
      pick(mx, my) {
        let a = Math.atan2(my - cy, mx - cx) + Math.PI / 2;
        if (a < 0) a += 2 * Math.PI;
        return Math.round(a / (2 * Math.PI / n)) % n;
      },
      mark(i) {
        const [ex, ey] = pt(i, tk.hi);
        put(hov, 'line', { class: 'cross', x1: cx, y1: cy, x2: ex, y2: ey });
        for (const s of vis) {
          const v = num(rows[i][s.key]);
          if (Number.isFinite(v)) put(hov, 'circle', { class: 'pt', style: `--c: ${s.paint[0]}`, cx: pt(i, v)[0], cy: pt(i, v)[1], r: 4 });
        }
        return { x: ex, y: ey, title: lab(i), lines: vis.map(s => [s.paint[0], fv(num(rows[i][s.key]), s), s.label]) };
      },
    };
  }

  function heat(W, H) {
    const vis = shown(), n = rows.length, m = vis.length;
    if (!m) return null;
    const vals = vis.flatMap(s => rows.map(r => num(r[s.key]))).filter(Number.isFinite);
    const lo = o.min ?? Math.min(...vals), hi = o.max ?? Math.max(...vals), range = hi - lo || 1;
    const left = Math.min(W * 0.35, Math.max(...vis.map(s => textW(s.label))) + 8), right = W - 2, top = 2, bottom = H - (X != null ? 20 : 2);
    const cw = (right - left) / n, ch = (bottom - top) / m, P = rows.map((_, i) => left + cw * (i + 0.5));
    const cell = (i, j, cls, style) => put(cls === 'heat lift' ? hov : plot, 'rect', { class: cls, style, x: left + i * cw + 1, y: top + j * ch + 1, width: Math.max(0, cw - 2), height: Math.max(0, ch - 2), rx: Math.min(3, cw / 4) });
    const share = v => clamp((v - lo) / range, 0, 1);
    vis.forEach((s, j) => {
      add('text', { class: 'tick', x: left - 6, y: top + ch * (j + 0.5) + 4, 'text-anchor': 'end' }, s.label);
      rows.forEach((r, i) => {
        const v = num(r[s.key]), ok = Number.isFinite(v);
        cell(i, j, ok ? 'heat v' : 'heat', ok ? `--p: ${Math.round(12 + 88 * share(v))}%` : null);
        const t = ok && o.values && fv(v, s);
        if (t && textW(t) <= cw - 4 && ch >= 14) val(P[i], top + ch * (j + 0.5) + 4, t, 'middle', share(v) > 0.6 ? 'var(--on-accent)' : 'var(--text)');
      });
    });
    if (X != null) xLabels(P, left, right, H - 6);
    return {
      n, m, lo, hi,
      pick: (mx, my) => [clamp(Math.floor((mx - left) / cw), 0, n - 1), clamp(Math.floor((my - top) / ch), 0, m - 1)],
      key(c, k) {
        const [i, j] = c || [0, 0], d = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[k];
        return d ? [clamp(i + d[0], 0, n - 1), clamp(j + d[1], 0, m - 1)] : k === 'Home' ? [0, j] : k === 'End' ? [n - 1, j] : undefined;
      },
      mark([i, j]) {
        cell(i, j, 'heat lift');
        const s = vis[j], v = num(rows[i][s.key]);
        return { x: P[i] + cw / 2, y: top + ch * (j + 0.5), title: lab(i), lines: [[`color-mix(in srgb, var(--accent) ${Math.round(12 + 88 * share(v))}%, var(--panel))`, fv(v, s), s.label]] };
      },
    };
  }

  const legend = () => {
    if (type === 'heatmap') {
      keys.hidden = !G;
      return G && keys.replaceChildren(h('span', { class: 'scale' }, fv(G.lo), h('i'), fv(G.hi)));
    }
    const s0 = shown()[0] || S[0];
    const items = round ? rows.map((r, i) => ['#' + i, lab(i), paint(null, i, rows.length)[0], fv(num(r[s0?.key]), s0), false])
      : S.map(s => [s.key, s.label, s.paint[0], null, type === 'radar' || !/bar|area|scatter/.test(s.type || type)]);
    keys.hidden = !(o.legend ?? items.length > 1);
    keys.replaceChildren(...items.map(([k, t, c, v, line]) => h('button', {
      type: 'button', class: 'key', 'aria-pressed': String(!off.has(k)), style: `--c: ${c}`,
      onclick: () => {
        off.has(k) ? off.delete(k) : off.add(k);
        draw();
      },
    }, h('i', { class: line ? 'ln' : null }), t, v != null && h('b', {}, v))));
  };

  const summary = () => {
    const name = o.label ?? 'Chart', s0 = shown()[0] || S[0];
    if (!G) return name + ': no data yet';
    if (round) return name + ': ' + rows.map((r, i) => `${lab(i)} ${fv(num(r[s0.key]), s0)}`).join(', ');
    return name + ': ' + shown().map(s => {
      const v = rows.map(r => num(r[s.key])).filter(Number.isFinite);
      return v.length ? `${s.label} from ${fv(Math.min(...v), s)} to ${fv(Math.max(...v), s)}, latest ${fv(v.at(-1), s)}` : `${s.label}: no data`;
    }).join('; ');
  };

  const hide = () => {
    cur = null;
    tip.hidden = true;
    hov?.replaceChildren();
  };
  const show = c => {
    if (!G || c == null) return hide();
    cur = Array.isArray(c) ? [Math.min(c[0], G.n - 1), Math.min(c[1], G.m - 1)] : Math.min(c, G.n - 1);
    hov.replaceChildren();
    const m = G.mark(cur);
    tip.replaceChildren(...[m.title && h('small', {}, m.title),
      ...m.lines.map(([color, v, l]) => h('div', { style: `--c: ${color}` }, h('i'), h('b', {}, v), l && h('span', {}, l)))].filter(Boolean));
    tip.hidden = false;
    const w = tip.offsetWidth, th = tip.offsetHeight;
    tip.style.left = Math.max(0, m.x + 14 + w > box.clientWidth ? m.x - 14 - w : m.x + 14) + 'px';
    tip.style.top = clamp(m.y - th / 2, 0, Math.max(0, box.clientHeight - th)) + 'px';
  };

  const draw = () => {
    const W = box.clientWidth, H = box.clientHeight;
    if (!W || !H) return;
    plot.setAttribute('viewBox', `0 0 ${W} ${H}`);
    plot.replaceChildren();
    G = rows.length && S.length ? (round ? pie : type === 'radar' ? radar : type === 'heatmap' ? heat : type === 'hbar' ? hbars : cartesian)(W, H) : null;
    if (!G) add('text', { class: 'none', x: W / 2, y: H / 2, 'text-anchor': 'middle' }, 'No data yet');
    plot.append(hov = svg('g', { class: 'hov' }));
    legend();
    plot.setAttribute('aria-label', summary());
    cur != null && G ? show(cur) : hide();
  };
  new ResizeObserver(draw).observe(box);

  if (o.hover !== false) {
    box.tabIndex = 0;
    const at = e => {
      const b = plot.getBoundingClientRect();
      return G?.pick(e.clientX - b.left, e.clientY - b.top);
    };
    plot.addEventListener('pointermove', e => show(at(e)));
    plot.addEventListener('pointerdown', e => show(at(e)));
    plot.addEventListener('pointerleave', e => e.pointerType === 'mouse' && hide());
    box.addEventListener('focus', () => G && box.matches(':focus-visible') && show(G.key ? G.key(null, 'End') : G.n - 1));
    box.addEventListener('blur', hide);
    box.addEventListener('keydown', e => {
      const c = G && (G.key ? G.key(cur, e.key) : stepKey(cur, e.key, G.n));
      if (c != null) {
        e.preventDefault();
        show(c);
      } else if (e.key === 'Escape') hide();
    });
  }

  if (o.detail) {
    const more = button('', () => openDetail(), { icon: 'maximize', title: 'Open larger', small: true });
    more.classList.add('more');
    box.append(more);
  }
  const openDetail = async () => {
    const title = o.label ?? 'Chart', big = chart([], { ...o, detail: false, height: Math.round(clamp(innerHeight * 0.55, 200, 460)) });
    const list = h('div', { class: 'ui-detail-table', hidden: true });
    const d = h('dialog', { class: 'modal ui-detail', 'aria-label': title, onclose: () => d.remove(), onclick: e => e.target === d && d.close() },
      h('div', { class: 'ui-spread' }, h('h2', {}, title), row(
        segmented(['Chart', 'Table'], 'Chart', v => {
          big.hidden = v === 'Table';
          list.hidden = v !== 'Table';
        }, { label: 'View' }),
        button('', () => d.close(), { icon: 'x', title: 'Close' }))),
      big, list);
    document.body.append(d);
    d.showModal();
    let full = rows;
    if (typeof o.detail === 'function') {
      const wait = spinner();
      big.hidden = true;
      big.before(wait);
      try {
        full = (await o.detail()) || [];
      } catch (e) {
        full = [];
        big.after(empty(e.message || 'Could not load the data'));
      } finally {
        wait.remove();
        big.hidden = !list.hidden;
      }
    }
    big.set(full);
    const col = (key, label, s) => ({ key, label, unit: s.unit ?? o.unit, digits: o.digits });
    const cols = [{ key: '_x', label: o.xLabel ?? (span ? 'Time' : X ?? '#') },
      ...S.flatMap(s => [col(s.key, s.label, s), ...s.band ? [col(s.band[0], s.label + ' lowest', s), col(s.band[1], s.label + ' highest', s)] : []])];
    list.replaceChildren(table(cols, full.map((r, i) => r !== null && typeof r === 'object' ? { ...r, _x: X != null ? xText(r[X]) : i + 1 } : { value: r, _x: i + 1 })));
  };

  el.set = list => {
    rows = (list || []).slice(-(o.keep ?? 1000)).map(r => r !== null && typeof r === 'object' ? r : { value: r });
    S = (o.series || Object.keys(rows[0] || {}).filter(k => k !== X && rows.some(r => typeof r[k] === 'number'))).map((s, i, all) => {
      s = typeof s === 'string' ? { key: s } : s;
      return { ...s, label: s.label ?? (s.key === 'value' ? o.label ?? 'Value' : s.key), paint: paint(s.tone, i, all.length) };
    });
    const t = X != null ? rows.map(r => r[X]).filter(v => v instanceof Date).map(Number) : [];
    span = t.length ? Math.max(...t) - Math.min(...t) : 0;
    draw();
    return el;
  };
  el.push = r => el.set([...rows, r]);
  return el.set(data);
}

// stat is a big number with its unit, a label above and a line below. trend shows a change with an arrow.
// size is xl, lg or md. set(value, { sub, trend }) updates it.
export function stat(value, { label, icon: ic, unit = '', digits, sub, trend, tone, warn, bad, size = 'xl' } = {}) {
  const num = h('b'), arrow = h('span', { class: 'trend' }), line = h('span', { class: 'sub' });
  const el = h('div', { class: 'ui-stat' }, label != null && h('span', { class: 'ui-label' }, ic && icon(ic, 12), label),
    h('div', { class: 'v', 'data-size': size }, num, unit && h('small', { class: /^[%°]/.test(unit) ? 'tight' : null }, unit), arrow), line);
  el.set = (v, o = {}) => {
    num.textContent = format(v, { digits });
    setTone(el, level(v, { warn, bad }) || tone);
    const t = 'trend' in o ? o.trend : trend;
    arrow.hidden = t == null || !Number.isFinite(+t);
    if (!arrow.hidden) arrow.replaceChildren(icon(t < 0 ? 'arrow-down' : 'arrow-up', 12), format(Math.abs(t), { digits, unit }));
    line.textContent = ('sub' in o ? o.sub : sub) ?? '';
    return el;
  };
  return el.set(value);
}

const prim = v => v === null || typeof v !== 'object';

// keyValue lists an object's keys and values: primitives as text, lists of them comma-joined, anything else
// as compact JSON. set(data) updates it.
export function keyValue(data) {
  const el = h('dl', { class: 'kv' });
  el.set = d => {
    el.replaceChildren(...Object.entries(d || {}).flatMap(([k, v]) => [h('dt', {}, k),
      h('dd', {}, prim(v) ? String(v) : Array.isArray(v) && v.every(prim) ? v.map(String).join(', ') : h('code', {}, JSON.stringify(v)))]));
    return el;
  };
  return el.set(data);
}

// table shows rows under column headings. columns are keys, or { key, label, unit, digits, align, format }
// where format(value, row) returns the cell. Rows are objects (or arrays, in column order). Numbers are
// right-aligned. sort: true sorts the rows by a column when its heading is clicked. set(rows) updates it.
export function table(cols, rows, { empty: none = 'Nothing yet', sort } = {}) {
  const c = cols.map(x => typeof x === 'string' ? { key: x } : x);
  const cell = (r, i) => Array.isArray(r) ? r[i] : r[c[i].key];
  let list = [], by = -1, dir = 1;
  const heads = c.map((x, i) => h('th', { scope: 'col' }, sort ? h('button', { type: 'button', class: 'sort', onclick: () => {
    dir = by === i ? -dir : 1;
    by = i;
    draw();
  } }, x.label ?? x.key, icon('arrow-up', 12)) : x.label ?? x.key));
  const body = h('tbody');
  const el = h('table', { class: 'ui-table' }, h('thead', {}, h('tr', {}, heads)), body);
  const blank = v => v == null || v === '';
  const order = (a, b) => {
    const x = cell(a, by), y = cell(b, by);
    if (blank(x) || blank(y)) return blank(x) - blank(y); // empty cells last, either way
    return (typeof x === 'number' && typeof y === 'number' ? x - y : String(x).localeCompare(String(y), undefined, { numeric: true })) * dir;
  };
  const draw = () => {
    const num = c.map((x, i) => x.align === 'right' || x.align !== 'left' && list.some(r => typeof cell(r, i) === 'number'));
    heads.forEach((th, i) => {
      th.classList.toggle('num', num[i]);
      if (sort) th.setAttribute('aria-sort', by !== i ? 'none' : dir > 0 ? 'ascending' : 'descending');
    });
    const shown = by < 0 ? list : [...list].sort(order);
    body.replaceChildren(...(shown.length ? shown.map(r => h('tr', {}, c.map((x, i) => {
      const v = cell(r, i);
      return h('td', { class: num[i] ? 'num' : null }, x.format ? x.format(v, r) : num[i] ? format(v, x) : v ?? '');
    }))) : [h('tr', {}, h('td', { colSpan: c.length, class: 'none' }, none))]));
  };
  el.set = rows => {
    list = rows || [];
    draw();
    return el;
  };
  return el.set(rows);
}

// spinner shows something is loading: kind ring, dots or spokes, size in pixels. empty is a placeholder for no data.
export function spinner(label = 'Loading', { kind = 'ring', size } = {}) {
  const n = { dots: 3, spokes: 8 }[kind] || 0;
  return h('span', { class: 'ui-spin' + (n ? ' ' + kind : ''), role: 'status', 'aria-label': label, style: size ? `--size: ${size}px` : null },
    Array.from({ length: n }, (_, i) => h('i', { style: `--i: ${i}` })));
}
export const empty = (text, ic = 'info') => h('div', { class: 'ui-empty' }, icon(ic, 20), h('span', {}, text));

// ---- more inputs

const decimals = step => (String(step).split('.')[1] || '').length;
const snapTo = (v, min, max, step) => clamp(+(Math.round((v - min) / step) * step + min).toFixed(6), min, max);

// knob is a round control from min to max, turned by dragging around it, with the arrow keys, or with the mouse
// wheel once focused. look 'arc' is a ring with the value inside; 'dial' is a raised knob with a pointer, a ring of
// dots and − and + buttons. It calls back as it turns, or once let go with live: false.
export function knob(value, onchange, { min = 0, max = 100, step = 1, unit = '', digits, label, size = 120, look = 'arc', tone, live = true } = {}) {
  const dial = look === 'dial', A0 = 135, SWEEP = 270, N = 21; // 270° from the bottom left, open at the bottom
  const at = (deg, r) => [50 + r * Math.cos(deg * Math.PI / 180), 50 + r * Math.sin(deg * Math.PI / 180)];
  const face = svg('svg', { viewBox: '0 0 100 100', 'aria-hidden': 'true' });
  let v = snapTo(value == null ? min : +value, min, max, step), parts;
  if (dial) {
    const dots = Array.from({ length: N }, (_, i) => {
      const [cx, cy] = at(A0 + SWEEP * i / (N - 1), 46);
      return svg('circle', { cx: cx.toFixed(2), cy: cy.toFixed(2), r: 2.4, class: 'tick' });
    });
    const needle = svg('line', { class: 'needle' });
    face.append(...dots, svg('circle', { cx: 50, cy: 50, r: 34, class: 'cap' }), needle);
    parts = p => {
      dots.forEach((d, i) => d.classList.toggle('on', i <= Math.round(p * (N - 1))));
      const [x1, y1] = at(A0 + SWEEP * p, 20), [x2, y2] = at(A0 + SWEEP * p, 28);
      Object.entries({ x1, y1, x2, y2 }).forEach(([k, n]) => needle.setAttribute(k, n.toFixed(2)));
    };
  } else {
    const d = 'M 21.7 78.3 A 40 40 0 1 1 78.3 78.3', val = svg('path', { d, pathLength: 100, class: 'val' }), dot = svg('circle', { r: 7, class: 'handle' });
    face.classList.add('ui-arc');
    face.append(svg('path', { d, pathLength: 100, class: 'track' }), val, dot);
    parts = p => {
      val.style.strokeDasharray = `${p * 100} 100`;
      val.style.opacity = p > 0 ? 1 : 0;
      const [x, y] = at(A0 + SWEEP * p, 40);
      dot.setAttribute('cx', x.toFixed(2));
      dot.setAttribute('cy', y.toFixed(2));
    };
  }
  const num = h('b');
  const turn = h('div', { role: 'slider', tabindex: 0, 'aria-label': label, 'aria-valuemin': min, 'aria-valuemax': max }, face,
    h('div', { class: 'in' }, num, label != null && !dial && h('small', {}, label)));
  const show = () => {
    parts((v - min) / (max - min || 1));
    num.textContent = format(v, { unit, digits: digits ?? decimals(step) });
    turn.setAttribute('aria-valuenow', v);
    turn.setAttribute('aria-valuetext', num.textContent);
  };
  const go = (n, fire = true) => {
    n = snapTo(n, min, max, step);
    if (n === v) return;
    v = n;
    show();
    if (fire) onchange?.(v);
  };
  const angle = e => {
    const r = turn.getBoundingClientRect();
    const t = ((Math.atan2(e.clientY - r.top - r.height / 2, e.clientX - r.left - r.width / 2) * 180 / Math.PI - A0) % 360 + 360) % 360;
    return min + (t <= SWEEP ? t : t < SWEEP + (360 - SWEEP) / 2 ? SWEEP : 0) / SWEEP * (max - min); // in the gap: the nearer end
  };
  let start = null;
  turn.addEventListener('pointerdown', e => {
    if (e.button) return;
    start = v;
    turn.setPointerCapture(e.pointerId);
    turn.focus();
    go(angle(e), live);
    e.preventDefault();
  });
  turn.addEventListener('pointermove', e => {
    if (start == null) return;
    const n = angle(e);
    if (Math.abs(n - v) <= (max - min) / 2) go(n, live); // not across the gap, from one end to the other
  });
  const end = () => {
    if (start != null && !live && v !== start) onchange?.(v);
    start = null;
  };
  turn.addEventListener('pointerup', end);
  turn.addEventListener('pointercancel', end);
  turn.addEventListener('keydown', e => {
    const big = Math.max(step, (max - min) / 10);
    const n = { ArrowUp: v + step, ArrowRight: v + step, ArrowDown: v - step, ArrowLeft: v - step, PageUp: v + big, PageDown: v - big, Home: min, End: max }[e.key];
    if (n == null) return;
    e.preventDefault();
    go(n);
  });
  turn.addEventListener('wheel', e => {
    if (document.activeElement !== turn) return; // not while the page scrolls past it
    e.preventDefault();
    go(v + (e.deltaY < 0 ? step : -step));
  }, { passive: false });
  const el = h('div', { class: 'ui-knob' + (dial ? ' dial' : ''), style: `--size: ${size}px` }, turn,
    dial && [button('', () => go(v - step), { icon: 'minus', title: 'Less', small: true }), button('', () => go(v + step), { icon: 'plus', title: 'More', small: true })]);
  setTone(el, tone);
  show();
  return wire(el, () => v, x => {
    v = snapTo(x == null ? min : +x, min, max, step);
    show();
  });
}

const hexRgb = s => {
  const m = /^#?([0-9a-f]{3}|[0-9a-f]{6})$/i.exec(String(s ?? '').trim());
  if (!m) return null;
  const x = m[1].length === 3 ? [...m[1]].map(c => c + c).join('') : m[1];
  return [0, 2, 4].map(i => parseInt(x.slice(i, i + 2), 16));
};
const rgbHex = rgb => '#' + rgb.map(c => Math.round(c).toString(16).padStart(2, '0')).join('');
function rgbHsv([r, g, b]) {
  [r, g, b] = [r / 255, g / 255, b / 255];
  const mx = Math.max(r, g, b), d = mx - Math.min(r, g, b);
  const hue = !d ? 0 : mx === r ? ((g - b) / d + 6) % 6 : mx === g ? (b - r) / d + 2 : (r - g) / d + 4;
  return [hue * 60, mx ? d / mx : 0, mx];
}
const hsvRgb = (H, S, V) => [5, 3, 1].map(n => {
  const k = (n + H / 60) % 6;
  return (V - V * S * Math.max(0, Math.min(k, 4 - k, 1))) * 255;
});

// colorPicker picks a color as #rrggbb: a swatch that opens a picker (saturation and brightness, hue and the hex
// code), or the picker itself with inline: true. swatches are colors to pick with one click. It calls back when you
// let go, or while dragging with live: true.
export function colorPicker(value, onchange, { label = 'Color', swatches, inline, live } = {}) {
  let [H, S, V] = rgbHsv(hexRgb(value) || [59, 108, 246]), trig;
  const hex = () => rgbHex(hsvRgb(H, S, V));
  let last = hex();
  const thumb = h('i', { class: 'thumb' }), chip = h('i', { class: 'chip' }), words = h('span');
  const area = h('div', { class: 'sv', role: 'slider', tabindex: 0, 'aria-label': 'Saturation and brightness' }, thumb);
  const hue = h('input', { type: 'range', class: 'hue', min: 0, max: 359, step: 1, 'aria-label': 'Hue' });
  const commit = () => {
    const x = hex();
    if (x !== last) onchange?.(last = x);
  };
  const show = () => {
    const x = hex();
    area.style.setProperty('--hue', H);
    for (const e of [area, chip, trig]) e?.style.setProperty('--c', x);
    thumb.style.left = S * 100 + '%';
    thumb.style.top = (1 - V) * 100 + '%';
    hue.value = H;
    box.set(x);
    words.textContent = x;
    area.setAttribute('aria-valuetext', `saturation ${Math.round(S * 100)}%, brightness ${Math.round(V * 100)}%`);
  };
  const take = c => {
    const rgb = hexRgb(c);
    if (rgb) {
      const [h2, s2, v2] = rgbHsv(rgb);
      [H, S, V] = [s2 ? h2 : H, s2, v2]; // greys keep the hue they had
    }
    show();
    commit();
  };
  const box = input('', take, { label: 'Hex code', placeholder: '#3b6cf6' });
  let dragging = false;
  const drag = e => {
    const r = area.getBoundingClientRect();
    S = clamp((e.clientX - r.left) / r.width, 0, 1);
    V = 1 - clamp((e.clientY - r.top) / r.height, 0, 1);
    show();
    if (live) commit();
  };
  area.addEventListener('pointerdown', e => {
    if (e.button) return;
    dragging = true;
    area.setPointerCapture(e.pointerId);
    area.focus();
    drag(e);
    e.preventDefault();
  });
  area.addEventListener('pointermove', e => dragging && drag(e));
  for (const ev of ['pointerup', 'pointercancel']) area.addEventListener(ev, () => dragging && (dragging = false, commit()));
  area.addEventListener('keydown', e => {
    const d = e.shiftKey ? 0.1 : 0.01, k = e.key;
    if (k === 'ArrowLeft' || k === 'ArrowRight') S = clamp(S + (k === 'ArrowRight' ? d : -d), 0, 1);
    else if (k === 'ArrowUp' || k === 'ArrowDown') V = clamp(V + (k === 'ArrowUp' ? d : -d), 0, 1);
    else return;
    e.preventDefault();
    show();
    commit();
  });
  hue.addEventListener('input', () => {
    H = +hue.value;
    show();
    if (live) commit();
  });
  hue.addEventListener('change', commit);
  const panel = h('div', { class: 'ui-color' }, area, hue, h('div', { class: 'ui-row' }, chip, box),
    swatches?.length && h('div', { class: 'swatches' }, swatches.map(c => h('button', { type: 'button', class: 'swatch', style: `--c: ${c}`, title: c, 'aria-label': c, onclick: () => take(c) }))));
  if (!inline) {
    trig = h('button', { type: 'button', class: 'ui-pick', 'aria-haspopup': 'dialog', 'aria-expanded': 'false' }, h('i', { class: 'chip' }), h('span', { class: 'ui-sr' }, label + ': '), words);
    const p = pop('ui-popcard', panel);
    trig.addEventListener('click', toggler(trig, () => p));
  }
  show();
  return wire(trig || panel, () => last, v => {
    const rgb = hexRgb(v);
    if (!rgb) return;
    [H, S, V] = rgbHsv(rgb);
    last = hex();
    show();
  });
}

// pad is a 2D control, the "matrix": a point moved around an area, like a light's warmth (x) and brightness (y),
// as { x, y }. With curve: true the value is a list of points joined by a smooth line, like a fan curve (temperature
// → fan speed). Drag a point, or focus it and use the arrow keys (Shift for steps of 10). x and y are
// { min, max, step, unit, label }. It calls back while dragging, or once let go with live: false.
export function pad(value, onchange, { x: xo, y: yo, height = 200, curve, live = true, label } = {}) {
  const X = { min: 0, max: 100, step: 1, unit: '', label: 'X', ...xo }, Y = { min: 0, max: 100, step: 1, unit: '', label: 'Y', ...yo };
  const bg = svg('rect', { class: 'bg', x: 0.5, y: 0.5, rx: 6 }), rules = svg('g'), cross = svg('path', { class: 'cross' }), line = svg('path', { class: 'line' }), dots = svg('g');
  const plot = svg('svg', { class: 'plot' });
  plot.append(bg, rules, cross, line, dots);
  const box = h('div', { class: 'box', style: `height: ${height}px` }, plot), out = h('output', { 'aria-live': 'polite' });
  const el = h('div', { class: 'ui-pad', role: 'group', 'aria-label': label }, box, out);
  let pts = [], marks = [], W = 0, Ht = height, active = 0, held = null;
  const px = p => [(p.x - X.min) / (X.max - X.min) * W, Ht - (p.y - Y.min) / (Y.max - Y.min) * Ht];
  const say = p => `${X.label} ${format(p.x, { unit: X.unit, digits: X.digits ?? decimals(X.step) })} · ${Y.label} ${format(p.y, { unit: Y.unit, digits: Y.digits ?? decimals(Y.step) })}`;
  const draw = () => {
    if (!W) return;
    bg.setAttribute('width', W - 1);
    bg.setAttribute('height', Ht - 1);
    const inner = A => ticks(A.min, A.max, Math.max(2, Math.round((A === X ? W : Ht) / 70)), true, true).out.filter(v => v > A.min && v < A.max);
    rules.replaceChildren(
      ...inner(X).map(v => svg('path', { class: 'rule', d: `M${Math.round(px({ x: v, y: Y.min })[0]) + 0.5} 0V${Ht}` })),
      ...inner(Y).map(v => svg('path', { class: 'rule', d: `M0 ${Math.round(px({ x: X.min, y: v })[1]) + 0.5}H${W}` })));
    const p = pts.map(px);
    marks.forEach((m, i) => {
      m.setAttribute('cx', p[i][0].toFixed(1));
      m.setAttribute('cy', p[i][1].toFixed(1));
      m.setAttribute('aria-valuetext', say(pts[i]));
    });
    cross.setAttribute('d', curve || !p.length ? '' : `M${p[0][0].toFixed(1)} 0V${Ht}M0 ${p[0][1].toFixed(1)}H${W}`);
    line.setAttribute('d', curve && p.length > 1 ? curvePath(p, 'smooth') : '');
    out.textContent = pts[active] ? say(pts[active]) : '';
  };
  const fire = () => onchange?.(curve ? pts.map(p => ({ ...p })) : { ...pts[0] });
  const put = (i, x, y) => {
    const lo = curve && i > 0 ? pts[i - 1].x + X.step : X.min, hi = curve && i < pts.length - 1 ? pts[i + 1].x - X.step : X.max;
    pts[i] = { x: clamp(snapTo(x, X.min, X.max, X.step), lo, hi), y: snapTo(y, Y.min, Y.max, Y.step) }; // points stay in order
    active = i;
    draw();
  };
  const key = (e, i) => {
    const m = { ArrowLeft: [-X.step, 0], ArrowRight: [X.step, 0], ArrowUp: [0, Y.step], ArrowDown: [0, -Y.step] }[e.key], d = e.shiftKey ? 10 : 1;
    if (!m) return;
    e.preventDefault();
    put(i, pts[i].x + m[0] * d, pts[i].y + m[1] * d);
    fire();
  };
  const build = v => {
    pts = (curve ? v || [] : [v || { x: (X.min + X.max) / 2, y: (Y.min + Y.max) / 2 }]).map(p => ({ x: +p.x, y: +p.y }));
    if (curve) pts.sort((a, b) => a.x - b.x);
    if (marks.length !== pts.length) {
      marks = pts.map((_, i) => {
        const m = svg('circle', { class: 'pt', r: 7, tabindex: 0, role: 'slider', 'aria-label': curve ? `Point ${i + 1}` : label || 'Position' });
        m.addEventListener('focus', () => {
          active = i;
          draw();
        });
        m.addEventListener('keydown', e => key(e, i));
        return m;
      });
      dots.replaceChildren(...marks);
    }
    active = clamp(active, 0, pts.length - 1);
    draw();
  };
  const where = e => {
    const r = box.getBoundingClientRect(), x = e.clientX - r.left, y = e.clientY - r.top;
    return [X.min + x / W * (X.max - X.min), Y.min + (Ht - y) / Ht * (Y.max - Y.min), x, y];
  };
  box.addEventListener('pointerdown', e => {
    if (e.button || !pts.length) return;
    const [vx, vy, x, y] = where(e);
    let i = 0;
    if (curve) { // the nearest point, if it's close
      const d = pts.map(px).map(q => Math.hypot(q[0] - x, q[1] - y));
      i = d.indexOf(Math.min(...d));
      if (!(d[i] < 24)) return;
    }
    held = i;
    box.setPointerCapture(e.pointerId);
    marks[i].focus({ preventScroll: true });
    if (!curve) {
      put(i, vx, vy);
      if (live) fire();
    }
    e.preventDefault();
  });
  box.addEventListener('pointermove', e => {
    if (held == null) return;
    const [vx, vy] = where(e);
    put(held, vx, vy);
    if (live) fire();
  });
  const end = () => {
    if (held != null && !live) fire();
    held = null;
  };
  box.addEventListener('pointerup', end);
  box.addEventListener('pointercancel', end);
  new ResizeObserver(() => {
    W = box.clientWidth;
    Ht = box.clientHeight;
    draw();
  }).observe(box);
  build(value);
  return wire(el, () => curve ? pts.map(p => ({ ...p })) : { ...pts[0] }, build);
}

// toggleButton is a button that stays pressed until it's pressed again, like Mute. on: { text, icon } shows instead
// while pressed (Mute → Unmute); round: true makes it a big round button with the text below. It calls back with
// true or false.
export function toggleButton(text, pressed, onchange, { icon: ic, on, round, title } = {}) {
  let v = !!pressed;
  const b = h('button', { type: 'button', class: 'ui-press' + (round ? ' round' : ''), title });
  const show = () => {
    const s = v && on ? { text, icon: ic, ...on } : { text, icon: ic };
    b.replaceChildren(...(round ? [h('span', { class: 'face' }, s.icon && icon(s.icon, 22)), h('small', {}, s.text)] : [s.icon && icon(s.icon, 16), s.text].filter(Boolean)));
    b.classList.toggle('pressed', v);
    if (!on) b.setAttribute('aria-pressed', v); // with on, the changing text says it
  };
  b.addEventListener('click', () => {
    v = !v;
    show();
    onchange?.(v);
  });
  show();
  return wire(b, () => v, x => {
    v = !!x;
    show();
  });
}

// textarea is a text box of several lines, rows tall; mono for code. It calls back when you leave it, or as you
// type with live: true.
export function textarea(value, onchange, { label, placeholder, rows = 4, live, mono } = {}) {
  const t = h('textarea', { class: 'ui-textarea' + (mono ? '' : ' prose'), rows, placeholder, 'aria-label': label, value: value ?? '' });
  t.addEventListener(live ? 'input' : 'change', () => onchange?.(t.value));
  t.set = v => {
    t.value = v ?? '';
    return t;
  };
  return t;
}

async function copyText(s) {
  if (navigator.clipboard && isSecureContext) return navigator.clipboard.writeText(s);
  const t = h('textarea', { value: s, style: 'position: fixed; opacity: 0' }); // plain http has no clipboard API
  document.body.append(t);
  t.select();
  document.execCommand('copy');
  t.remove();
}

// output is text to read but not edit, like a command's output or a log: monospace unless mono: false, with a copy
// button. set(text) replaces it; push(line) adds a line, keeping the last keep lines, and follows the end unless
// you've scrolled up.
export function output(text, { label, mono = true, copy = true, height = 200, keep = 500 } = {}) {
  const pre = h('pre', { tabindex: 0, 'aria-label': label, style: `max-height: ${height}px` });
  const copyBtn = copy && button('', async () => {
    await copyText(pre.textContent);
    copyBtn.replaceChildren(icon('check', 14));
    setTimeout(() => copyBtn.replaceChildren(icon('copy', 14)), 1500);
  }, { icon: 'copy', title: 'Copy', small: true });
  const el = h('div', { class: 'ui-output' + (mono ? '' : ' prose') }, pre, copyBtn);
  let lines = [];
  const show = () => {
    const atEnd = pre.scrollHeight - pre.scrollTop - pre.clientHeight < 24;
    pre.textContent = lines.join('\n');
    if (atEnd) pre.scrollTop = pre.scrollHeight;
  };
  el.set = t => {
    lines = String(t ?? '').split('\n').slice(-keep);
    show();
    return el;
  };
  el.push = line => {
    lines = [...lines, ...String(line ?? '').split('\n')].slice(-keep);
    show();
    return el;
  };
  return el.set(text);
}

// ---- floating panels: menus, tips and pickers. They're popovers, so they show above everything, dialogs too, and
// a card's edge doesn't cut them off.

const pop = (cls, ...kids) => h('div', { class: 'ui-pop ' + cls, popover: 'auto' }, kids);

// place puts panel by anchor: below it (or above, without room) for 'bottom', centered above for 'above', at its
// right for 'right' (submenus) and 'tip' (bubbles, which go below without room). It keeps it on screen.
function place(anchor, panel, side) {
  const a = anchor.getBoundingClientRect(), p = panel.getBoundingClientRect(), m = 8, W = innerWidth, H = innerHeight, tip = side === 'tip';
  let x, y, at = side;
  if (side === 'right' || tip) {
    x = a.right + (tip ? 10 : 2);
    y = tip ? a.top + a.height / 2 - p.height / 2 : a.top - 5;
    if (x + p.width > W - m) {
      if (tip) at = 'bottom';
      else x = a.left - p.width - 2;
    }
  }
  if (at === 'bottom' || at === 'above') {
    const gap = tip ? 10 : 6, down = a.bottom + gap + p.height <= H - m, up = a.top - gap - p.height >= m;
    at = (at === 'bottom' ? down || !up : !up && down) ? 'bottom' : 'above';
    x = side === 'bottom' ? a.left : a.left + a.width / 2 - (tip ? 20 : p.width / 2);
    y = at === 'bottom' ? a.bottom + gap : a.top - gap - p.height;
  }
  x = clamp(x, m, Math.max(m, W - p.width - m));
  y = clamp(y, m, Math.max(m, H - p.height - m));
  Object.assign(panel.style, { left: x + 'px', top: y + 'px' });
  panel.dataset.at = at; // bubbles point at the anchor from this side
  panel.style.setProperty('--ax', clamp(a.left + a.width / 2 - x, 14, p.width - 14) + 'px');
  panel.style.setProperty('--ay', clamp(a.top + a.height / 2 - y, 14, p.height - 14) + 'px');
}

// openAt shows panel by anchor and keeps it there while the page scrolls. When it closes it leaves the page (a
// submenu stays inside its parent, so that one stays open), and the focus goes back to the anchor.
function openAt(anchor, panel, side = 'bottom', parent = document.body) {
  parent.append(panel);
  panel.showPopover();
  const go = e => e?.target instanceof Node && panel.contains(e.target) || place(anchor, panel, side);
  go();
  anchor.setAttribute('aria-expanded', 'true');
  addEventListener('scroll', go, true);
  addEventListener('resize', go);
  panel.addEventListener('toggle', function done(e) {
    if (e.newState !== 'closed') return;
    panel.removeEventListener('toggle', done);
    removeEventListener('scroll', go, true);
    removeEventListener('resize', go);
    anchor.setAttribute('aria-expanded', 'false');
    const f = document.activeElement;
    if (!f || f === document.body || panel.contains(f)) anchor.focus({ preventScroll: true });
    panel.remove();
  });
}

// toggler returns a click handler that opens make()'s panel by anchor, or closes it. The click that closed it by
// landing outside it (on the anchor) doesn't open it again.
function toggler(anchor, make, side) {
  let panel, shut = 0;
  return e => {
    if (panel?.matches(':popover-open')) return void panel.hidePopover();
    if (e?.detail !== 0 && performance.now() - shut < 300) return; // detail 0: from the keyboard
    const p = make();
    if (p !== panel) p.addEventListener('beforetoggle', e => e.newState === 'closed' && (shut = performance.now()));
    panel = p;
    openAt(anchor, panel, side);
    return panel;
  };
}

const firstItem = p => p.querySelector(':scope > .ui-mi:not(:disabled)');

// menuPanel builds a menu; top is the menu it's a submenu of.
function menuPanel(items, top) {
  const panel = pop('ui-menu');
  panel.setAttribute('role', 'menu');
  panel.tabIndex = -1;
  top ||= panel;
  let sub = null, hover = 0;
  const later = f => {
    clearTimeout(hover);
    hover = setTimeout(f, 120); // passing over items on the way to a submenu doesn't close it
  };
  const closeSub = () => sub?.matches(':popover-open') && sub.hidePopover();
  const openSub = (b, it, focus) => {
    clearTimeout(hover);
    if (sub?.from !== b || !sub.matches(':popover-open')) {
      closeSub();
      sub = menuPanel(it.items, top);
      sub.from = b;
      sub.addEventListener('pointerenter', () => clearTimeout(hover));
      openAt(b, sub, 'right', panel);
    }
    if (focus) firstItem(sub)?.focus();
  };
  for (const it of items || []) {
    if (it === '-') {
      panel.append(h('hr', { role: 'separator' }));
      continue;
    }
    const check = it.checked != null, more = !!it.items?.length;
    const b = h('button', {
      type: 'button', class: 'ui-mi' + (it.danger ? ' danger' : ''), tabindex: -1, disabled: it.disabled,
      role: check ? 'menuitemcheckbox' : 'menuitem', 'aria-checked': check ? String(!!it.checked) : null,
      'aria-haspopup': more ? 'menu' : null, 'aria-expanded': more ? 'false' : null,
    }, check ? h('span', { class: 'tick' }, it.checked && icon('check', 14)) : it.icon && icon(it.icon, 16), h('span', {}, it.label), more && icon('chevron-right', 14));
    b.addEventListener('pointerenter', () => {
      if (b.disabled) return;
      b.focus({ preventScroll: true });
      later(() => more ? openSub(b, it, false) : closeSub());
    });
    if (more) {
      b.addEventListener('click', () => openSub(b, it, true));
      b.addEventListener('keydown', e => e.key === 'ArrowRight' && (e.preventDefault(), openSub(b, it, true)));
    } else b.addEventListener('click', () => {
      if (check) it.checked = !it.checked;
      top.hidePopover();
      it.onclick?.(it.checked);
    });
    panel.append(b);
  }
  panel.addEventListener('keydown', e => {
    if (e.target.closest('.ui-menu') !== panel) return; // a submenu's
    const list = [...panel.querySelectorAll(':scope > .ui-mi:not(:disabled)')], n = list.length, i = list.indexOf(document.activeElement), k = e.key;
    if (k === 'ArrowDown' || k === 'ArrowUp' || k === 'Home' || k === 'End') {
      e.preventDefault();
      if (n) list[k === 'Home' ? 0 : k === 'End' ? n - 1 : i < 0 ? (k === 'ArrowUp' ? n - 1 : 0) : (i + (k === 'ArrowDown' ? 1 : -1) + n) % n].focus();
    } else if (k === 'ArrowLeft' && top !== panel) {
      e.preventDefault();
      panel.hidePopover();
    } else if (k === 'Tab') top.hidePopover();
  });
  return panel;
}

function menuOn(b, items) {
  b.setAttribute('aria-haspopup', 'menu');
  b.setAttribute('aria-expanded', 'false');
  const open = toggler(b, () => menuPanel(typeof items === 'function' ? items() : items));
  b.addEventListener('click', e => {
    const p = open(e);
    if (p) (e.detail ? p : firstItem(p))?.focus(); // from the keyboard (detail 0), straight to the first item
  });
  return b;
}

// menu is a button that opens a list of items: { label, icon, onclick, checked (true or false makes it a
// checkbox; onclick gets the new state), danger, disabled, items (a submenu) }, or '-' for a line between.
// items can be a function, called each time it opens. Without text it's a ⋯ button (give it a title).
export function menu(text, items, { icon: ic, kind, small, title } = {}) {
  const b = button(text, null, { icon: ic || (text ? null : 'more'), kind, small, title: title || (text ? null : 'More') });
  if (text) b.append(icon('chevron-down', 14));
  return menuOn(b, items);
}

// splitButton is a button for the usual action with an arrow beside it for the others, a menu of items like menu's.
export function splitButton(text, onclick, items, { kind, icon: ic, small, disabled } = {}) {
  const more = button('', null, { icon: 'chevron-down', title: 'More options', small, disabled });
  more.className = [kind, small && 'small', 'more'].filter(Boolean).join(' ');
  return h('div', { class: 'ui-split', role: 'group' }, button(text, onclick, { kind, icon: ic, small, disabled }), menuOn(more, items));
}

// tip is a small ? button that shows text in a bubble when clicked: an explanation to put by a field's label, or
// by anything else, like ui.field(['Every', ui.tip('How often it checks')], control).
export function tip(text, { label = 'More information' } = {}) {
  const b = h('button', { type: 'button', class: 'ui-tipbtn', 'aria-label': label, 'aria-expanded': 'false' }, icon('help', 15));
  if (typeof text === 'string') b.setAttribute('aria-description', text);
  const bubble = pop('ui-bubble', text), open = toggler(b, () => bubble, 'tip');
  b.addEventListener('click', e => {
    e.preventDefault();
    open(e);
  });
  return b;
}

let tipBox, tipWait;
// tooltip shows text above el while the mouse rests on it or it has keyboard focus, like what an icon button does.
// It returns el.
export function tooltip(el, text) {
  if (el.getAttribute('aria-label') !== text) el.setAttribute('aria-description', text);
  el.removeAttribute('title'); // this replaces it
  const hide = () => {
    clearTimeout(tipWait);
    if (tipBox?.owner === el && tipBox.matches(':popover-open')) tipBox.hidePopover();
  };
  const show = () => {
    clearTimeout(tipWait);
    tipWait = setTimeout(() => {
      if (!el.isConnected) return;
      tipBox ||= h('div', { class: 'ui-tooltip', popover: 'manual', role: 'tooltip' });
      if (!tipBox.isConnected) document.body.append(tipBox);
      tipBox.textContent = text;
      tipBox.owner = el;
      if (!tipBox.matches(':popover-open')) tipBox.showPopover();
      place(el, tipBox, 'above');
    }, 400);
  };
  el.addEventListener('pointerenter', e => e.pointerType === 'mouse' && show());
  el.addEventListener('focus', () => el.matches(':focus-visible') && show());
  for (const ev of ['pointerleave', 'pointerdown', 'blur']) el.addEventListener(ev, hide);
  el.addEventListener('keydown', e => e.key === 'Escape' && hide());
  return el;
}

// pickerField is a field showing a value that opens content (a calendar, wheels…) in a floating panel.
function pickerField(text, ic, label, content) {
  const words = h('span', {}, text);
  const b = h('button', { type: 'button', class: 'ui-pick', 'aria-haspopup': 'dialog', 'aria-expanded': 'false' },
    icon(ic, 16), h('span', { class: 'ui-sr' }, label + ': '), words, icon('chevron-down', 14));
  const panel = pop('ui-popcard', content);
  b.addEventListener('click', toggler(b, () => panel));
  b.show = t => (words.textContent = t);
  b.close = () => panel.matches(':popover-open') && panel.hidePopover();
  return b;
}

// ---- tabs

// tabs shows one page at a time under a row of tabs: pages are { label, icon, content, value }, where content is an
// element or a function that builds it the first time its tab opens. Everything outside the tabs stays as it is, so
// a widget keeps what every page shares (a status line, a toolbar) outside: ui.col(status, ui.tabs(pages)).
// value is the page shown first (value, or else label); onchange gets it when another tab is picked.
export function tabs(pages, { value, onchange, label } = {}) {
  const bar = h('div', { class: 'tabbar', role: 'tablist', 'aria-label': label }), body = h('div', { class: 'panels' });
  const all = pages.map(p => {
    const id = 'ui' + ++uid;
    const tab = h('button', { type: 'button', role: 'tab', id: id + 't', 'aria-controls': id, 'aria-selected': 'false', tabindex: -1 }, p.icon && icon(p.icon, 14), p.label);
    const panel = h('div', { role: 'tabpanel', id, 'aria-labelledby': id + 't', hidden: true });
    bar.append(tab);
    body.append(panel);
    return { v: p.value ?? p.label, tab, panel, p, built: false };
  });
  let cur;
  const show = (v, fire) => {
    const t = all.find(x => same(x.v, v)) || all[0];
    if (!t) return;
    for (const x of all) {
      x.tab.setAttribute('aria-selected', x === t);
      x.tab.tabIndex = x === t ? 0 : -1;
      x.panel.hidden = x !== t;
    }
    if (!t.built) {
      const c = typeof t.p.content === 'function' ? t.p.content() : t.p.content;
      if (c != null) t.panel.append(c);
      t.built = true;
    }
    const changed = cur !== t;
    cur = t;
    if (fire && changed) onchange?.(t.v);
  };
  all.forEach(x => x.tab.addEventListener('click', () => show(x.v, true)));
  bar.addEventListener('keydown', e => {
    const j = stepKey(all.indexOf(cur), e.key, all.length);
    if (j == null) return;
    e.preventDefault();
    show(all[j].v, true);
    all[j].tab.focus();
  });
  show(value ?? all[0]?.v, false);
  return wire(h('div', { class: 'ui-tabs' }, bar, body), () => cur?.v, v => show(v, false));
}

// ---- pickers

const pad2 = n => String(n).padStart(2, '0');
const isoDay = d => `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
const dayOf = s => new Date(s + 'T00:00');
const addDays = (s, n) => {
  const d = dayOf(s);
  d.setDate(d.getDate() + n);
  return isoDay(d);
};
const addMonths = (s, n) => {
  const d = dayOf(s), day = d.getDate();
  d.setDate(1);
  d.setMonth(d.getMonth() + n);
  d.setDate(Math.min(day, new Date(d.getFullYear(), d.getMonth() + 1, 0).getDate()));
  return isoDay(d);
};

// wheel picks one of the options by scrolling them through a window, like a phone's picker, and calls back once
// it settles. options are like radios'; rows is how many show (odd). The arrow keys, Page Up/Down, Home and End
// turn it too.
export function wheel(options, value, onchange, { label, rows = 5 } = {}) {
  const list = choices(options), IH = 32; // px per row
  let idx = Math.max(0, list.findIndex(([v]) => same(v, value))), settle, ticking = false;
  const items = list.map(([, t], i) => h('div', { class: 'item', onclick: () => go(i, true, true) }, t));
  const track = h('div', { class: 'track', style: `height: ${rows * IH}px; padding: ${(rows - 1) / 2 * IH}px 0` }, items);
  const el = h('div', { class: 'ui-wheel', role: 'spinbutton', tabindex: 0, 'aria-label': label, 'aria-valuemin': 0, 'aria-valuemax': list.length - 1 }, track);
  const paint = () => {
    ticking = false;
    const c = track.scrollTop / IH;
    items.forEach((it, i) => {
      const d = i - c;
      it.style.opacity = 1 - Math.min(Math.abs(d), 3) * 0.28;
      it.style.transform = `rotateX(${clamp(-d * 22, -75, 75)}deg)`;
    });
  };
  const aria = () => {
    el.setAttribute('aria-valuenow', idx);
    el.setAttribute('aria-valuetext', list[idx]?.[1] ?? '');
  };
  const go = (i, fire, smooth) => {
    i = clamp(i, 0, list.length - 1);
    const changed = i !== idx;
    idx = i;
    aria();
    track.scrollTo({ top: i * IH, behavior: smooth ? 'smooth' : 'instant' });
    if (fire && changed) onchange?.(list[i][0]);
  };
  track.addEventListener('scroll', () => {
    if (!ticking) {
      ticking = true;
      requestAnimationFrame(paint);
    }
    clearTimeout(settle);
    settle = setTimeout(() => {
      const i = clamp(Math.round(track.scrollTop / IH), 0, list.length - 1);
      if (i === idx) return;
      idx = i;
      aria();
      onchange?.(list[i][0]);
    }, 150);
  });
  el.addEventListener('keydown', e => {
    const n = { ArrowUp: idx - 1, ArrowDown: idx + 1, PageUp: idx - 5, PageDown: idx + 5, Home: 0, End: list.length - 1 }[e.key];
    if (n == null) return;
    e.preventDefault();
    go(n, true, true);
  });
  // it can only scroll once it's on screen, like in a panel that just opened
  new ResizeObserver(() => {
    if (!track.clientHeight) return;
    track.scrollTop = idx * IH;
    paint();
  }).observe(track);
  aria();
  return wire(el, () => list[idx]?.[0], v => go(list.findIndex(([x]) => same(x, v)), false, false));
}

// timePicker picks a time of day as HH:MM (HH:MM:SS with seconds: true) on wheels: a field that opens them, or the
// wheels themselves with inline: true. step is the minutes between choices.
export function timePicker(value, onchange, { step = 1, seconds, label = 'Time', inline } = {}) {
  let hh, mm, ss, field;
  const read = v => {
    [hh = 0, mm = 0, ss = 0] = String(v || '00:00').split(':').map(n => +n || 0);
    mm -= mm % step;
  };
  read(value);
  const val = () => [hh, mm, ...(seconds ? [ss] : [])].map(pad2).join(':');
  const nums = (n, by = 1) => Array.from({ length: Math.ceil(n / by) }, (_, i) => [i * by, pad2(i * by)]);
  const fire = () => {
    field?.show(val());
    onchange?.(val());
  };
  const wh = wheel(nums(24), hh, v => (hh = v, fire()), { label: 'Hours' });
  const wm = wheel(nums(60, step), mm, v => (mm = v, fire()), { label: 'Minutes' });
  const ws = seconds && wheel(nums(60), ss, v => (ss = v, fire()), { label: 'Seconds' });
  const body = h('div', { class: 'ui-wheels', role: 'group', 'aria-label': label }, wh, h('span', {}, ':'), wm, ws && [h('span', {}, ':'), ws]);
  const set = v => {
    read(v);
    wh.set(hh);
    wm.set(mm);
    ws?.set(ss);
    field?.show(val());
  };
  if (!inline) field = pickerField(val(), 'clock', label, body);
  return wire(field || body, val, set);
}

// dateWheels picks a day on day, month and year wheels.
function dateWheels(value, onchange, { min, max } = {}) {
  const now = new Date();
  let [y, m, d] = (value || isoDay(now)).split('-').map(Number);
  const y0 = min ? +min.slice(0, 4) : now.getFullYear() - 100, y1 = max ? +max.slice(0, 4) : now.getFullYear() + 20;
  const val = () => `${y}-${pad2(m)}-${pad2(d)}`;
  const show = () => {
    wd.set(d);
    wm.set(m);
    wy.set(y);
  };
  const changed = () => {
    d = Math.min(d, new Date(y, m, 0).getDate()); // 31 February is 28 or 29
    const v = min && val() < min ? min : max && val() > max ? max : val();
    [y, m, d] = v.split('-').map(Number);
    show();
    onchange?.(val());
  };
  const wd = wheel(Array.from({ length: 31 }, (_, i) => i + 1), d, v => (d = v, changed()), { label: 'Day' });
  const wm = wheel(Array.from({ length: 12 }, (_, i) => [i + 1, new Date(2000, i, 1).toLocaleDateString(undefined, { month: 'short' })]), m, v => (m = v, changed()), { label: 'Month' });
  const wy = wheel(Array.from({ length: y1 - y0 + 1 }, (_, i) => y0 + i), y, v => (y = v, changed()), { label: 'Year' });
  return wire(h('div', { class: 'ui-wheels', role: 'group', 'aria-label': 'Date' }, wd, wm, wy), val, v => {
    [y, m, d] = (v || isoDay(now)).split('-').map(Number);
    show();
  });
}

// calendar is a month to pick a day from, as YYYY-MM-DD. Its title switches to the year's months; the arrow keys
// move by day and week, Page Up/Down by month (with Shift, by year). min and max limit it. marks puts a dot under
// days: a list of days, or { 'YYYY-MM-DD': tone }; mark(marks) changes them.
export function calendar(value, onchange, { min, max, weekStart = 1, marks } = {}) {
  let sel = value || '', focus = sel || isoDay(new Date()), months = false, dots = new Map();
  const title = h('button', { type: 'button', class: 'title', 'aria-live': 'polite' });
  const back = button('', () => turn(-1), { icon: 'chevron-left', title: 'Earlier' }), fwd = button('', () => turn(1), { icon: 'chevron-right', title: 'Later' });
  const grid = h('div', { class: 'days' });
  const el = h('div', { class: 'ui-cal' }, h('div', { class: 'head' }, title, back, fwd), grid);
  const ok = d => (!min || d >= min) && (!max || d <= max);
  const turn = n => {
    focus = addMonths(focus, months ? 12 * n : n);
    draw();
  };
  const name = (b, t) => {
    b.title = t;
    b.setAttribute('aria-label', t);
  };
  const draw = () => {
    const f = dayOf(focus), Y = f.getFullYear(), M = f.getMonth();
    name(back, months ? 'Previous year' : 'Previous month');
    name(fwd, months ? 'Next year' : 'Next month');
    grid.className = months ? 'months' : 'days';
    grid.setAttribute('role', months ? 'group' : 'grid');
    if (months) {
      title.textContent = Y;
      return grid.replaceChildren(...Array.from({ length: 12 }, (_, m) => h('button', {
        type: 'button', class: 'month', 'aria-selected': sel.slice(0, 7) === `${Y}-${pad2(m + 1)}` ? 'true' : 'false',
        onclick: () => {
          focus = addMonths(focus, m - M);
          months = false;
          draw();
          grid.querySelector('[tabindex="0"]')?.focus();
        },
      }, new Date(Y, m, 1).toLocaleDateString(undefined, { month: 'short' }))));
    }
    title.textContent = f.toLocaleDateString(undefined, { month: 'long', year: 'numeric' });
    const start = new Date(Y, M, 1 - (new Date(Y, M, 1).getDay() - weekStart + 7) % 7), today = isoDay(new Date());
    const head = h('div', { role: 'row' }, Array.from({ length: 7 }, (_, i) => {
      const wd = new Date(2024, 0, 7 + (weekStart + i) % 7); // 7 January 2024 was a Sunday
      return h('abbr', { role: 'columnheader', title: wd.toLocaleDateString(undefined, { weekday: 'long' }) }, wd.toLocaleDateString(undefined, { weekday: 'narrow' }));
    }));
    grid.replaceChildren(head, ...Array.from({ length: 6 }, (_, w) => h('div', { role: 'row' }, Array.from({ length: 7 }, (_, i) => {
      const d = new Date(start);
      d.setDate(start.getDate() + w * 7 + i);
      const s = isoDay(d), mark = dots.get(s);
      return h('button', {
        type: 'button', role: 'gridcell', class: 'day' + (d.getMonth() !== M ? ' out' : ''), tabindex: s === focus ? 0 : -1, 'data-d': s,
        'aria-selected': s === sel ? 'true' : 'false', 'aria-current': s === today ? 'date' : null, 'aria-disabled': ok(s) ? null : 'true',
        'aria-label': d.toLocaleDateString(undefined, { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' }),
      }, String(d.getDate()), mark && h('i', { 'data-tone': mark === true ? null : mark }));
    }))));
  };
  title.addEventListener('click', () => {
    months = !months;
    draw();
  });
  grid.addEventListener('click', e => {
    const d = e.target.closest('.day')?.dataset.d;
    if (!d || !ok(d)) return;
    sel = focus = d;
    draw();
    grid.querySelector(`[data-d="${d}"]`)?.focus();
    onchange?.(d);
  });
  grid.addEventListener('keydown', e => {
    if (months) return;
    const k = e.key, wd = (dayOf(focus).getDay() - weekStart + 7) % 7;
    const n = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -7, ArrowDown: 7, Home: -wd, End: 6 - wd }[k];
    let d;
    if (n != null) d = addDays(focus, n);
    else if (k === 'PageUp' || k === 'PageDown') d = addMonths(focus, (k === 'PageUp' ? -1 : 1) * (e.shiftKey ? 12 : 1));
    else return;
    e.preventDefault();
    focus = d;
    draw();
    grid.querySelector(`[data-d="${d}"]`)?.focus();
  });
  el.mark = m => {
    dots = new Map(Array.isArray(m) ? m.map(d => [d, true]) : Object.entries(m || {}));
    draw();
    return el;
  };
  el.mark(marks);
  return wire(el, () => sel || null, v => {
    sel = v || '';
    if (sel) focus = sel;
    months = false;
    draw();
  });
}

// datePicker picks a day as YYYY-MM-DD: a field that opens a calendar (or day, month and year wheels with
// wheel: true), or the calendar or wheels themselves with inline: true. min and max limit it.
export function datePicker(value, onchange, { min, max, wheel: wheels, inline, label = 'Date', weekStart = 1 } = {}) {
  if (inline) return wheels ? dateWheels(value, onchange, { min, max }) : calendar(value, onchange, { min, max, weekStart });
  let cur = value || '';
  const nice = d => d ? dayOf(d).toLocaleDateString(undefined, { day: 'numeric', month: 'short', year: 'numeric' }) : 'Pick a day';
  const picked = close => d => {
    cur = d;
    field.show(nice(d));
    if (close) field.close();
    onchange?.(d);
  };
  const body = wheels ? dateWheels(cur, picked(false), { min, max }) : calendar(cur, picked(true), { min, max, weekStart });
  const field = pickerField(nice(cur), 'calendar', label, body);
  return wire(field, () => cur || null, v => {
    cur = v || '';
    field.show(nice(cur));
    body.set(cur);
  });
}

// ---- showing things

// carousel shows items one at a time, moved by swiping, its arrows and dots, or the arrow keys. peek (default on)
// shows a bit of the ones beside; auto moves on every that many milliseconds, pausing while it's pointed at or
// focused. set(items) replaces them; go(i) shows one; onchange gets the index shown.
export function carousel(items, { label = 'Slides', peek = true, auto, onchange } = {}) {
  const track = h('div', { class: 'track' }), dots = h('div', { class: 'dots' });
  const still = () => matchMedia('(prefers-reduced-motion: reduce)').matches;
  let slides = [], idx = 0, ticking = false, seen = false;
  const go = (i, smooth = true) => {
    const n = slides.length;
    if (!n) return;
    const s = slides[(i % n + n) % n];
    track.scrollTo({ left: s.offsetLeft - (track.clientWidth - s.offsetWidth) / 2, behavior: smooth && !still() ? 'smooth' : 'instant' });
  };
  const paint = () => {
    ticking = false;
    const mid = track.scrollLeft + track.clientWidth / 2;
    let best = 0, bd = Infinity;
    slides.forEach((s, i) => {
      const d = (s.offsetLeft + s.offsetWidth / 2 - mid) / (s.offsetWidth || 1), a = Math.min(Math.abs(d), 1.5);
      if (Math.abs(d) < bd) [best, bd] = [i, Math.abs(d)];
      if (peek) {
        s.style.scale = 1 - a * 0.1;
        s.style.opacity = 1 - a * 0.45;
      }
    });
    [...dots.children].forEach((b, i) => b.setAttribute('aria-current', i === best));
    if (best !== idx) onchange?.(idx = best);
  };
  track.addEventListener('scroll', () => {
    if (ticking) return;
    ticking = true;
    requestAnimationFrame(paint);
  });
  const slideOf = t => slides.findIndex(s => s.contains(t));
  track.addEventListener('click', e => { // a click on one beside brings it to the middle
    const i = slideOf(e.target);
    if (i < 0 || i === idx) return;
    e.preventDefault();
    e.stopPropagation();
    go(i);
  }, true);
  track.addEventListener('focusin', e => {
    const i = slideOf(e.target);
    if (i >= 0 && i !== idx) go(i);
  });
  const stage = h('div', { class: 'stage' }, track,
    button('', () => go(idx - 1), { icon: 'chevron-left', title: 'Previous' }), button('', () => go(idx + 1), { icon: 'chevron-right', title: 'Next' }));
  const el = h('section', { class: 'ui-carousel' + (peek ? ' peek' : ''), 'aria-roledescription': 'carousel', 'aria-label': label }, stage, dots);
  el.addEventListener('keydown', e => {
    const d = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
    if (!d || e.target.closest('input, textarea, select, [role=slider]')) return;
    e.preventDefault();
    go(idx + d);
  });
  el.set = list => {
    list ||= [];
    slides = list.map((c, i) => h('div', { class: 'slide', role: 'group', 'aria-roledescription': 'slide', 'aria-label': `${i + 1} of ${list.length}` }, c));
    track.replaceChildren(...slides);
    dots.replaceChildren(...slides.map((_, i) => h('button', { type: 'button', 'aria-label': `Slide ${i + 1}`, onclick: () => go(i) })));
    stage.classList.toggle('one', slides.length < 2);
    dots.hidden = slides.length < 2;
    idx = 0;
    requestAnimationFrame(() => {
      go(0, false);
      paint();
    });
    return el;
  };
  el.go = i => go(i);
  new ResizeObserver(() => go(idx, false)).observe(track);
  if (auto > 0) {
    const t = setInterval(() => {
      if (!el.isConnected) return void (seen && clearInterval(t));
      seen = true;
      if (!el.matches(':hover, :focus-within') && !still()) go(idx + 1);
    }, auto);
  }
  return el.set(items);
}

const bytes = n => {
  let i = 0;
  for (; n >= 1024 && i < 4; i++) n /= 1024;
  return format(n, { unit: ['B', 'KB', 'MB', 'GB', 'TB'][i], digits: i && n < 100 ? 1 : 0 });
};

// upload takes files, picked or dropped on it: a drop area, or a button with compact: true. onfiles gets a list of
// File objects; while the promise it returns runs it shows it's busy, then whether it worked. accept limits the
// kinds the file picker shows, like 'image/*' or '.json,.yaml'.
export function upload(onfiles, { accept, multiple, label = 'Choose a file', hint, compact } = {}) {
  const pick = h('input', { type: 'file', accept, multiple, hidden: true, onchange: () => take(pick.files) });
  const files = h('ul', { class: 'ui-files' });
  const el = compact
    ? h('div', { class: 'ui-row ui-upload' }, button(label, () => pick.click(), { icon: 'upload' }), files, pick)
    : h('div', { class: 'ui-drop' }, icon('upload', 22),
      h('span', {}, h('button', { type: 'button', class: 'link', onclick: () => pick.click() }, label), ' or drop it here'), hint && h('small', {}, hint), files, pick);
  let busy = false;
  // shortcut: dropped files aren't checked against accept; onfiles checks them where it matters
  const take = async list => {
    list = [...list || []].slice(0, multiple ? Infinity : 1);
    if (!list.length || busy) return;
    const rows = list.map(f => h('li', {}, icon('file', 14), h('span', {}, f.name), h('small', {}, bytes(f.size))));
    files.replaceChildren(...rows);
    pick.value = '';
    const r = onfiles?.(list);
    if (typeof r?.then !== 'function') return;
    busy = true;
    el.classList.add('busy');
    rows.forEach(li => li.firstChild.replaceWith(spinner('Uploading', { size: 14 })));
    try {
      await r;
      rows.forEach(li => (li.firstChild.replaceWith(icon('check-circle', 14)), li.dataset.tone = 'good'));
    } catch (e) {
      rows.forEach(li => (li.firstChild.replaceWith(icon('x-circle', 14)), li.dataset.tone = 'bad'));
      files.append(h('li', { 'data-tone': 'bad' }, e?.message || 'It didn’t work'));
    } finally {
      busy = false;
      el.classList.remove('busy');
    }
  };
  el.addEventListener('dragover', e => {
    e.preventDefault();
    el.classList.add('over');
  });
  el.addEventListener('dragleave', e => el.contains(e.relatedTarget) || el.classList.remove('over'));
  el.addEventListener('drop', e => {
    e.preventDefault();
    el.classList.remove('over');
    take(e.dataTransfer.files);
  });
  return el;
}

// download is a button that saves data as a file: text, a Blob, an object (saved as JSON), a URL, or a function
// returning one (or a promise of one), called when it's clicked.
export function download(text, data, { filename = 'download.txt', type = 'text/plain', kind, small, icon: ic = 'download' } = {}) {
  return button(text, async () => {
    const d = typeof data === 'function' ? await data() : data;
    const a = h('a', { download: filename, hidden: true });
    if (d instanceof URL) a.href = d.href;
    else {
      a.href = URL.createObjectURL(d instanceof Blob ? d : new Blob([typeof d === 'string' ? d : JSON.stringify(d, null, 2)], { type }));
      setTimeout(() => URL.revokeObjectURL(a.href), 10000);
    }
    document.body.append(a);
    a.click();
    a.remove();
  }, { icon: ic, kind, small });
}

// image shows a picture from a URL, filling its frame (fit 'cover') or whole ('contain'). ratio like '4 / 3' or a
// height in pixels sizes the frame (default 16 / 9). refresh reloads it every that many seconds, like a camera's
// snapshot, without flicker; zoom (default on) opens it large when clicked. set(src) changes it.
export function image(src, { alt = '', fit = 'cover', ratio, height, caption, refresh, zoom = true } = {}) {
  const img = h('img', { alt, decoding: 'async', style: `object-fit: ${fit}` }), state = h('div', { class: 'state' });
  const frame = h(zoom ? 'button' : 'div', { type: zoom ? 'button' : null, class: 'frame', 'aria-label': zoom ? `Show ${alt || 'the image'} larger` : null,
    style: height ? `height: ${height}px` : `aspect-ratio: ${ratio || '16 / 9'}` }, img, state);
  const el = h('figure', { class: 'ui-image' }, frame, caption && h('figcaption', {}, caption));
  let url = '', seen = false;
  const load = quiet => {
    if (!url) {
      img.removeAttribute('src');
      return state.replaceChildren(icon('image', 20), h('span', {}, 'No image'));
    }
    if (!quiet) state.replaceChildren(spinner('Loading the image'));
    const u = quiet && !/^(data|blob):/.test(url) ? url + (url.includes('?') ? '&' : '?') + '_=' + Date.now() : url; // a fresh copy
    const next = new Image();
    next.onload = () => {
      img.src = u;
      state.replaceChildren();
    };
    next.onerror = () => quiet || state.replaceChildren(icon('image', 20), h('span', {}, 'Couldn’t load the image'));
    next.src = u;
  };
  if (zoom) frame.addEventListener('click', () => {
    if (!img.src) return;
    const d = h('dialog', { class: 'ui-zoom', onclose: () => d.remove(), onclick: () => d.close() }, h('img', { src: img.src, alt }));
    document.body.append(d);
    d.showModal();
  });
  if (refresh > 0) {
    const t = setInterval(() => {
      if (!el.isConnected) return void (seen && clearInterval(t));
      seen = true;
      load(true);
    }, refresh * 1000);
  }
  el.set = s => {
    url = s || '';
    load(false);
    return el;
  };
  return el.set(src);
}

// list shows items as rows: text, or { label, sub, icon, tone (a status dot instead of the icon), value (text or an
// element at the end), onclick }. onclick for the whole list gets the item clicked. set(items) updates it.
export function list(items, { empty: none = 'Nothing yet', onclick } = {}) {
  const el = h('ul', { class: 'ui-list' });
  el.set = all => {
    all ||= [];
    el.replaceChildren(...(all.length ? all.map(it => {
      const o = isOpts(it) ? it : { label: it };
      const click = o.onclick || onclick && (() => onclick(it));
      const lead = 'tone' in o ? indicator(o.tone) : o.icon ? icon(o.icon, 16) : null;
      const kids = [lead && h('span', { class: 'lead' }, lead), h('span', { class: 'txt' }, h('span', {}, o.label), o.sub && h('small', {}, o.sub)),
        o.value != null && h('span', { class: 'val' }, o.value instanceof Node ? o.value : String(o.value)), click && icon('chevron-right', 14)];
      return h('li', {}, click ? h('button', { type: 'button', class: 'row', onclick: click }, kids) : h('div', { class: 'row' }, kids));
    }) : [h('li', { class: 'none' }, none)]));
    return el;
  };
  return el.set(items);
}

// steps shows how far a process has got: the steps done, the one running and the ones to come, like Download →
// Verify → Install. Steps are text or { label, sub }; current is the running one's index (the number of steps once
// all are done); failed: true marks it failed. It stacks the steps when it's narrow. set(current, { failed, steps })
// updates it.
export function steps(list, current = 0, { failed, label = 'Progress' } = {}) {
  const ol = h('ol', { 'aria-label': label }), el = h('div', { class: 'ui-steps' }, ol);
  const said = { done: 'done', current: 'in progress', failed: 'failed', todo: 'not started' };
  el.set = (c, o = {}) => {
    if (o.steps) list = o.steps;
    ol.replaceChildren(...list.map((s, i) => {
      const st = i < c ? 'done' : i > c ? 'todo' : o.failed ? 'failed' : 'current', x = isOpts(s) ? s : { label: s };
      return h('li', { 'data-state': st, 'aria-current': i === c ? 'step' : null },
        h('span', { class: 'mark', 'aria-hidden': 'true' }, st === 'done' ? icon('check', 14) : st === 'failed' ? icon('x', 14) : String(i + 1)),
        h('span', { class: 'txt' }, h('b', {}, x.label), x.sub && h('small', {}, x.sub), h('span', { class: 'ui-sr' }, ', ' + said[st])));
    }));
    return el;
  };
  return el.set(current, { failed });
}

// ---- messages

const TONE_ICON = { good: 'check-circle', warn: 'alert', bad: 'x-circle' };
let toasts;

// toast shows a short message at the bottom of the page for a few seconds (longer with tone 'bad'), above
// everything, dialogs too: what just happened, or a problem. action is { label, onclick }, a button on it; timeout
// 0 keeps it until it's closed. It returns the toast; close() takes it away.
export function toast(text, { tone, icon: ic, timeout, action } = {}) {
  toasts ||= h('div', { class: 'ui-toasts', popover: 'manual', 'aria-live': 'polite' });
  const close = () => {
    t.classList.add('out');
    setTimeout(() => {
      t.remove();
      if (!toasts.children.length && toasts.matches(':popover-open')) toasts.hidePopover();
    }, 200);
  };
  const t = h('div', { class: 'ui-toast', 'data-tone': tone || null, role: tone === 'bad' ? 'alert' : null },
    icon(ic || TONE_ICON[tone] || 'info', 16), h('span', {}, text),
    action && h('button', { type: 'button', class: 'small soft', onclick: () => (close(), action.onclick?.()) }, action.label),
    h('button', { type: 'button', class: 'icon small', 'aria-label': 'Close', onclick: close }, icon('x', 14)));
  t.close = close;
  if (!toasts.isConnected) document.body.append(toasts);
  toasts.append(t);
  while (toasts.children.length > 4) toasts.firstChild.remove();
  if (toasts.matches(':popover-open') && document.querySelector('dialog:modal')) toasts.hidePopover(); // to show it again, above the dialog
  if (!toasts.matches(':popover-open')) toasts.showPopover();
  const ms = timeout ?? (tone === 'bad' ? 8000 : 4000);
  if (ms > 0) {
    let timer = setTimeout(close, ms);
    t.addEventListener('pointerenter', () => clearTimeout(timer));
    t.addEventListener('pointerleave', () => (timer = setTimeout(close, 2500)));
  }
  return t;
}

// alert is a box with a message in a tone (warn unless set) to put at the top of a widget or a page: a problem, or
// something to know. title is a bold first line, actions are buttons on it, and onclose adds a close button.
// set(text, tone) changes it.
export function alert(text, { tone = 'warn', title, icon: ic, actions: acts, onclose } = {}) {
  const sym = h('span', { class: 'sym' }), words = h('span');
  const el = h('div', { class: 'ui-alert' }, sym, h('div', { class: 'txt' }, title && h('b', {}, title), words), acts && h('div', { class: 'acts' }, acts),
    onclose && button('', () => (el.remove(), onclose()), { icon: 'x', title: 'Close', small: true }));
  el.set = (t, tn = tone) => {
    words.textContent = t ?? '';
    el.dataset.tone = tn;
    el.setAttribute('role', tn === 'bad' ? 'alert' : 'status');
    sym.replaceChildren(icon(ic || TONE_ICON[tn] || 'info', 18));
    return el;
  };
  return el.set(text);
}

// browser shows a web page inside the widget, with its address and buttons to reload it and open it in a tab. Many
// sites refuse to be shown inside other pages; devices on your network (a router, a camera, Grafana) usually don't.
// Only http and https addresses open. set(url) goes to another page.
export function browser(url, { title = 'Web page', height = 320 } = {}) {
  const frame = h('iframe', { title, loading: 'lazy', referrerPolicy: 'no-referrer', sandbox: 'allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox' });
  const addr = h('span', { class: 'addr' }), none = h('div', { class: 'ui-empty' }, icon('external', 20), h('span', {}, 'No page'));
  const open = h('a', { class: 'btn', target: '_blank', rel: 'noopener noreferrer', title: 'Open in a new tab', 'aria-label': 'Open in a new tab' }, icon('external', 14));
  const el = h('div', { class: 'ui-browser' },
    h('div', { class: 'bar' }, button('', () => frame.src && (frame.src = frame.src), { icon: 'refresh', title: 'Reload', small: true }), addr, open),
    h('div', { class: 'view', style: `height: ${height}px` }, frame, none));
  el.set = u => {
    let x = null;
    try {
      x = u ? new URL(u, location.href) : null;
    } catch {
      // not an address
    }
    if (!/^https?:$/.test(x?.protocol)) x = null; // never javascript: and the like
    frame.hidden = open.hidden = !x;
    none.hidden = !!x;
    addr.textContent = x ? x.host + (x.pathname === '/' ? '' : x.pathname) : '';
    if (x) frame.src = open.href = x.href;
    else frame.removeAttribute('src');
    return el;
  };
  return el.set(url);
}
