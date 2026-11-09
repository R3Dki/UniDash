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
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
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
// choices turns ['a', 'b'], [['a', 'A'], ['b', 'B']] or [{ value, label }] into [value, text] pairs.
const choices = list => (list || []).map(o => Array.isArray(o) ? o : isOpts(o) ? [o.value, o.label ?? o.value] : [o, o]);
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

// radios lets one of the options be picked; options are values, [value, text] pairs or { value, label }.
// inline: false stacks them. segmented is the same as one bar of buttons.
export function radios(options, value, onchange, { label, inline = true, kind } = {}) {
  const name = 'ui' + ++uid, seg = kind === 'segmented', inputs = [];
  const el = h('div', { class: seg ? 'seg' : 'ui-radios' + (inline ? ' inline' : ''), role: 'radiogroup', 'aria-label': label },
    choices(options).map(([v, t]) => {
      const i = h('input', { type: 'radio', name, value: v, checked: same(v, value), onchange: () => onchange?.(v) });
      inputs.push([i, v]);
      return h('label', { class: seg ? null : 'check' }, i, seg ? h('span', {}, t) : t);
    }));
  return wire(el, () => inputs.find(([i]) => i.checked)?.[1], v => inputs.forEach(([i, x]) => (i.checked = same(x, v))));
}
export const segmented = (options, value, onchange, o = {}) => radios(options, value, onchange, { ...o, kind: 'segmented' });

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
// right-aligned. set(rows) updates it.
export function table(cols, rows, { empty: none = 'Nothing yet' } = {}) {
  const c = cols.map(x => typeof x === 'string' ? { key: x } : x);
  const heads = c.map(x => h('th', { scope: 'col' }, x.label ?? x.key));
  const body = h('tbody');
  const el = h('table', { class: 'ui-table' }, h('thead', {}, h('tr', {}, heads)), body);
  el.set = list => {
    list ||= [];
    const cell = (r, i) => Array.isArray(r) ? r[i] : r[c[i].key];
    const num = c.map((x, i) => x.align === 'right' || x.align !== 'left' && list.some(r => typeof cell(r, i) === 'number'));
    heads.forEach((th, i) => th.classList.toggle('num', num[i]));
    body.replaceChildren(...(list.length ? list.map(r => h('tr', {}, c.map((x, i) => {
      const v = cell(r, i);
      return h('td', { class: num[i] ? 'num' : null }, x.format ? x.format(v, r) : num[i] ? format(v, x) : v ?? '');
    }))) : [h('tr', {}, h('td', { colSpan: c.length, class: 'none' }, none))]));
    return el;
  };
  return el.set(rows);
}

// spinner shows something is loading; empty is a placeholder for no data.
export const spinner = (label = 'Loading') => h('span', { class: 'ui-spin', role: 'status', 'aria-label': label });
export const empty = (text, ic = 'info') => h('div', { class: 'ui-empty' }, icon(ic, 20), h('span', {}, text));
