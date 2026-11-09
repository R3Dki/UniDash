// UniDash web UI: the dashboard list, live widgets, the menu, edit mode and settings.
// Widgets are custom elements from each module's widget.js; they can import h, addStyle and icon from here.
// Plain buttons, inputs, selects, checkboxes and radios, and the classes switch, seg, badge and meter, are styled
// from the dashboard's theme by style.css, so widgets that use them follow the user's style.

const main = document.getElementById('main');
const bar = document.getElementById('bar');
const bgfx = document.getElementById('bgfx');
let me = {}; // GET /api/me: { user, admin, edit, create, noLogin, autoLogin }
let cur = null; // the open dashboard: { d, grid, es, editing }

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

const ICONS = {
  menu: '<path d="M4 6h16M4 12h16M4 18h16"/>',
  x: '<path d="M18 6 6 18M6 6l12 12"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  pencil: '<path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/>',
  grid: '<rect x="3" y="3" width="7" height="7" rx="1"/><rect x="14" y="3" width="7" height="7" rx="1"/><rect x="3" y="14" width="7" height="7" rx="1"/><rect x="14" y="14" width="7" height="7" rx="1"/>',
  grip: '<circle cx="9" cy="6" r="1"/><circle cx="15" cy="6" r="1"/><circle cx="9" cy="12" r="1"/><circle cx="15" cy="12" r="1"/><circle cx="9" cy="18" r="1"/><circle cx="15" cy="18" r="1"/>',
  refresh: '<path d="M21 12a9 9 0 1 1-3-6.7L21 8"/><path d="M21 3v5h-5"/>',
  resize: '<path d="M21 11v10H11"/>',
  search: '<circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/>',
  sliders: '<path d="M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6"/>',
  server: '<rect x="3" y="3" width="18" height="8" rx="2"/><rect x="3" y="13" width="18" height="8" rx="2"/><path d="M7 7h.01M7 17h.01"/>',
  logout: '<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9"/>',
  login: '<path d="M15 3h4a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2h-4M10 17l5-5-5-5M15 12H3"/>',
};

// icon('pencil', 14) is one of the UI's line icons, drawn in the current text color.
export function icon(name, size = 16) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  for (const [k, v] of Object.entries({ viewBox: '0 0 24 24', width: size, height: size, class: 'ic', 'aria-hidden': 'true' })) s.setAttribute(k, v);
  s.innerHTML = ICONS[name] || '';
  return s;
}

// fill colors a range input's track up to its value (style.css reads --p). Inputs get it as they move.
export function fill(r) {
  const min = +r.min || 0, max = r.max === '' ? 100 : +r.max;
  r.style.setProperty('--p', ((r.value - min) / (max - min || 1)) * 100 + '%');
}
addEventListener('input', e => e.target.type === 'range' && fill(e.target), true);

export async function api(path, { method = 'GET', body } = {}) {
  const init = { method, headers: {} };
  if (body instanceof Blob) init.body = body;
  else if (body !== undefined) {
    init.body = JSON.stringify(body);
    init.headers['Content-Type'] = 'application/json';
  }
  const r = await fetch('/api' + path, init);
  if (!r.ok) {
    const e = new Error((await r.text()).trim() || r.statusText);
    e.status = r.status;
    throw e;
  }
  return (r.headers.get('Content-Type') || '').includes('json') ? r.json() : r.text();
}

export function toast(msg, bad) {
  const t = document.getElementById('toast');
  t.textContent = msg;
  t.className = bad ? 'show bad' : 'show';
  clearTimeout(toast.timer);
  toast.timer = setTimeout(() => (t.className = ''), 4000);
}

// attempt runs fn, shows its error if it fails, and returns its result (undefined on failure).
export async function attempt(fn, ok) {
  try {
    const r = await fn();
    if (ok) toast(ok);
    return r;
  } catch (e) {
    toast(e.message, true);
  }
}

export function modal(title, ...content) {
  const d = h('dialog', { class: 'modal', onclose: () => d.remove() }, h('h2', {}, title), ...content);
  document.body.append(d);
  d.showModal();
  return d;
}
export const buttons = (...b) => h('div', { class: 'buttons' }, ...b);
export const field = (label, input, hint) => h('label', {}, h('span', {}, label), input, hint && h('small', {}, hint));
export const cancel = d => h('button', { type: 'button', onclick: () => d().close() }, 'Cancel');
export const bytes = n => n < 1024 ? n + ' B' : n < 1 << 20 ? (n / 1024).toFixed(1) + ' KB'
  : n < 1 << 30 ? (n / (1 << 20)).toFixed(1) + ' MB' : (n / (1 << 30)).toFixed(2) + ' GB';

// ---- navigation

function link(e) {
  if (e.ctrlKey || e.metaKey || e.shiftKey || e.button) return;
  e.preventDefault();
  go(e.currentTarget.getAttribute('href'));
}

function go(path) {
  history.pushState(null, '', path);
  route();
}
addEventListener('popstate', route);

async function route() {
  closePanel();
  document.querySelector('dialog.drawer')?.close();
  cur?.es?.close();
  cur = null;
  const m = location.pathname.match(/^\/d\/([a-z0-9-]+)$/);
  try {
    await (m ? openDashboard(m[1]) : showHome());
  } catch (e) {
    document.body.className = 'home';
    bar.hidden = true;
    applyTheme({}, '');
    updateNav();
    main.replaceChildren(h('div', { class: 'empty' }, h('p', {}, e.message), h('a', { href: '/', onclick: link }, 'All dashboards')));
    if (e.status === 401) loginDialog();
  }
}

// refresh reloads who is logged in and redraws the page.
async function refresh() {
  me = await api('/me').catch(() => ({}));
  await route();
}

function loginDialog() {
  if (document.querySelector('dialog.login')) return;
  const user = h('input', { autocomplete: 'username', autocapitalize: 'none', required: true });
  const pw = h('input', { type: 'password', autocomplete: 'current-password', required: true });
  const remember = h('input', { type: 'checkbox' });
  const d = modal('Log in', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const body = { user: user.value.trim(), password: pw.value, remember: remember.checked };
      if (await attempt(() => api('/login', { method: 'POST', body })) === undefined) return;
      d.close();
      refresh();
    },
  }, field('Username', user), field('Password', pw),
  me.autoLogin && [h('label', { class: 'check' }, remember, 'Log in automatically on this device'),
    h('p', { class: 'hint' }, 'Only on a device you trust on your home network. Anyone using this device gets your access until an admin removes it under Server settings → Signed-in devices.')],
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Log in'))));
  d.classList.add('login');
}

async function logout() {
  await attempt(() => api('/logout', { method: 'POST' }));
  refresh();
}

function accountDialog() {
  const old = h('input', { type: 'password', autocomplete: 'current-password', required: true });
  const nw = h('input', { type: 'password', autocomplete: 'new-password', required: true, minlength: 8 });
  const d = modal('Your account', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      if (await attempt(() => api('/password', { method: 'POST', body: { old: old.value, new: nw.value } })) === undefined) return;
      d.close();
      await refresh();
      toast(me.user ? 'Password changed' : 'Password changed. Log in again.');
      if (!me.user) loginDialog();
    },
  }, h('p', { class: 'hint' }, `Logged in as ${me.user}.`), h('h3', {}, 'Change password'),
  field('Current password', old), field('New password', nw, 'At least 8 characters'),
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Change password'))));
}

// ---- the menu: a pill at the bottom left that shows while the mouse moves, and the drawer it opens

const pill = h('button', { id: 'pill', type: 'button', title: 'Menu', 'aria-haspopup': 'dialog', onclick: openDrawer });
main.before(pill);

// updateNav redraws what shows the page's name: the pill, and the toolbar while editing.
function updateNav() {
  const n = cur?.d.widgets.length;
  pill.replaceChildren(...[icon('menu', 18), h('span', {}, cur ? cur.d.name : 'Dashboards'), cur && h('small', {}, `${n} widget${n === 1 ? '' : 's'}`)].filter(Boolean));
  if (cur?.editing) toolbar();
}

let idle = 0;
function wake() {
  pill.classList.add('show');
  clearTimeout(idle);
  idle = setTimeout(function hide() {
    if (pill.matches(':hover, :focus-visible')) idle = setTimeout(hide, 1000);
    else pill.classList.remove('show');
  }, 3000);
}
for (const ev of ['pointermove', 'pointerdown', 'keydown']) addEventListener(ev, wake, { passive: true });

async function openDrawer() {
  if (document.querySelector('dialog.drawer')) return;
  const list = await api('/dashboards').catch(() => []);
  const d = h('dialog', { class: 'drawer', 'aria-label': 'Menu', onclose: () => d.remove(), onclick: e => e.target === d && d.close() });
  const then = fn => () => {
    d.close();
    fn();
  };
  const item = (ic, label, fn) => h('button', { type: 'button', class: 'nav-item', onclick: then(fn) }, icon(ic), h('span', {}, label));
  const dash = cur?.d;
  const tools = [dash?.edit && !cur.editing && item('pencil', 'Edit this dashboard', () => setEditing(true)),
    dash?.edit && item('sliders', 'Dashboard settings', settingsPanel),
    me.admin && item('server', 'Server settings', settingsDialog)].filter(Boolean);
  d.append(h('div', {},
    h('div', { class: 'drawer-head' }, h('span', { class: 'logo' }, icon('grid')), h('b', {}, 'UniDash'),
      h('button', { type: 'button', class: 'icon', 'aria-label': 'Close the menu', title: 'Close', onclick: () => d.close() }, icon('x'))),
    h('p', { class: 'nav-label' }, 'Dashboards'),
    list.map(b => h('a', {
      class: 'nav-item' + (b.slug === dash?.slug ? ' active' : ''), href: '/d/' + b.slug, onclick: link,
      'aria-current': b.slug === dash?.slug ? 'page' : null, autofocus: b.slug === dash?.slug,
    }, icon('grid'), h('span', {}, b.name), !b.public && h('small', {}, 'private'))),
    !list.length && h('p', { class: 'hint', style: 'padding: 0 12px' }, 'No dashboards yet.'),
    me.create && item('plus', 'New dashboard', newDashboard),
    h('div', { class: 'spacer' }),
    tools.length > 0 && [h('hr'), tools],
    !me.noLogin && [h('hr'), me.user
      ? h('div', { class: 'account' },
        h('button', { type: 'button', class: 'who', title: 'Your account', onclick: then(accountDialog) },
          h('span', { class: 'avatar' }, me.user[0].toUpperCase()), h('span', {}, h('b', {}, me.user), h('small', {}, me.admin ? 'Admin' : 'User'))),
        h('button', { type: 'button', class: 'icon', 'aria-label': 'Log out', title: 'Log out', onclick: then(logout) }, icon('logout')))
      : item('login', 'Log in', loginDialog)]));
  document.body.append(d);
  d.showModal();
}

// ---- dashboard list

async function showHome() {
  document.body.className = 'home';
  document.title = 'Dashboards';
  bar.hidden = true;
  applyTheme({}, '');
  updateNav();
  const list = await api('/dashboards');
  main.replaceChildren(
    h('header', { class: 'home-head' }, h('span', { class: 'logo' }, icon('grid')), h('h1', {}, 'Dashboards')),
    h('div', { class: 'boards' },
      list.map(d => h('a', { class: 'board', href: '/d/' + d.slug, onclick: link }, d.name,
        h('small', {}, [d.owner && (d.owner === me.user ? 'Yours' : d.owner + "'s"), !d.public && 'private'].filter(Boolean).join(' · ') || 'Shared'))),
      me.create && h('button', { class: 'board add', onclick: newDashboard }, icon('plus'), 'New dashboard')));
  if (!list.length && !me.create) main.append(h('p', { class: 'empty' }, me.user ? 'No dashboards to show yet.' : 'No public dashboards. Log in to see the rest.'));
}

function newDashboard() {
  const name = h('input', { required: true, maxlength: 100 });
  const d = modal('New dashboard', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const b = await attempt(() => api('/dashboards', { method: 'POST', body: { name: name.value } }));
      if (!b) return;
      d.close();
      go('/d/' + b.slug);
    },
  }, field('Name', name), buttons(cancel(() => d), h('button', { class: 'primary' }, 'Create'))));
}

// ---- a dashboard's look

// Presets set every color at once; glow and base are the background's two colors.
const PRESETS = {
  Midnight: { base: '#0a0d14', glow: '#1f2b47', cardColor: '#121826', text: '#e9edf5', accent: '#7c9cff', good: '#4ade80', warn: '#fbbf24', bad: '#f87171' },
  Daylight: { base: '#eef1f7', glow: '#ffffff', cardColor: '#ffffff', text: '#1a2130', accent: '#3b6cf6', good: '#16a34a', warn: '#d97706', bad: '#dc2626' },
  Ember: { base: '#140d0a', glow: '#43210f', cardColor: '#1e1512', text: '#f5ebe6', accent: '#ff8a4c', good: '#86efac', warn: '#fbbf24', bad: '#fb7185' },
  Forest: { base: '#0b120f', glow: '#1d3a2c', cardColor: '#121c17', text: '#e6f0ea', accent: '#5eead4', good: '#86efac', warn: '#fbbf24', bad: '#fca5a5' },
  Mono: { base: '#0c0c0c', glow: '#2a2a2a', cardColor: '#171717', text: '#f2f2f2', accent: '#f2f2f2', good: '#d4d4d4', warn: '#e5e5e5', bad: '#a3a3a3' },
};
const ACCENTS = ['#7c9cff', '#5eead4', '#4ade80', '#fbbf24', '#ff8a4c', '#f472b6'];
const FONTS = [['Inter', 'Inter, system-ui, sans-serif'], ['System', 'system-ui, -apple-system, "Segoe UI", sans-serif'],
  ['Rounded', 'ui-rounded, "SF Pro Rounded", Nunito, system-ui, sans-serif'], ['Serif', 'ui-serif, Georgia, serif'],
  ['Mono', '"Roboto Mono", ui-monospace, monospace']];
const SHADERS = ['aurora', 'waves', 'grain']; // built into shaders.js

const rgb = hex => [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16));
const light = hex => {
  const [r, g, b] = rgb(hex);
  return 0.2126 * r + 0.7152 * g + 0.0722 * b > 140;
};

// bgFrom is the CSS background for the theme's background settings. An image keeps its url; behind a
// shader or a video, and until they start, it's the plain color.
function bgFrom(t) {
  const a = t.bgA || '#1f2b47', b = t.bgB || t.base || '#0a0d14';
  if (t.bgType === 'gradient') {
    return t.bgShape === 'linear' ? `linear-gradient(${t.bgPos || 180}deg, ${a}, ${b})`
      : `radial-gradient(circle at 100% 0%, color-mix(in srgb, var(--accent) 14%, transparent), transparent 45%), radial-gradient(circle at ${t.bgPos || 20}% 0%, ${a}, ${b} 65%)`;
  }
  return t.bgType === 'image' ? t.bg : b;
}

function applyTheme(t, css) {
  const px = v => v && v + 'px';
  const vars = {
    '--bg': t.bg, '--base': t.base, '--accent': t.accent, '--text': t.text, '--font': t.font,
    '--good': t.good, '--warn': t.warn, '--bad': t.bad, '--panel': t.cardColor,
    '--card': (t.cardColor || t.cardOpacity) && `rgb(${rgb(t.cardColor || '#121826').join(' ')} / ${(t.cardOpacity || 72) / 100})`,
    '--blur': px(t.blur), '--radius': px(t.radius), '--gap': px(t.gap), '--row': px(t.row), '--cols': t.cols,
    'color-scheme': t.base && (light(t.base) ? 'light' : 'dark'),
  };
  const s = document.documentElement.style;
  for (const [k, v] of Object.entries(vars)) v ? s.setProperty(k, v) : s.removeProperty(k);
  document.getElementById('custom').textContent = css || '';
  backgroundEffect(t);
}

let fx = null; // the running shader or video: { key, colors, stop }
const failToast = msg => toast('Background shader: ' + msg, true);
let fxFail = failToast; // the settings panel shows shader errors itself while it's open

async function backgroundEffect(t) {
  const key = t.bgType === 'shader' ? 'shader:' + (t.shader || 'aurora') : t.bgType === 'video' && t.video ? 'video:' + t.video : '';
  let colors = [t.bgA || '#1f2b47', t.bgB || t.base || '#0a0d14', t.accent || '#7c9cff'];
  if (fx?.key === key) return fx.colors?.(colors);
  fx?.stop();
  fx = null;
  if (key.startsWith('video:')) {
    const v = h('video', { src: t.video, muted: true, loop: true, playsInline: true, disablePictureInPicture: true });
    const play = () => document.hidden || matchMedia('(prefers-reduced-motion: reduce)').matches ? v.pause() : v.play().catch(() => {});
    document.addEventListener('visibilitychange', play);
    bgfx.append(v);
    play();
    fx = {
      key, stop() {
        document.removeEventListener('visibilitychange', play);
        v.pause();
        v.remove();
      },
    };
  } else if (key) {
    const mine = fx = { key, colors: c => (colors = c), stop() {} };
    const { shader } = await import('/static/shaders.js');
    if (fx !== mine) return;
    fx = { key, ...shader(bgfx, t.shader || 'aurora', colors, msg => fxFail(msg)) };
  }
}

// ---- a dashboard

// loadWidgets imports the widget.js of each module that has one.
async function loadWidgets(mods) {
  await Promise.all(Object.entries(mods).filter(([, m]) => m.widget).map(async ([id, m]) => {
    const tag = 'w-' + id;
    if (customElements.get(tag)) return;
    try {
      const mod = await import(`/modules/${id}/widget.js`);
      if (!customElements.get(tag)) customElements.define(tag, mod.default);
    } catch (e) {
      console.error(`widget ${id}:`, e);
      m.widget = false;
    }
  }));
}

async function openDashboard(slug) {
  const d = await api('/dashboards/' + slug);
  await loadWidgets(d.modules);
  closePanel();
  cur?.es?.close();
  cur = { d, editing: false };
  d.theme ||= {};
  document.title = d.name;
  applyTheme(d.theme, d.css);
  cur.grid = h('div', { class: 'grid' });
  for (const w of [...d.widgets].sort((a, b) => a.y - b.y || a.x - b.x)) cur.grid.append(card(w));
  main.replaceChildren(cur.grid);
  if (!d.widgets.length) {
    main.append(h('div', { class: 'empty' }, h('p', {}, d.edit ? 'This dashboard is empty.' : 'Nothing here yet.'),
      d.edit && h('button', { class: 'primary', onclick: () => { setEditing(true); openPalette(); } }, icon('plus'), 'Add widgets')));
  }
  setEditing(false);
  connect();
}
const reload = () => cur && openDashboard(cur.d.slug);

const cols = () => +cur?.d.theme.cols || 12;
const cards = () => [...cur.grid.querySelectorAll(':scope > .card')];

function setEditing(on) {
  cur.editing = on;
  document.body.className = on ? 'dash editing' : 'dash';
  bar.hidden = !on;
  for (const c of cards()) c.tabIndex = on ? 0 : -1;
  if (!on && panel?.kind === 'palette') closePanel();
  drawCells();
  updateNav();
}

function toolbar() {
  const t = cur.d.theme;
  bar.replaceChildren(
    h('div', { class: 'title' }, icon('grid', 18), h('b', {}, 'Editing'), h('span', {}, cur.d.name)),
    h('div', { class: 'actions' },
      h('span', { class: 'badge neutral' }, `Grid ${cols()} × ${t.row || 80} px`),
      h('button', { class: 'soft', onclick: openPalette }, icon('plus'), 'Add widget'),
      h('button', { onclick: settingsPanel }, 'Dashboard settings'),
      h('button', { class: 'ghost', onclick: reload }, 'Cancel'),
      h('button', { class: 'primary', onclick: save }, 'Done')));
}

function card(w) {
  const mod = cur.d.modules[w.module] || {};
  const name = w.title || mod.name || w.feed;
  const tag = mod.widget && customElements.get('w-' + w.module) ? 'w-' + w.module : 'w-json';
  const el = Object.assign(document.createElement(tag), {
    feed: w.feed, manifest: { ...mod, actions: mod.actions?.filter(a => !a.hidden) }, canControl: cur.d.canControl, // hidden actions get no button
    act: a => runAction(w, a), refresh: () => refreshWidget(w),
  });
  const status = h('p', { class: 'status' });
  const c = h('section', { class: 'card', 'aria-label': name, tabindex: cur.editing ? 0 : -1 },
    h('header', {},
      h('span', { class: 'grip edit-only' }, icon('grip', 14)),
      h('h2', {}, name),
      cur.d.canControl && mod.interval > 0 && !w.feed.startsWith('*/') &&
        h('button', { class: 'icon view-only', 'aria-label': 'Refresh', title: 'Refresh', onclick: () => refreshWidget(w) }, icon('refresh', 14)),
      h('button', { class: 'icon edit-only', 'aria-label': 'Edit widget', title: 'Edit', onclick: () => widgetDialog(w) }, icon('pencil', 14)),
      h('button', { class: 'icon edit-only', 'aria-label': 'Remove widget', title: 'Remove', onclick: () => removeWidget(w) }, icon('x', 14))),
    h('div', { class: 'body' }, el),
    status,
    h('span', { class: 'resize edit-only', title: 'Drag to resize', 'aria-hidden': 'true' }, icon('resize', 14)));
  Object.assign(c, { w, el, status });
  place(c);
  makeMovable(c);
  return c;
}

const place = c => ['x', 'y', 'w', 'h'].forEach(k => c.style.setProperty('--' + k, c.w[k] + (k === 'x' || k === 'y' ? 1 : 0)));

function connect() {
  const es = new EventSource(`/api/dashboards/${cur.d.slug}/events`);
  const mine = cur;
  cur.es = es;
  const byFeed = new Map();
  for (const c of cards()) byFeed.set(c.w.feed, [...(byFeed.get(c.w.feed) || []), c]);
  es.onmessage = e => {
    if (cur !== mine) return es.close();
    const m = JSON.parse(e.data);
    if (m.reload) return cur.editing || reload();
    if (m.dropped) return dropped(m.dropped);
    for (const c of [...(byFeed.get(m.f) || []), ...(byFeed.get('*/' + m.m) || [])]) {
      const many = c.w.feed.startsWith('*/');
      if ('d' in m) {
        if (!many) {
          c.classList.remove('off');
          c.status.textContent = '';
        }
        try { c.el.push?.(m.d, m.f); } catch (err) { console.error(err); }
      } else if (!many) {
        c.classList.toggle('off', m.off);
        c.status.textContent = m.off ? 'Offline' : m.e;
      }
    }
  };
}

let lastDrop = 0;
function dropped(n) {
  if (Date.now() - lastDrop < 10000) return;
  lastDrop = Date.now();
  toast(`This browser can't keep up: skipped ${n} updates`, true);
}

async function runAction(w, name) {
  const a = cur.d.modules[w.module]?.actions?.find(x => x.name === name);
  const label = a?.label || name;
  if (a?.confirm && !confirm(`${label}?`)) return;
  const out = await attempt(() => api(`/dashboards/${cur.d.slug}/widgets/${w.id}/actions/${name}`, { method: 'POST' }));
  if (out !== undefined) toast(out.trim() || `${label}: done`);
}

const refreshWidget = w => attempt(() => api(`/dashboards/${cur.d.slug}/widgets/${w.id}/refresh`, { method: 'POST' }));

// ---- edit mode

const overlaps = (a, b) => a.x < b.x + b.w && b.x < a.x + a.w && a.y < b.y + b.h && b.y < a.y + a.h;

function fits(n, others = cur.d.widgets) {
  return n.x >= 0 && n.y >= 0 && n.w >= 1 && n.h >= 1 && n.x + n.w <= cols() && n.h <= 50 && n.y <= 1000 &&
    others.every(o => o.id === n.id || !overlaps(o, n));
}

function tryPlace(c, n) {
  if (!fits(n)) return;
  Object.assign(c.w, n);
  place(c);
  drawCells();
}

// freeSpot is the first place, row by row, where a w × hgt widget fits. w must be at most cols().
function freeSpot(w, hgt, others) {
  for (let y = 0; ; y++) for (let x = 0; x + w <= cols(); x++) if (fits({ id: '', x, y, w, h: hgt }, others)) return { x, y };
}

// metrics measures the grid: a column's and a row's step in pixels, and where the first cell starts.
function metrics() {
  const cs = getComputedStyle(cur.grid), r = cur.grid.getBoundingClientRect();
  const gap = parseFloat(cs.columnGap) || 0, pl = parseFloat(cs.paddingLeft), pt = parseFloat(cs.paddingTop);
  return {
    cw: (cur.grid.clientWidth - pl - parseFloat(cs.paddingRight) + gap) / cols(),
    rh: (parseFloat(cs.gridAutoRows.match(/[\d.]+/)?.[0]) || 80) + gap,
    left: r.left + pl, top: r.top + pt,
  };
}

// drawCells shows the grid's cells while editing: every column, down to two rows past the lowest widget
// or the bottom of the window.
function drawCells() {
  const old = cur.grid.querySelectorAll(':scope > .cell');
  if (!cur.editing || cur.d.theme.showGrid === 'no') {
    old.forEach(c => c.remove());
    cur.cells = '';
    return;
  }
  const n = cols(), rows = Math.max(Math.ceil(innerHeight / metrics().rh), ...cur.d.widgets.map(w => w.y + w.h + 2));
  if (cur.cells === `${n}x${rows}`) return;
  old.forEach(c => c.remove());
  cur.cells = `${n}x${rows}`;
  const cells = [];
  for (let y = 1; y <= rows; y++) for (let x = 1; x <= n; x++) cells.push(h('div', { class: 'cell', style: `grid-area: ${y} / ${x}` }));
  cur.grid.prepend(...cells);
}

// setCols changes the number of columns, scaling every widget to keep its share of the width.
function setCols(n) {
  const r = n / cols();
  for (const w of cur.d.widgets) {
    const x = Math.min(Math.round(w.x * r), n - 1);
    w.w = Math.max(1, Math.min(Math.round((w.x + w.w) * r), n) - x);
    w.x = x;
  }
  cur.d.theme.cols = String(n);
  const placed = []; // rounding can make neighbours overlap: those move to the first free spot
  for (const w of [...cur.d.widgets].sort((a, b) => a.y - b.y || a.x - b.x)) {
    if (!fits(w, placed)) Object.assign(w, freeSpot(w.w, w.h, placed));
    placed.push(w);
  }
  cards().forEach(place);
}

// Drag a card to move it, drag its corner to resize. With the keyboard: arrows move, Shift+arrows resize.
function makeMovable(c) {
  c.addEventListener('pointerdown', e => {
    if (!cur.editing || e.button !== 0 || e.target.closest('button, input, select, textarea, a') ||
      matchMedia('(max-width: 700px)').matches) return;
    e.preventDefault();
    const resize = !!e.target.closest('.resize');
    const { cw, rh } = metrics();
    const o = { ...c.w }, sx = e.clientX, sy = e.clientY;
    c.setPointerCapture(e.pointerId);
    c.classList.add('moving');
    const move = ev => {
      const dx = Math.round((ev.clientX - sx) / cw), dy = Math.round((ev.clientY - sy) / rh);
      tryPlace(c, resize ? { ...o, w: o.w + dx, h: o.h + dy } : { ...o, x: o.x + dx, y: o.y + dy });
    };
    const up = () => {
      c.classList.remove('moving');
      c.removeEventListener('pointermove', move);
      c.removeEventListener('pointerup', up);
      c.removeEventListener('pointercancel', up);
    };
    c.addEventListener('pointermove', move);
    c.addEventListener('pointerup', up);
    c.addEventListener('pointercancel', up);
  });
  c.addEventListener('keydown', e => {
    const k = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key];
    if (!cur.editing || !k || e.target !== c) return;
    e.preventDefault();
    const w = c.w;
    tryPlace(c, e.shiftKey ? { ...w, w: w.w + k[0], h: w.h + k[1] } : { ...w, x: w.x + k[0], y: w.y + k[1] });
  });
}

// widgetDialog changes which data a widget shows and its title.
async function widgetDialog(w) {
  const feeds = await attempt(() => api('/feeds'));
  if (!feeds) return;
  const sel = h('select', { required: true },
    feeds.map(f => h('option', { value: f.id, selected: w.feed === f.id }, f.label + (f.online ? '' : ' (offline)'))));
  const title = h('input', { value: w.title || '', maxlength: 100, placeholder: 'Default: the module name' });
  const d = modal('Edit widget', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const f = feeds.find(x => x.id === sel.value);
      cur.d.modules[f.module] = f.manifest || {};
      await loadWidgets({ [f.module]: cur.d.modules[f.module] });
      Object.assign(w, { feed: f.id, module: f.module, title: title.value.trim() });
      cards().find(c => c.w === w)?.replaceWith(card(w));
      d.close();
    },
  }, field('Data', sel), field('Title', title), buttons(cancel(() => d), h('button', { class: 'primary' }, 'Apply'))));
}

function removeWidget(w) {
  cur.d.widgets = cur.d.widgets.filter(x => x !== w);
  cards().find(c => c.w === w)?.remove();
  drawCells();
  updateNav();
}

const feedName = f => f.manifest?.name || f.module;
const feedSize = f => {
  const [w, hgt] = f.manifest?.size || [];
  return [Math.min(w || 4, cols()), hgt || 2];
};

// addFeed puts a widget for feed f at spot, or in the first free spot.
async function addFeed(f, spot) {
  const [w, hgt] = feedSize(f);
  cur.d.modules[f.module] = f.manifest || {};
  await loadWidgets({ [f.module]: cur.d.modules[f.module] });
  const nw = { id: Math.random().toString(36).slice(2, 10), feed: f.id, module: f.module, title: '', w, h: hgt, ...(spot || freeSpot(w, hgt)) };
  cur.d.widgets.push(nw);
  const c = card(nw);
  c.status.textContent = 'Press Done to start showing data';
  cur.grid.append(c);
  main.querySelector('.empty')?.remove();
  drawCells();
  updateNav();
  c.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
}

// openPalette lists every feed as a module tile: drag one onto the grid, or press its + button.
async function openPalette() {
  const feeds = await attempt(() => api('/feeds'));
  if (!feeds || !cur?.editing) return;
  const group = f => f.id.startsWith('server/') ? 'This server' : f.id.startsWith('*/') ? 'All machines' : f.id.split('/')[0];
  const rank = g => g === 'This server' ? 0 : g === 'All machines' ? 2 : 1;
  const tiles = feeds.map(f => {
    const t = h('div', { class: 'tile' + (f.online ? '' : ' off'), title: 'Drag onto the grid', onpointerdown: e => dragFeed(e, f, t) },
      icon('grip'), h('span', { class: 'ini', 'aria-hidden': 'true' }, feedName(f)[0]?.toUpperCase()),
      h('span', { class: 'txt' }, h('b', {}, feedName(f)), h('small', {}, f.id)),
      h('button', { type: 'button', class: 'icon', 'aria-label': `Add ${feedName(f)} (${f.id})`, title: 'Put it in the first free spot', onclick: () => addFeed(f) }, icon('plus')));
    return { t, g: group(f), name: feedName(f), text: `${feedName(f)} ${f.id} ${group(f)}`.toLowerCase() };
  }).sort((a, b) => rank(a.g) - rank(b.g) || a.g.localeCompare(b.g) || a.name.localeCompare(b.name));
  const list = h('div', { style: 'display: contents' });
  const show = q => {
    const groups = new Map();
    for (const x of tiles.filter(x => x.text.includes(q.trim().toLowerCase()))) groups.set(x.g, [...(groups.get(x.g) || []), x.t]);
    list.replaceChildren(...[...groups].flatMap(([g, ts]) => [h('p', { class: 'label' }, g), ...ts]));
    if (!groups.size) list.append(h('p', { class: 'hint' }, feeds.length ? 'No module matches.' : 'There is no data yet. Add a source or an agent under Server settings first.'));
  };
  show('');
  openPanel('palette', 'Add widget', null, [
    h('label', { class: 'search' }, icon('search'), h('input', { type: 'search', placeholder: 'Search modules…', 'aria-label': 'Search modules', oninput: e => show(e.target.value) })),
    h('p', { class: 'hint' }, 'Drag a module onto the grid, or press + to put it in the first free spot.'),
    list]);
}

// dragFeed drags a module tile over the grid, showing where it would land, and adds it there on release.
function dragFeed(e, f, tile) {
  if (e.button !== 0 || e.target.closest('button') || matchMedia('(max-width: 700px)').matches) return;
  e.preventDefault();
  const [w, hgt] = feedSize(f);
  const float = h('div', { class: 'drag-float' }, h('b', {}, feedName(f)), h('small', {}, f.id));
  const ghost = h('div', { class: 'drop-ghost' });
  const sx = e.clientX, sy = e.clientY;
  let spot = null, started = false;
  const move = ev => {
    if (!started) {
      if (Math.hypot(ev.clientX - sx, ev.clientY - sy) < 4) return;
      started = true;
      document.body.append(float);
      document.body.classList.add('dropping');
      tile.classList.add('dragging');
    }
    float.style.translate = `${ev.clientX + 14}px ${ev.clientY + 14}px`;
    const p = panel?.el.getBoundingClientRect();
    spot = null;
    if (p && ev.clientX >= p.left && ev.clientX <= p.right && ev.clientY >= p.top && ev.clientY <= p.bottom) return ghost.remove();
    const m = metrics();
    const at = {
      id: '', w, h: hgt,
      x: Math.max(0, Math.min(cols() - w, Math.floor((ev.clientX - m.left) / m.cw))), // the pointer is in its top left cell
      y: Math.max(0, Math.floor((ev.clientY - m.top) / m.rh)),
    };
    const ok = fits(at);
    if (ok) spot = { x: at.x, y: at.y };
    ghost.className = 'drop-ghost' + (ok ? '' : ' bad');
    ghost.textContent = ok ? `${w} × ${hgt}` : 'No room here';
    for (const k of ['x', 'y', 'w', 'h']) ghost.style.setProperty('--' + k, at[k] + (k === 'x' || k === 'y' ? 1 : 0));
    if (!ghost.isConnected) cur.grid.append(ghost);
  };
  const end = ev => {
    removeEventListener('pointermove', move);
    removeEventListener('pointerup', end);
    removeEventListener('pointercancel', end);
    float.remove();
    ghost.remove();
    tile.classList.remove('dragging');
    document.body.classList.remove('dropping');
    if (started && spot && ev.type === 'pointerup') addFeed(f, spot);
  };
  addEventListener('pointermove', move);
  addEventListener('pointerup', end);
  addEventListener('pointercancel', end);
}

async function save() {
  const { slug, name, public: pub, openControls, theme, css, widgets, owner } = cur.d;
  const body = { name, public: pub, openControls, theme, css, owner, widgets: widgets.map(({ module, ...w }) => w) };
  if (await attempt(() => api('/dashboards/' + slug, { method: 'PUT', body }), 'Saved') !== undefined) reload();
}

// ---- side panels: dashboard settings and the module list. One at a time; Esc closes it.

let panel = null; // the open panel: { kind, el, onclose }

function openPanel(kind, title, sub, body, footer, onclose) {
  closePanel();
  const el = h('aside', { class: 'side-panel ' + kind, 'aria-label': title },
    h('header', {}, h('div', {}, h('h2', {}, title), sub && h('small', {}, sub)),
      h('button', { type: 'button', class: 'icon', 'aria-label': 'Close', title: 'Close', onclick: () => closePanel('cancel') }, icon('x', 18))),
    h('div', { class: 'scroll' }, body),
    footer && h('footer', {}, footer));
  document.body.append(el);
  panel = { kind, el, onclose };
  return el;
}

// closePanel closes the open panel. how is 'cancel' when the user closed it, 'done' when they finished.
function closePanel(how) {
  const p = panel;
  if (!p) return;
  panel = null;
  p.el.remove();
  p.onclose?.(how);
}
addEventListener('keydown', e => {
  if (e.key === 'Escape' && panel && !document.querySelector('dialog[open]') && !e.target.closest?.('select')) closePanel('cancel');
});

let uid = 0;
// seg is a segmented choice of options ([value, text] pairs); radios is the same as round radio buttons.
function seg(label, options, value, change, cls = 'seg', item = 'span') {
  const name = 'choice' + ++uid;
  return h('div', { class: cls, role: 'radiogroup', 'aria-label': label }, options.map(([v, text]) =>
    h('label', { class: cls === 'seg' ? null : 'check' }, h('input', { type: 'radio', name, value: v, checked: v === value, onchange: () => change(v) }),
      item ? h(item, {}, text) : text)));
}
const radios = (label, options, value, change) => seg(label, options, value, change, 'group', null);

// settingsPanel edits the dashboard's name, sharing, grid, background and style, previewing every change live.
// Outside edit mode Done saves at once; while editing, the toolbar's Done saves it with the widgets.
function settingsPanel() {
  const d = cur.d, t = d.theme;
  const saved = { theme: { ...t }, css: d.css, name: d.name, public: d.public, openControls: d.openControls, spots: d.widgets.map(w => [w, { ...w }]) };
  const changed = () => {
    applyTheme(t, d.css);
    drawCells();
    if (cur.editing) toolbar();
    preview();
  };
  const revert = () => {
    if ((t.cols || '12') !== (saved.theme.cols || '12')) for (const [w, o] of saved.spots) Object.assign(w, { x: o.x, y: o.y, w: o.w });
    for (const k of Object.keys(t)) delete t[k];
    Object.assign(t, saved.theme);
    Object.assign(d, { css: saved.css, name: saved.name, public: saved.public, openControls: saved.openControls });
    cards().forEach(place);
    changed();
    updateNav();
  };
  const BG = new Set(['bgType', 'bgShape', 'bgA', 'bgB', 'bgPos']);
  const set = (k, v) => {
    if (v === '' || v == null) delete t[k];
    else t[k] = String(v);
    if (BG.has(k)) t.bg = bgFrom(t);
    changed();
  };
  let type = t.bgType || (t.bg?.includes('url(') ? 'image' : t.bg && !t.bg.includes('gradient') ? 'solid' : 'gradient');
  const pv = h('div', { class: 'bg-preview' });
  const preview = () => {
    pv.hidden = type === 'shader' || type === 'video';
    pv.style.background = t.bg || 'var(--bg)';
  };

  const row = (label, ...ctl) => h('div', { class: 'row' }, h('span', {}, label), ...ctl);
  const sec = (title, ...kids) => h('section', { class: 'sec' }, h('h3', { class: 'label' }, title), ...kids);
  const toggle = (label, on, change) => h('label', { class: 'check' }, h('input', { type: 'checkbox', class: 'switch', checked: on, onchange: e => change(e.target.checked) }), label);
  const slider = (label, k, min, max, def, unit, step = 1) => {
    const out = h('output');
    const inp = h('input', { type: 'range', min, max, step, value: t[k] || def, 'aria-label': label, oninput: () => { show(); set(k, inp.value); } });
    const show = () => {
      out.textContent = inp.value + unit;
      fill(inp);
    };
    show();
    return row(label, h('div', { class: 'range' }, inp, out));
  };
  let presetButtons = [];
  const custom = () => { // a hand-picked color: no preset any more
    delete t.preset;
    for (const b of presetButtons) b.setAttribute('aria-pressed', 'false');
  };
  const chip = (label, k, def) => {
    const hex = h('span', {}, (t[k] || def).toUpperCase());
    return h('label', { class: 'chip', title: label }, h('input', {
      type: 'color', value: t[k] || def, 'aria-label': label,
      oninput: e => {
        hex.textContent = e.target.value.toUpperCase();
        custom();
        set(k, e.target.value);
      },
    }), hex);
  };
  const applyPreset = name => {
    const p = PRESETS[name];
    Object.assign(t, { preset: name, base: p.base, cardColor: p.cardColor, text: p.text, accent: p.accent, good: p.good, warn: p.warn, bad: p.bad, bgA: p.glow, bgB: p.base });
    if (type === 'solid' || type === 'gradient') {
      t.bgType = type;
      t.bg = bgFrom(t);
    }
    changed();
    render();
  };
  const upload = (accept, use) => {
    const inp = h('input', {
      type: 'file', accept, hidden: true,
      onchange: async () => {
        const file = inp.files[0];
        if (!file || await attempt(() => api(`/dashboards/${d.slug}/background`, { method: 'PUT', body: file }), 'Uploaded') === undefined) return;
        use(`/api/dashboards/${d.slug}/background?v=${Date.now()}`);
        render();
      },
    });
    return [h('button', { type: 'button', onclick: () => inp.click() }, 'Upload…'), inp];
  };
  const setImage = url => set('bg', url && `${t.bgB || t.base || '#0a0d14'} url("${url.replace(/"/g, '%22')}") center / cover no-repeat`);

  const background = () => {
    const colors = row('Colors', h('div', { class: 'chips' }, chip('First color', 'bgA', '#1f2b47'), chip('Second color', 'bgB', t.base || '#0a0d14')));
    switch (type) {
      case 'solid':
        return [row('Color', chip('Color', 'bgB', t.base || '#0a0d14'))];
      case 'gradient':
        return [row('Shape', radios('Shape', [['radial', 'Radial'], ['linear', 'Linear']], t.bgShape || 'radial', v => {
          delete t.bgPos;
          set('bgShape', v === 'radial' ? '' : v);
          render();
        })), colors, t.bgShape === 'linear' ? slider('Angle', 'bgPos', 0, 360, 180, '°') : slider('Glow position', 'bgPos', 0, 100, 20, ' %')];
      case 'shader': {
        const err = h('p', { class: 'error', role: 'alert' });
        fxFail = msg => (err.textContent = msg);
        const own = !SHADERS.includes(t.shader || 'aurora');
        let timer = 0;
        return [row('Effect', h('select', {
          'aria-label': 'Effect',
          onchange: async e => {
            const v = e.target.value;
            set('shader', v === 'custom' ? (await import('/static/shaders.js')).TEMPLATE : v);
            render();
          },
        }, [...SHADERS.map(s => [s, s[0].toUpperCase() + s.slice(1)]), ['custom', 'Your own GLSL']]
          .map(([v, l]) => h('option', { value: v, selected: v === (own ? 'custom' : t.shader || 'aurora') }, l)))),
        colors,
        own && h('textarea', {
          rows: 10, spellcheck: false, value: t.shader, 'aria-label': 'Shader code',
          oninput: e => {
            clearTimeout(timer);
            timer = setTimeout(() => {
              err.textContent = '';
              set('shader', e.target.value);
            }, 600);
          },
        }), err];
      }
      case 'image':
        return [row('Image', ...upload('image/png,image/jpeg,image/gif,image/webp', setImage)),
          h('input', { value: t.bg?.match(/url\("?([^")]+)"?\)/)?.[1] || '', placeholder: 'Or paste an image address', 'aria-label': 'Image address', onchange: e => setImage(e.target.value.trim()) })];
      case 'video':
        return [row('Video', ...upload('video/mp4,video/webm', u => set('video', u))),
          h('input', { value: t.video || '', placeholder: 'Or paste a video address (MP4 or WebM)', 'aria-label': 'Video address', onchange: e => set('video', e.target.value.trim()) })];
    }
  };
  const hints = {
    shader: 'Shaders draw a moving background with the graphics card, from the two colors and the accent.',
    image: 'The image covers the screen. An upload is stored right away, up to 20 MB.',
    video: 'The video covers the screen, stays muted, loops and pauses while the tab is hidden. An upload is stored right away, up to 20 MB.',
  };

  const sections = () => {
    const active = t.preset || (['base', 'accent', 'text', 'cardColor'].some(k => t[k]) ? '' : 'Midnight'); // no colors set: the default look
    presetButtons = Object.entries(PRESETS).map(([name, p]) => h('button', { type: 'button', class: 'preset', 'aria-pressed': String(active === name), onclick: () => applyPreset(name) },
      h('span', { class: 'pv', style: `background: radial-gradient(circle at 20% 0%, ${p.glow}, ${p.base} 90%)` },
        h('i', { style: 'background: ' + p.cardColor }), h('i', { style: 'background: ' + p.cardColor }), h('b', { style: 'background: ' + p.accent })), name));
    const swatches = ACCENTS.map(c => h('button', {
      type: 'button', class: 'swatch', style: '--c: ' + c, title: c, 'aria-label': 'Accent ' + c, 'aria-pressed': String((t.accent || ACCENTS[0]).toLowerCase() === c),
      onclick: () => {
        custom();
        set('accent', c);
        for (const s of swatches) s.setAttribute('aria-pressed', String(s.title === c));
      },
    }));
    const n = cols();
    return [
      sec('General',
        row('Name', h('input', { value: d.name, required: true, maxlength: 100, 'aria-label': 'Name', oninput: e => { d.name = e.target.value; updateNav(); } })),
        toggle('Anyone can view it without logging in', d.public, v => (d.public = v)),
        toggle('Viewers can use its buttons too (turn on, shut down…)', d.openControls, v => (d.openControls = v)),
        d.share && row('Who can see it', h('button', { type: 'button', onclick: shareDialog }, 'Choose…'))),
      sec('Grid',
        row('Columns', h('select', { 'aria-label': 'Columns', onchange: e => { setCols(+e.target.value); changed(); } },
          [...new Set([6, 8, 12, 16, 24, n])].sort((a, b) => a - b).map(c => h('option', { value: c, selected: c === n }, c + ' columns')))),
        slider('Row height', 'row', 40, 200, 80, ' px', 4),
        slider('Gap between widgets', 'gap', 0, 40, 12, ' px'),
        toggle('Show the grid while editing', t.showGrid !== 'no', v => set('showGrid', v ? '' : 'no'))),
      sec('Background',
        seg('Background', [['solid', 'Solid'], ['gradient', 'Gradient'], ['shader', 'Shader'], ['image', 'Image'], ['video', 'Video']], type, v => {
          type = v;
          fxFail = failToast;
          set('bgType', v);
          render();
        }),
        pv, background(), hints[type] && h('p', { class: 'hint' }, hints[type])),
      sec('Style',
        h('div', { class: 'presets', role: 'group', 'aria-label': 'Presets' }, presetButtons),
        row('Accent', h('div', { class: 'swatches' }, swatches,
          h('label', { class: 'plus', title: 'Any color' }, icon('plus', 14), h('input', {
            type: 'color', value: t.accent || ACCENTS[0], 'aria-label': 'Any accent color',
            oninput: e => {
              custom();
              set('accent', e.target.value);
              for (const s of swatches) s.setAttribute('aria-pressed', 'false');
            },
          })))),
        slider('Card opacity', 'cardOpacity', 0, 100, 72, ' %'),
        slider('Corner radius', 'radius', 0, 32, 16, ' px'),
        slider('Card blur', 'blur', 0, 40, 16, ' px'),
        row('Font', h('select', { 'aria-label': 'Font', onchange: e => set('font', e.target.value) },
          FONTS.map(([name, v]) => h('option', { value: v, selected: (t.font || FONTS[0][1]) === v }, name)),
          t.font && !FONTS.some(([, v]) => v === t.font) && h('option', { value: t.font, selected: true }, 'Custom')))),
      sec('Advanced',
        row('Text', chip('Text color', 'text', '#e9edf5')),
        row('Cards', chip('Card color', 'cardColor', '#121826')),
        h('textarea', { rows: 6, spellcheck: false, value: d.css || '', placeholder: 'Custom CSS for this dashboard', 'aria-label': 'Custom CSS', oninput: e => { d.css = e.target.value; changed(); } }),
        d.share && h('div', {}, h('button', { type: 'button', class: 'danger', onclick: deleteDashboard }, 'Delete dashboard'))),
    ];
  };

  const el = openPanel('settings', 'Dashboard settings', d.name, [], [
    h('p', { class: 'hint' }, cur.editing ? 'Saved when you press Done at the top.' : 'Changes preview live behind this panel.'),
    h('button', { type: 'button', onclick: () => { revert(); render(); } }, 'Reset'),
    h('button', { type: 'button', class: 'primary', onclick: () => cur.editing ? closePanel('done') : save() }, 'Done'),
  ], how => {
    fxFail = failToast;
    if (how === 'cancel' && !cur?.editing) revert();
  });
  const scroll = el.querySelector('.scroll');
  const render = () => {
    const top = scroll.scrollTop;
    scroll.replaceChildren(...sections());
    scroll.scrollTop = top;
    preview();
  };
  render();
}

// shareDialog sets which users see or change the dashboard, and for admins its owner. Saved at once.
async function shareDialog() {
  const d = cur.d;
  const [users, all] = await Promise.all([api(`/dashboards/${d.slug}/share`), me.admin ? api('/users') : []]);
  const pick = u => h('select', { name: u.name, 'aria-label': 'Access for ' + u.name },
    [['', u.all ? 'Sees it (all shared dashboards)' : 'No access'], ['view', 'Can view'], ['edit', 'Can view and change']]
      .map(([v, t]) => h('option', { value: v, selected: u.access === v }, t)));
  const rows = users.map(u => field(u.name, pick(u)));
  const owner = me.admin && h('select', {}, h('option', { value: '' }, 'Nobody: shared'),
    all.filter(u => !u.admin).map(u => h('option', { value: u.name, selected: u.name === d.owner }, u.name)));
  const box = modal('Who can see it', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const body = { users: Object.fromEntries(rows.map(r => r.querySelector('select')).map(s => [s.name, s.value])) };
      if (await attempt(() => api(`/dashboards/${d.slug}/share`, { method: 'PUT', body }), 'Saved') === undefined) return;
      if (owner) d.owner = owner.value; // saved with the dashboard when you press Done
      box.close();
    },
  }, h('p', { class: 'hint' }, d.owner ? `It belongs to ${d.owner === me.user ? 'you' : d.owner}. Admins see every dashboard.`
    : 'It is shared: users allowed to see all shared dashboards see it. Admins see every dashboard.'),
  owner && field('Owner', owner, 'The owner can always change it and choose who sees it. Applied when you press Done.'),
  rows.length ? rows : h('p', { class: 'hint' }, 'There are no other users to share it with.'),
  buttons(cancel(() => box), h('button', { class: 'primary' }, 'Save'))));
}

async function deleteDashboard() {
  if (!confirm(`Delete "${cur.d.name}"? This can't be undone.`)) return;
  if (await attempt(() => api('/dashboards/' + cur.d.slug, { method: 'DELETE' })) === undefined) return;
  closePanel();
  go('/');
}

// ---- settings

async function settingsDialog() {
  const body = h('div', {}, 'Loading…');
  const d = modal('Server settings', body, buttons(h('button', { class: 'primary', onclick: () => d.close() }, 'Close')));
  const fill = async () => {
    // imported late: they import this file
    const [{ backupsSection, availabilitySection }, users, { auditSection }, { historySection }] = await Promise.all([
      import('/static/backups.js'), import('/static/users.js'), import('/static/logs.js'), import('/static/history.js')]);
    body.replaceChildren(...await Promise.all([sourcesSection(fill), agentsSection(fill),
      users.usersSection(changed), users.loginsSection(changed), users.loginSection(changed), rulesSection(),
      historySection(), backupsSection(fill), availabilitySection(), auditSection()]));
  };
  // changed: users or login settings changed, so me may have too (logged out, login turned off or on).
  const changed = async () => {
    me = await api('/me').catch(() => ({}));
    if (!me.admin) {
      d.close();
      return route();
    }
    updateNav();
    await fill();
  };
  attempt(fill);
}

async function sourcesSection(fill) {
  const [list, mods] = await Promise.all([api('/instances'), api('/modules')]);
  const remove = async i => {
    if (confirm(`Remove the source ${i.name}?`) && await attempt(() => api('/instances/' + i.name, { method: 'DELETE' })) !== undefined) fill();
  };
  return h('section', {}, h('h3', {}, 'Server sources'),
    h('p', { class: 'hint' }, 'Modules running on this server. Each one is a feed that widgets can show.'),
    h('ul', { class: 'list' }, list.map(i => h('li', {},
      h('span', {}, i.name, ' ', h('small', {}, mods[i.module]?.name || i.module + ' (not installed)'),
        mods[i.module]?.blocked && h('span', { class: 'badge crashed', title: mods[i.module].blocked }, 'blocked')),
      h('button', { onclick: () => showLogs({ feed: 'server/' + i.name }) }, 'Logs'),
      h('button', { onclick: () => sourceDialog(i, mods, fill) }, 'Edit'),
      h('button', { onclick: () => remove(i) }, 'Remove')))),
    h('div', {}, h('button', { onclick: () => sourceDialog(null, mods, fill) }, 'Add source')));
}

const showLogs = async what => (await import('/static/logs.js')).logsDialog(what);

// capLine lists what a module can do, colored by risk, and the programs it needs.
const risks = { power: 'high', control: 'high', shell: 'critical', 'remote-desktop': 'critical' };
const capLine = m => m.capabilities?.length ? h('p', { class: 'hint' }, 'Can: ',
  m.capabilities.map(c => h('span', { class: 'badge ' + (risks[c] || ''), title: (risks[c] || 'normal') + ' risk' }, c)),
  m.requires?.length ? ' · needs ' + m.requires.join(', ') : '') : null;

// settingField builds the labelled input for a manifest setting with its saved value. When editing, secrets are
// not sent back and a blank one keeps the saved value, so they are neither filled in nor required.
function settingField(s, saved, editing) {
  const attrs = { name: s.key, required: s.required && !(s.secret && editing) };
  return field(s.label + (s.required ? ' *' : ''), s.options?.length
    ? h('select', attrs, h('option', { value: '' }, `Default (${s.options[0]})`), s.options.map(o => h('option', { value: o, selected: o === saved }, o)))
    : s.lines ? h('textarea', { ...attrs, rows: 6, spellcheck: false, value: saved || '' })
      : h('input', { ...attrs, value: (!s.secret && saved) || '', type: s.secret ? 'password' : 'text', placeholder: s.secret && editing ? 'Unchanged' : '' }),
  s.hint);
}
const readSettings = box => Object.fromEntries([...box.querySelectorAll('[name]')].map(i => [i.name, i.value]));

async function sourceDialog(inst, mods, fill) {
  const users = await api('/users').catch(() => []);
  const runAs = h('select', {}, h('option', { value: '' }, 'Full access'),
    users.map(u => h('option', { value: u.name, selected: u.name === inst?.runAs }, u.name + (u.admin ? ' (admin)' : ''))));
  const name = h('input', { value: inst?.name || '', required: true, pattern: '[a-z0-9][a-z0-9\\-]*', maxlength: 64, disabled: !!inst });
  const box = h('div', { class: 'settings' });
  const mod = h('select', { required: true, disabled: !!inst, onchange: () => showSettings() },
    Object.entries(mods).map(([id, m]) => h('option', { value: id, selected: inst?.module === id }, m.name)));
  let auto = !inst;
  name.addEventListener('input', () => (auto = false));
  const showSettings = () => {
    const m = mods[mod.value] || {};
    if (auto) name.value = mod.value;
    box.replaceChildren(...[m.description && h('p', { class: 'hint' }, m.description), capLine(m),
      m.blocked && h('p', { class: 'warn' }, "Can't run on this server: " + m.blocked),
      ...(m.settings || []).filter(s => s.role !== 'agent').map(s => settingField(s, inst?.settings?.[s.key], !!inst))].filter(Boolean));
  };
  showSettings();
  const d = modal(inst ? `Edit ${inst.name}` : 'Add a server source', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const settings = readSettings(box);
      if (await attempt(() => api('/instances/' + name.value, { method: 'PUT', body: { module: mod.value, settings, runAs: runAs.value } }), 'Saved') === undefined) return;
      d.close();
      fill();
    },
  }, field('Module', mod), field('Name', name, 'Lowercase letters, digits and dashes. Its feed is server/<name>.'), box,
  field('Runs as', runAs, 'What the module may do through the API: as a user, only what that user may see and press; full access reads every feed and presses every button. Its actions show in the audit log either way.'),
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
}

async function agentsSection(fill) {
  const list = await api('/agents');
  const remove = async a => {
    if (confirm(`Remove the agent ${a.name}? Its token stops working.`) && await attempt(() => api('/agents/' + a.name, { method: 'DELETE' })) !== undefined) fill();
  };
  return h('section', {}, h('h3', {}, 'Agents'),
    h('p', { class: 'hint' }, 'Other machines that run modules and stream them to this server.'),
    h('ul', { class: 'list' }, list.map(a => h('li', {},
      h('span', {}, h('i', { class: 'dot' + (a.online ? ' on' : '') }), a.name, ' ', agentSummary(a)),
      h('button', { onclick: () => showLogs({ agent: a.name, modules: a.modules }) }, 'Logs'),
      h('button', { onclick: () => agentConfigDialog(a, fill) }, 'Configure'),
      h('button', { onclick: () => remove(a) }, 'Remove')))),
    h('div', {}, h('button', { onclick: () => agentDialog(fill) }, 'Add agent')));
}

const duration = s => {
  const d = Math.floor(s / 86400), hr = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
  return d ? `${d} d ${hr} h` : hr ? `${hr} h ${m} min` : `${m} min`;
};
// modList is the modules list of an agent's info (it comes from the agent), or null when there is none.
const modList = l => Array.isArray(l) ? l.filter(m => m && typeof m === 'object') : null;
const modText = m => `${[m.id, m.version].filter(Boolean).join(' ')} (${[m.status, m.restarts > 0 && m.restarts + ' restarts', m.error].filter(Boolean).join(', ')})`;

// agentSummary is an agent's line in the list: address and traffic, then version, uptime and module health from its latest info.
function agentSummary(a) {
  if (!a.online) return h('small', {}, ['offline', a.note, a.since && 'since ' + new Date(a.since * 1000).toLocaleString()].filter(Boolean).join(' · '));
  const i = a.info || {}, mods = modList(i.modules);
  const bad = ['crashed', 'blocked'].map(st => [st, mods?.filter(m => m.status === st).length]).filter(([, n]) => n > 0);
  const more = [i.version && (/^\d/.test(i.version) ? 'v' : '') + i.version, typeof i.agentUptime === 'number' && 'up ' + duration(i.agentUptime),
    mods && `${mods.length} module${mods.length === 1 ? '' : 's'}`].filter(Boolean);
  return [h('small', {}, ['online', a.address, !mods && (a.modules.filter(m => m !== 'agent').join(', ') || 'no modules'),
    bytes(a.received) + ' received'].filter(Boolean).join(' · ')),
  more.length > 0 && [h('br'), h('small', {}, more.join(' · '), bad.map(([st, n]) => [' · ', h('span', { class: 'crashed' }, `${n} ${st}`)]))]];
}

// agentValue makes a value of the agent module's data readable.
function agentValue(k, v) {
  if (typeof v === 'number' && (k === 'uptime' || k === 'agentUptime')) return duration(v);
  if (typeof v === 'number' && (k === 'sent' || k === 'received')) return bytes(v);
  if (k === 'fields' && v === null) return 'the default fields';
  if (k === 'modules' && Array.isArray(v)) return modList(v).map(modText).join('; ');
  return v;
}

// agentConfigDialog chooses what the agent reports about itself, turns its modules on or off and edits their settings;
// the server sends them to the agent.
async function agentConfigDialog(a, fill) {
  const [c, f] = await attempt(() => Promise.all([api(`/agents/${a.name}/config`), api(`/agents/${a.name}/fields`)])) || [];
  if (!c) return;
  const defaults = f.available.filter(x => x.default).map(x => x.key);
  const picks = f.available.map(x => h('label', { class: 'check' },
    h('input', { type: 'checkbox', value: x.key, checked: (f.fields || defaults).includes(x.key) }), x.label));
  const picked = () => picks.filter(l => l.firstChild.checked).map(l => l.firstChild.value);
  const pickBox = h('div', { class: 'picks', role: 'group', 'aria-label': 'Fields to send', hidden: f.fields === null }, picks);
  const useDefault = h('input', { type: 'checkbox', checked: f.fields === null, onchange: () => (pickBox.hidden = useDefault.checked) });
  const every = h('input', {
    type: 'number', min: 0, max: 86400, step: 1, required: true, value: f.every,
    oninput: e => e.target.setCustomValidity(e.target.value > 0 && e.target.value < 5 ? 'Use 0, or 5 seconds or more.' : ''),
  });
  const labels = new Map(f.available.map(x => [x.key, x.label]));
  const answer = h('div', { class: 'answer', 'aria-live': 'polite' });
  const ask = h('button', {
    type: 'button', onclick: async () => {
      ask.disabled = true;
      const r = await attempt(() => api(`/agents/${a.name}/info`, { method: 'POST', body: useDefault.checked ? undefined : { fields: picked() } }));
      ask.disabled = false;
      if (r && typeof r === 'object') answer.replaceChildren(kv(Object.fromEntries(Object.entries(r).map(([k, v]) => [labels.get(k) || k, agentValue(k, v)]))));
    },
  }, 'Ask now');
  const status = new Map((modList(a.info?.modules) || []).map(m => [m.id, m]));
  const label = ([id, m]) => m.manifest?.name || id;
  const rows = Object.entries(c.modules || {}).sort((x, y) => label(x).localeCompare(label(y))).map(([id, m]) => {
    const on = h('input', { type: 'checkbox', checked: !m.disabled });
    const only = h('input', { value: (m.fields || []).join(', '), placeholder: 'Everything' });
    const st = status.get(id) || {}, version = st.version || m.manifest?.version;
    // the agent module's data is chosen under Agent data; hidden, its row still saves its config unchanged
    const box = h('fieldset', { hidden: id === 'agent' },
      h('legend', {}, label([id, m]), version && h('span', { class: 'badge' }, version),
        st.status && h('span', { class: 'badge' + ({ crashed: ' crashed', blocked: ' crashed', disabled: ' disabled' }[st.status] || '') }, st.status)),
      id !== 'agent' && m.manifest && capLine(m.manifest),
      (st.status === 'crashed' || st.status === 'blocked') && st.error && h('p', { class: 'warn' }, st.error),
      h('label', { class: 'check' }, on, 'On'),
      m.manifest ? (m.manifest.settings || []).filter(s => s.role !== 'server').map(s => settingField(s, m.settings?.[s.key], true))
        : h('p', { class: 'hint' }, 'To show its settings, the agent must be online, or this module installed on the server.'),
      field('Only send these fields', only, 'Top-level keys of its messages, separated by commas. Empty sends everything.'));
    return { id, m, on, box, only };
  });
  const put = (what, body) => api(`/agents/${a.name}/${what}`, { method: 'PUT', body });
  const d = modal(`Configure ${a.name}`, h('form', {
    onsubmit: async e => {
      e.preventDefault();
      // without a manifest the form shows no settings, so the saved ones are sent back unchanged
      const modules = Object.fromEntries(rows.map(({ id, m, on, box, only }) =>
        [id, { disabled: !on.checked, settings: m.manifest ? readSettings(box) : m.settings || {}, fields: only.value.split(',').map(k => k.trim()).filter(Boolean) }]));
      const body = { fields: useDefault.checked ? null : picked(), every: +every.value };
      if (await attempt(async () => {
        await put('config', { modules });
        return put('fields', body).catch(err => { throw new Error('Module settings saved, but not the agent data: ' + err.message); });
      }, 'Saved') === undefined) return;
      d.close();
      fill();
    },
  }, h('p', {}, h('i', { class: 'dot' + (c.online ? ' on' : '') }),
    c.online ? 'Online. Changes apply right away.' : 'Offline. Changes apply as soon as it is online.'),
  h('fieldset', {}, h('legend', {}, 'Agent data'),
    h('p', { class: 'hint' }, 'What the agent reports about itself on its agent feed.'),
    h('label', { class: 'check' }, useDefault, 'Use the default fields'), pickBox,
    field('Send every (seconds)', every, "0 means only when a module's status changes, or on request."),
    h('div', {}, ask), answer),
  rows.map(r => r.box), rows.every(r => r.id === 'agent') && h('p', { class: 'hint' }, 'No modules yet. The agent reports them when it connects.'),
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
}

function agentDialog(fill) {
  const name = h('input', { required: true, pattern: '[a-z0-9][a-z0-9\\-]*', maxlength: 64 });
  const d = modal('Add agent', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const a = await attempt(() => api('/agents', { method: 'POST', body: { name: name.value } }));
      if (!a) return;
      fill();
      e.target.replaceWith(h('div', { class: 'settings' },
        h('p', {}, 'On that machine, unpack unidash.tar.gz and run this in its folder:'),
        h('textarea', { class: 'cmd', readOnly: true, rows: 3, value: `sudo ./install.sh agent ${location.origin} ${a.token}${a.pin ? ' ' + a.pin : ''}`, onfocus: ev => ev.target.select() }),
        h('p', { class: 'hint' }, 'The token is shown only once. If you lose it, remove the agent and add it again.'),
        buttons(h('button', { class: 'primary', onclick: () => d.close() }, 'Done'))));
    },
  }, field('Name', name, 'Like gaming-pc: lowercase letters, digits and dashes.'), buttons(cancel(() => d), h('button', { class: 'primary' }, 'Create'))));
}

async function rulesSection() {
  const r = await api('/rules');
  const MB = 1 << 20, GB = 1 << 30;
  const num = (v, attrs, unit = MB) => h('input', { type: 'number', min: 0, step: 'any', value: +(v / unit).toFixed(3), required: true, ...attrs });
  const rate = num(r.maxRate), msg = num(r.maxMessage, { min: 0.001, max: 64 }), keep = num(r.maxKeep), logdb = num(r.maxLogDB, {}, GB);
  const read = h('input', { type: 'checkbox', checked: r.agentRead });
  return h('section', {}, h('h3', {}, 'Rules'),
    h('p', { class: 'hint' }, 'Failsafe limits for agents. Within them, data is sent the moment a module prints it.'),
    h('form', {
      onsubmit: e => {
        e.preventDefault();
        const body = { maxRate: Math.round(rate.value * MB), maxMessage: Math.round(msg.value * MB), maxKeep: Math.round(keep.value * MB),
          maxLogDB: Math.round(logdb.value * GB), agentRead: read.checked };
        attempt(() => api('/rules', { method: 'PUT', body }), 'Rules saved');
      },
    },
    field('Upload limit per agent (MB/s)', rate, '0 means unlimited. Agents over it are slowed down, not cut off.'),
    field('Largest message (MB)', msg, 'Bigger messages are dropped and shown as an error.'),
    field('Recent data kept per feed (MB)', keep, 'Sent to a widget when it opens. Modules also set how many messages they keep.'),
    field('Log storage limit (GB)', logdb, 'Disk space for stored history, such as logs. The oldest goes first. 0 means no limit. Default 2.'),
    h('label', { class: 'check' }, read, "Agents' modules can read and refresh other machines' data"),
    buttons(h('button', { class: 'primary' }, 'Save rules'))));
}

const prim = v => v === null || typeof v !== 'object';
// kv shows an object as a key/value list: primitives as text, lists of primitives comma-joined, anything else as compact JSON.
function kv(data) {
  return h('dl', { class: 'kv' }, Object.entries(data).map(([k, v]) => [h('dt', {}, k),
    h('dd', {}, prim(v) ? String(v) : Array.isArray(v) && v.every(prim) ? v.map(String).join(', ') : h('code', {}, JSON.stringify(v)))]));
}

// The fallback widget for modules without a widget.js: shows the latest message.
customElements.define('w-json', class extends HTMLElement {
  push(data) {
    this.replaceChildren(data && typeof data === 'object' && !Array.isArray(data) ? kv(data)
      : h('pre', {}, typeof data === 'string' ? data : JSON.stringify(data, null, 2)));
  }
});

me = await api('/me').catch(() => me);
route();
