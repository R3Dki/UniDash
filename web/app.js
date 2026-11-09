// Dashboard web UI: the dashboard list, live widgets, edit mode and admin settings.
// Widgets are custom elements from each module's widget.js; they can import h and addStyle from here.

const main = document.getElementById('main');
const bar = document.getElementById('bar');
let me = {}; // GET /api/me: { user, admin, edit, noLogin, autoLogin }
let cur = null; // the open dashboard: { d, grid, es, editing }
let barItems = []; // the page's own top bar items, kept to redraw the bar when me changes

// h('a', {href, onclick}, 'text', child, [more]) builds an element.
export function h(tag, attrs = {}, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false) continue;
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
  cur?.es?.close();
  cur = null;
  const m = location.pathname.match(/^\/d\/([a-z0-9-]+)$/);
  try {
    await (m ? openDashboard(m[1]) : showHome());
  } catch (e) {
    document.body.className = '';
    topbar(h('a', { href: '/', onclick: link }, '← All dashboards'));
    main.replaceChildren(h('p', { class: 'empty' }, e.message));
    if (e.status === 401) loginDialog();
  }
}

function topbar(...items) {
  barItems = items;
  const right = [me.admin && h('button', { onclick: settingsDialog }, 'Settings'),
    !me.noLogin && (me.user
      ? [h('button', { onclick: accountDialog, title: 'Your account' }, me.user), h('button', { onclick: logout }, 'Log out')]
      : h('button', { onclick: loginDialog }, 'Log in'))];
  bar.replaceChildren(...[items, h('span', { class: 'spacer' }), right].flat(Infinity).filter(Boolean));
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
    h('p', { class: 'hint' }, 'Only on a device you trust on your home network. Anyone using this device gets your access until an admin removes it under Settings → Signed-in devices.')],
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

// ---- dashboard list

async function showHome() {
  document.body.className = 'home';
  document.title = 'Dashboards';
  applyTheme({}, '');
  topbar(h('h1', {}, 'Dashboards'));
  const list = await api('/dashboards');
  main.replaceChildren(h('div', { class: 'boards' },
    list.map(d => h('a', { class: 'board', href: '/d/' + d.slug, onclick: link }, d.name,
      h('small', {}, [d.owner && (d.owner === me.user ? 'yours' : d.owner + "'s"), !d.public && 'private'].filter(Boolean).join(' · ')))),
    me.create && h('button', { class: 'board add', onclick: newDashboard }, '+ New dashboard')));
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

// ---- a dashboard

function applyTheme(t, css) {
  const hex = t.cardColor || '#141821';
  const rgb = [1, 3, 5].map(i => parseInt(hex.slice(i, i + 2), 16)).join(' ');
  const px = v => v && v + 'px';
  const vars = {
    '--bg': t.bg, '--accent': t.accent, '--text': t.text, '--font': t.font,
    '--card': (t.cardColor || t.cardOpacity) && `rgb(${rgb} / ${(t.cardOpacity ?? 70) / 100})`,
    '--blur': px(t.blur), '--radius': px(t.radius), '--gap': px(t.gap), '--row': px(t.row),
  };
  for (const [k, v] of Object.entries(vars)) v ? document.documentElement.style.setProperty(k, v) : document.documentElement.style.removeProperty(k);
  document.getElementById('custom').textContent = css || '';
}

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
  cur?.es?.close();
  cur = { d, editing: false };
  document.title = d.name;
  applyTheme(d.theme, d.css);
  cur.grid = h('div', { class: 'grid' });
  for (const w of [...d.widgets].sort((a, b) => a.y - b.y || a.x - b.x)) cur.grid.append(card(w));
  main.replaceChildren(cur.grid);
  if (!d.widgets.length) main.append(h('p', { class: 'empty' }, d.edit ? 'This dashboard is empty. Press Edit, then Add widget.' : 'Nothing here yet.'));
  setEditing(false);
  connect();
}
const reload = () => cur && openDashboard(cur.d.slug);

function setEditing(on) {
  cur.editing = on;
  document.body.className = on ? 'dash editing' : 'dash';
  const { d } = cur;
  topbar(h('a', { href: '/', onclick: link, 'aria-label': 'All dashboards', title: 'All dashboards' }, '←'), h('h1', {}, d.name),
    d.edit && !on && h('button', { onclick: () => setEditing(true) }, 'Edit'),
    on && [h('button', { onclick: () => widgetDialog() }, 'Add widget'), h('button', { onclick: dashboardDialog }, 'Dashboard settings'),
      h('button', { onclick: reload }, 'Cancel'), h('button', { class: 'primary', onclick: save }, 'Done')]);
  for (const c of cur.grid.children) c.tabIndex = on ? 0 : -1;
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
      h('h2', {}, name),
      cur.d.canControl && mod.interval > 0 && !w.feed.startsWith('*/') &&
        h('button', { class: 'icon', 'aria-label': 'Refresh', title: 'Refresh', onclick: () => refreshWidget(w) }, '⟳'),
      h('button', { class: 'icon edit-only', 'aria-label': 'Edit widget', title: 'Edit', onclick: () => widgetDialog(w) }, '✎'),
      h('button', { class: 'icon edit-only', 'aria-label': 'Remove widget', title: 'Remove', onclick: () => removeWidget(w) }, '✕')),
    h('div', { class: 'body' }, el),
    status,
    h('div', { class: 'resize edit-only', 'aria-hidden': 'true' }));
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
  for (const c of cur.grid.children) byFeed.set(c.w.feed, [...(byFeed.get(c.w.feed) || []), c]);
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

function fits(n) {
  return n.x >= 0 && n.y >= 0 && n.w >= 1 && n.h >= 1 && n.x + n.w <= 12 && n.h <= 50 &&
    cur.d.widgets.every(o => o.id === n.id || !overlaps(o, n));
}

function tryPlace(c, n) {
  if (!fits(n)) return;
  Object.assign(c.w, n);
  place(c);
}

function freeSpot(w, hgt) {
  for (let y = 0; ; y++) for (let x = 0; x + w <= 12; x++) if (fits({ id: '', x, y, w, h: hgt })) return { x, y };
}

// Drag a card to move it, drag its corner to resize. With the keyboard: arrows move, Shift+arrows resize.
function makeMovable(c) {
  c.addEventListener('pointerdown', e => {
    if (!cur.editing || e.button !== 0 || e.target.closest('button, input, select, textarea, a') ||
      matchMedia('(max-width: 700px)').matches) return;
    e.preventDefault();
    const resize = e.target.classList.contains('resize');
    const cs = getComputedStyle(cur.grid);
    const gap = parseFloat(cs.columnGap) || 0;
    const cw = (cur.grid.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight) + gap) / 12;
    const rh = parseFloat(cs.gridAutoRows) + gap;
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

async function widgetDialog(w) {
  const feeds = await attempt(() => api('/feeds'));
  if (!feeds) return;
  if (!feeds.length) return toast('There is no data yet. Add a source or an agent under Settings first.', true);
  const sel = h('select', { required: true },
    feeds.map(f => h('option', { value: f.id, selected: w?.feed === f.id }, f.label + (f.online ? '' : ' (offline)'))));
  const title = h('input', { value: w?.title || '', maxlength: 100, placeholder: 'Default: the module name' });
  const d = modal(w ? 'Edit widget' : 'Add widget', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const f = feeds.find(x => x.id === sel.value);
      cur.d.modules[f.module] = f.manifest || {};
      await loadWidgets({ [f.module]: cur.d.modules[f.module] });
      if (w) {
        Object.assign(w, { feed: f.id, module: f.module, title: title.value.trim() });
        [...cur.grid.children].find(c => c.w === w)?.replaceWith(card(w));
      } else {
        const [sw, sh] = f.manifest?.size || [4, 2];
        const nw = { id: Math.random().toString(36).slice(2, 10), feed: f.id, module: f.module, title: title.value.trim(), w: sw, h: sh, ...freeSpot(sw, sh) };
        cur.d.widgets.push(nw);
        const c = card(nw);
        c.status.textContent = 'Press Done to start showing data';
        cur.grid.append(c);
        main.querySelector('.empty')?.remove();
      }
      d.close();
    },
  }, field('Data', sel), field('Title', title), buttons(cancel(() => d), h('button', { class: 'primary' }, w ? 'Apply' : 'Add'))));
}

function removeWidget(w) {
  cur.d.widgets = cur.d.widgets.filter(x => x !== w);
  [...cur.grid.children].find(c => c.w === w)?.remove();
}

async function save() {
  const { slug, name, public: pub, openControls, theme, css, widgets, owner } = cur.d;
  const body = { name, public: pub, openControls, theme, css, owner, widgets: widgets.map(({ module, ...w }) => w) };
  if (await attempt(() => api('/dashboards/' + slug, { method: 'PUT', body }), 'Saved') !== undefined) reload();
}

function dashboardDialog() {
  const d = cur.d, t = d.theme;
  const set = (k, v) => { t[k] = v; applyTheme(t, d.css); };
  const input = (k, attrs) => h('input', { value: t[k] ?? '', oninput: e => set(k, e.target.value), ...attrs });
  const range = (k, min, max, def) => input(k, { type: 'range', min, max, value: t[k] ?? def });
  const color = (k, def) => input(k, { type: 'color', value: t[k] || def });
  const bg = input('bg', { placeholder: '#101820, a CSS gradient, or url(...)' });
  const upload = h('input', {
    type: 'file', accept: 'image/png,image/jpeg,image/gif,image/webp', 'aria-label': 'Upload a background image',
    onchange: async e => {
      const file = e.target.files[0];
      if (!file || await attempt(() => api(`/dashboards/${d.slug}/background`, { method: 'PUT', body: file }), 'Image uploaded') === undefined) return;
      bg.value = `url("/api/dashboards/${d.slug}/background?v=${Date.now()}") center / cover`;
      set('bg', bg.value);
    },
  });
  const css = h('textarea', { rows: 6, value: d.css || '', spellcheck: false, oninput: e => { d.css = e.target.value; applyTheme(t, d.css); } });
  modal('Dashboard settings', h('form', { method: 'dialog' },
    field('Name', h('input', { value: d.name, required: true, maxlength: 100, oninput: e => (d.name = e.target.value) })),
    h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: d.public, onchange: e => (d.public = e.target.checked) }),
      'Anyone can view it without logging in'),
    h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: d.openControls, onchange: e => (d.openControls = e.target.checked) }),
      'Viewers can use its buttons too (turn on, shut down…)'),
    h('fieldset', {}, h('legend', {}, 'Look'),
      field('Background', bg, 'Any CSS background, or upload an image below'), upload,
      h('div', { class: 'cols' }, field('Accent', color('accent', '#5aa9ff')), field('Text', color('text', '#e8ecf3')), field('Cards', color('cardColor', '#141821'))),
      field('Card opacity', range('cardOpacity', 0, 100, 70)),
      field('Card blur', range('blur', 0, 40, 12)),
      field('Corner radius', range('radius', 0, 40, 14)),
      field('Gap', range('gap', 0, 40, 12)),
      field('Row height', range('row', 40, 200, 80)),
      field('Font', input('font', { placeholder: 'system-ui, sans-serif' })),
      field('Custom CSS', css)),
    d.share && h('fieldset', {}, h('legend', {}, 'Who can see it'),
      h('p', { class: 'hint' }, d.owner ? `It belongs to ${d.owner === me.user ? 'you' : d.owner}. Admins see every dashboard.`
        : 'It is shared: users allowed to see all shared dashboards see it. Admins see every dashboard.'),
      h('button', { type: 'button', onclick: shareDialog }, 'Choose who can see it')),
    h('p', { class: 'hint' }, 'Changes are saved when you press Done.'),
    buttons(d.share && h('button', { type: 'button', class: 'danger', onclick: deleteDashboard }, 'Delete dashboard'), h('button', { class: 'primary' }, 'Close'))));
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
  }, owner && field('Owner', owner, 'The owner can always change it and choose who sees it. Applied when you press Done.'),
  rows.length ? rows : h('p', { class: 'hint' }, 'There are no other users to share it with.'),
  buttons(cancel(() => box), h('button', { class: 'primary' }, 'Save'))));
}

async function deleteDashboard() {
  if (!confirm(`Delete "${cur.d.name}"? This can't be undone.`)) return;
  if (await attempt(() => api('/dashboards/' + cur.d.slug, { method: 'DELETE' })) === undefined) return;
  document.querySelector('dialog')?.close();
  go('/');
}

// ---- settings

async function settingsDialog() {
  const body = h('div', {}, 'Loading…');
  const d = modal('Settings', body, buttons(h('button', { class: 'primary', onclick: () => d.close() }, 'Close')));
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
    topbar(...barItems);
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
        h('p', {}, 'On that machine, unpack dashboard.tar.gz and run this in its folder:'),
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
