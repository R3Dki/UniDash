// UniDash web UI: the dashboard list, live widgets, the menu, edit mode and settings.
// Widgets are custom elements from each module's widget.js. They build their inputs and outputs from ui.js, the
// standard elements; h, addStyle and icon are still exported here for the widgets that import them from app.js.

import * as ui from './ui.js';
import { h, icon, field } from './ui.js';
import { modData } from './layout-data.js';
import { fold, find, plan, leaves } from './settings-search.js';
export { h, addStyle, icon, fill, field } from './ui.js';

const main = document.getElementById('main');
const bar = document.getElementById('bar');
const bgfx = document.getElementById('bgfx');
let me = {}; // GET /api/me: { user, admin, edit, create, noLogin, autoLogin }
let cur = null; // the open dashboard: { d, grid, es, editing, time, range, vars, choices, tools }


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

export const toast = (msg, bad) => ui.toast(msg, { tone: bad ? 'bad' : undefined });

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
  const d = h('dialog', { class: 'modal', onclose: () => ui.leave(d) }, h('h2', {}, title), ...content); // leave: once it has faded out
  document.body.append(d);
  d.showModal();
  return d;
}

// searchSettings returns the search bar of a settings page whose content is root (docs/dashboards.md, Finding a
// setting): typing hides the sections, fields and list rows that don't match and marks the words that do. It reads the
// page again whenever it changes, so sections that draw themselves again stay filtered. A form with fewer than min
// fields gets no bar. The matching is settings-search.js's.
const SEARCH_GROUP = new Set(['SECTION', 'FORM', 'FIELDSET', 'UL', 'OL']), SEARCH_DIV = new Set(['', 'settings', 'widget-options', 'ui-col', 'presets']);
const SEARCH_SKIP = new Set(['SELECT', 'OPTION', 'TEXTAREA', 'SCRIPT', 'STYLE', 'DATALIST', 'svg']);
const searchText = el => [...el.childNodes].map(n => n.nodeType === 3 ? n.data : n.nodeType !== 1 || SEARCH_SKIP.has(n.tagName) ? ''
  : ['aria-label', 'placeholder', 'title'].map(a => n.getAttribute(a) || '').join(' ') + ' ' + searchText(n)).join(' ');
function searchTree(el) {
  const node = { el, text: '', kids: [] };
  let head = false, lead = true;
  for (const c of el.children) {
    if (c.hidden) continue;
    if (!head && /^(H[2-4]|LEGEND)$/.test(c.tagName)) head = true;
    else if (head && lead && c.matches('p.hint')) lead = true; // the section's description counts as its heading
    else {
      lead = false;
      node.kids.push(c.matches('.buttons') ? { el: c, keep: true } : SEARCH_GROUP.has(c.tagName) || c.tagName === 'DIV' && SEARCH_DIV.has(c.className) ? searchTree(c)
        : { el: c, text: searchText(c), pair: c.matches('p.hint') && node.kids.length > 0 });
      continue;
    }
    node.text += searchText(c) + ' ';
  }
  return node;
}
function searchSettings(root, { min = 0 } = {}) {
  const input = h('input', { type: 'search', placeholder: 'Search settings', 'aria-label': 'Search settings', 'aria-keyshortcuts': '/ Control+F', autocomplete: 'off', spellcheck: false,
    oninput: () => apply(),
    onkeydown: e => {
      if (e.key !== 'Escape' || !input.value) return; // an empty one lets Esc close the page
      e.preventDefault();
      e.stopPropagation();
      input.value = '';
      apply();
    } });
  const note = h('p', { class: 'hint', 'aria-live': 'polite' });
  const bar = h('div', { class: 'ss-bar', role: 'search' }, h('label', { class: 'search' }, icon('search'), input), note);
  const seen = new MutationObserver(() => apply());
  const apply = () => {
    seen.disconnect(); // its own changes aren't news
    for (const m of root.querySelectorAll('mark.ss-mark')) {
      const p = m.parentNode;
      m.replaceWith(m.textContent);
      p.normalize();
    }
    const tree = searchTree(root);
    bar.hidden = leaves(tree) < min;
    const q = bar.hidden ? '' : fold(input.value.trim());
    plan(tree, q);
    const walk = n => n.kids?.forEach(k => { k.el.toggleAttribute('data-ss-hide', !k.show); walk(k); });
    walk(tree);
    const n = tree.kids.filter(k => k.show && !k.keep).length;
    note.textContent = !q ? '' : n ? `${n} ${n === 1 ? 'match' : 'matches'}` : 'No settings match';
    if (q) {
      const texts = [], w = document.createTreeWalker(root, NodeFilter.SHOW_TEXT, { acceptNode: t => t.parentElement.closest('select, textarea, script, style') ? 2 : 1 });
      while (w.nextNode()) texts.push(w.currentNode);
      for (const t of texts) {
        const at = find(t.data, q);
        if (!at.length) continue;
        let end = 0;
        const parts = [];
        for (const [a, b] of at) parts.push(t.data.slice(end, a), h('mark', { class: 'ss-mark' }, t.data.slice(a, b))), end = b;
        parts.push(t.data.slice(end));
        t.replaceWith(...parts.filter(p => p !== ''));
      }
    }
    seen.observe(root, { childList: true, subtree: true });
  };
  apply();
  return bar;
}
// / or Ctrl+F focuses the search bar of the settings page in front.
addEventListener('keydown', e => {
  const ctrlF = (e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey && e.key === 'f';
  if (!ctrlF && (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey || e.target.closest?.('input, textarea, select') || e.target.isContentEditable)) return;
  const top = [...document.querySelectorAll('dialog[open]')].pop();
  const bar = top ? top.querySelector(':scope > .ss-bar') : document.querySelector('.side-panel:not(.leaving) > .ss-bar');
  if (!bar || bar.hidden) return;
  e.preventDefault();
  const input = bar.querySelector('input');
  input.focus();
  input.select();
});

export const buttons = (...b) => h('div', { class: 'buttons' }, ...b);
export const cancel = d => h('button', { type: 'button', onclick: () => d().close() }, 'Cancel');
export const bytes = n => n < 1024 ? n + ' B' : n < 1 << 20 ? (n / 1024).toFixed(1) + ' KB'
  : n < 1 << 30 ? (n / (1 << 20)).toFixed(1) + ' MB' : (n / (1 << 30)).toFixed(2) + ' GB';

// ---- navigation

export function link(e) {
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
  const m = location.pathname.match(/^\/d\/([a-z0-9-]+)$/), play = location.pathname.match(/^\/play\/([a-z0-9-]+)$/), snap = location.pathname.match(/^\/s\/([\w-]+)$/);
  if (!snap && document.documentElement.classList.contains('snapshot')) return location.reload(); // its API answers are frozen
  const kiosk = new URLSearchParams(location.search).has('kiosk'); // organize.js: no menu button, bar or idle cursor
  document.documentElement.classList.toggle('kiosk', kiosk);
  try {
    if (kiosk) await import('/static/organize.js');
    await (m ? openDashboard(m[1]) : snap ? openSnapshot(snap[1]) : play ? (await import('/static/organize.js')).play(play[1])
      : location.pathname === '/explore' ? showExplore() : /^\/oncall(\/|$)/.test(location.pathname) ? showOnCall()
      : /^\/slo(\/|$)/.test(location.pathname) ? showSLO() : /^\/incidents(\/|$)/.test(location.pathname) ? showIncidents()
      : location.pathname === '/reports' ? showReports() : location.pathname === '/fleet' ? showFleet() : showHome());
  } catch (e) {
    document.body.className = 'home';
    bar.hidden = true;
    applyTheme({}, '');
    updateNav();
    main.replaceChildren(h('div', { class: 'empty' }, h('p', {}, e.message), h('a', { href: '/dashboards', onclick: link }, 'All dashboards')));
    if (e.status === 401) loginDialog();
  }
}

// refresh reloads who is logged in and redraws the page.
async function refresh() {
  me = await api('/me').catch(() => ({}));
  showInvites();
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
      const r = await attempt(() => api('/login', { method: 'POST', body }));
      if (r === undefined) return;
      d.close();
      if (r?.step) (await import('/static/twofa.js')).loginStep(r, body.remember, refresh); // a code first (totp.go)
      else refresh();
    },
  }, me.sso && [h('button', { type: 'button', class: 'primary', onclick: () => location.assign('/login/oidc?next=' + encodeURIComponent(location.pathname)) }, me.sso),
    me.adminPasswordsOnly && h('p', { class: 'hint' }, 'Passwords are for administrators only.')],
  field('Username', user), field('Password', pw),
  me.autoLogin && [h('label', { class: 'check' }, remember, 'Log in automatically on this device'),
    h('p', { class: 'hint' }, 'Only on a device you trust on your home network. Anyone using this device gets your access until an admin removes it under Server settings → Signed-in devices.')],
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Log in'))));
  d.classList.add('login');
}

async function logout() {
  await attempt(() => api('/logout', { method: 'POST' }));
  try { // the assistant's transcripts: the next person in this tab doesn't see them
    for (const k of Object.keys(sessionStorage)) if (k.startsWith('unidash-assistant')) sessionStorage.removeItem(k);
  } catch { /* storage off */ }
  if (document.querySelector('.as-panel, w-assistant')) location.reload(); // an open chat holds its transcript too
  else refresh();
}

async function accountDialog() {
  const invites = me.invites ? await api('/me/invites').catch(() => []) : [];
  const answer = async (x, accept) => {
    if (await attempt(() => api('/me/invites/' + x.org, { method: 'POST', body: { accept } }), accept ? `You're in ${x.orgName}` : 'Declined') === undefined) return;
    d.close();
    await refresh();
    showInvites();
  };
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
  }, h('p', { class: 'hint' }, `Logged in as ${me.user}.`),
  invites.length > 0 && [h('h3', {}, 'Invitations'), h('ul', { class: 'list' }, invites.map(x => h('li', {},
    h('span', {}, x.orgName, ' ', h('small', {}, `from ${x.by}${x.admin ? ', as an administrator' : ''}`)),
    h('button', { type: 'button', onclick: () => answer(x, true) }, 'Accept'), h('button', { type: 'button', onclick: () => answer(x, false) }, 'Decline'))))],
  me.sso && [h('h3', {}, 'Single sign-on'), me.ssoLinked ? h('p', { class: 'hint' }, 'Your account is linked: you can log in with single sign-on.')
    : [h('p', { class: 'hint' }, 'Link your account to log in with single sign-on as well. You log in there as yourself, with the same name.'),
      h('button', { type: 'button', onclick: () => location.assign('/login/oidc?link=1&next=' + encodeURIComponent(location.pathname)) }, 'Link single sign-on')]],
  h('h3', {}, 'Two-factor login'), h('p', { class: 'hint' }, me.twoFactor ? 'On: logging in asks for a code from your phone.' : 'Off. With it on, logging in also asks for a code from an app on your phone.'),
  h('button', { type: 'button', onclick: async () => { d.close(); (await import('/static/twofa.js')).manage2FA(); } }, me.twoFactor ? 'Manage two-factor login' : 'Set up two-factor login'),
  h('h3', {}, 'Change password'),
  field('Current password', old), field('New password', nw, 'At least 8 characters'),
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Change password'))));
}

// showInvites shows a bar while invitations to organizations wait for an answer, which Your account gives.
function showInvites() {
  document.getElementById('invites')?.remove();
  if (!me.invites) return;
  document.body.append(h('div', { id: 'invites', role: 'status' }, me.invites === 1 ? 'An organization invites you to join it.' : `${me.invites} organizations invite you to join them.`,
    h('button', { onclick: () => { document.getElementById('invites')?.remove(); accountDialog(); } }, 'See invitations')));
}

// ---- the menu: a pill at the bottom left that shows while the mouse moves, and the drawer it opens

const pill = h('button', { id: 'pill', type: 'button', title: 'Menu', 'aria-haspopup': 'dialog', onclick: openDrawer });
main.before(pill);

// updateNav redraws what shows the page's name: the pill, and the toolbar while editing.
function updateNav() {
  const n = cur?.d.widgets.length;
  pill.replaceChildren(...[icon('menu', 18), h('span', {}, cur ? cur.d.name : location.pathname === '/explore' ? 'Explore' : location.pathname.startsWith('/oncall') ? 'On-call' : /^\/slo(\/|$)/.test(location.pathname) ? 'SLOs' : location.pathname.startsWith('/incidents') ? 'Incidents' : location.pathname === '/reports' ? 'Reports' : location.pathname === '/fleet' ? 'Fleet' : 'Dashboards'), cur && h('small', {}, `${n} widget${n === 1 ? '' : 's'}`)].filter(Boolean));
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
  if (document.querySelector('dialog.drawer[open]')) return;
  const [list, ai] = await Promise.all([api('/dashboards').catch(() => []), me.user ? api('/assistant').catch(() => ({})) : {}]);
  const d = h('dialog', { class: 'drawer', 'aria-label': 'Menu', onclose: () => ui.leave(d), onclick: e => e.target === d && d.close() });
  const then = fn => () => {
    d.close();
    fn();
  };
  const item = (ic, label, fn) => h('button', { type: 'button', class: 'nav-item', onclick: then(fn) }, icon(ic), h('span', {}, label));
  const dash = cur?.d;
  const tools = [dash?.edit && !cur.editing && item('pencil', 'Edit this dashboard', () => setEditing(true)),
    dash?.edit && item('sliders', 'Dashboard settings', settingsPanel),
    dash && me.user && item('download', 'Export this dashboard', () => exportDashboard(dash.slug)),
    (me.user || me.admin) && item('search', 'Explore', () => go('/explore')),
    (me.user || me.admin) && item('bell', 'On-call', () => go('/oncall')),
    me.user && item('activity', 'SLOs', () => go('/slo')),
    me.user && item('alert', 'Incidents', () => go('/incidents')),
    (me.create || me.admin) && item('download', 'Reports', () => go('/reports')),
    me.serverAdmin && item('cpu', 'Fleet', () => go('/fleet')),
    ai.on && item('chat', 'Assistant (Ctrl+/)', assistant),
    me.admin && item('server', settingsTitle(), settingsDialog)].filter(Boolean);
  // The organization switcher (orgs.go), for those in more than one.
  const orgPick = me.orgsOn && me.orgs?.length > 1 && field('Organization', h('select', { onchange: e => switchOrg(+e.target.value) },
    me.orgs.map(o => h('option', { value: o.id, selected: o.id === me.org }, o.name))));
  d.append(h('div', {},
    h('div', { class: 'drawer-head' }, h('span', { class: 'logo' }, icon('grid')), h('b', {}, 'UniDash'),
      h('button', { type: 'button', class: 'icon', 'aria-label': 'Close the menu', title: 'Close', onclick: () => d.close() }, icon('x'))),
    orgPick && h('div', { style: 'padding: 0 12px' }, orgPick),
    h('p', { class: 'nav-label' }, 'Dashboards'),
    h('a', { class: 'nav-item', href: '/dashboards', onclick: link }, icon('search'), h('span', {}, 'All dashboards and playlists')),
    list.sort((a, b) => !!b.favorite - !!a.favorite).map(b => h('a', { // starred first
      class: 'nav-item' + (b.slug === dash?.slug ? ' active' : ''), href: '/d/' + b.slug, onclick: link,
      'aria-current': b.slug === dash?.slug ? 'page' : null, autofocus: b.slug === dash?.slug,
    }, icon(b.favorite ? 'star' : 'grid'), h('span', {}, b.name), !b.public && h('small', {}, 'private'), b.provisioned && h('small', { title: 'From ' + b.provisioned }, 'provisioned'))),
    !list.length && h('p', { class: 'hint', style: 'padding: 0 12px' }, 'No dashboards yet.'),
    me.create && item('plus', 'New dashboard', newDashboard),
    me.create && item('upload', 'Import a dashboard', importDashboard),
    h('div', { class: 'spacer' }),
    tools.length > 0 && [h('hr'), tools],
    !me.noLogin && [h('hr'), me.user
      ? h('div', { class: 'account' },
        h('button', { type: 'button', class: 'who', title: 'Your account', onclick: then(accountDialog) },
          h('span', { class: 'avatar' }, me.user[0].toUpperCase()), h('span', {}, h('b', {}, me.user), h('small', {}, roleName()))),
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
  const [list, org] = await Promise.all([api('/dashboards'), import('/static/organize.js')]);
  const home = location.pathname === '/' && list.find(d => d.home); // the user's home dashboard; /dashboards is always the list
  if (home) {
    history.replaceState(null, '', '/d/' + home.slug + location.search);
    return openDashboard(home.slug);
  }
  await org.homePage(main, list, me, { newDashboard, importDashboard }); // folders, tags, search, stars, playlists
  if (!list.length && !me.create) main.append(h('p', { class: 'empty' }, me.user ? 'No dashboards to show yet.' : 'No public dashboards. Log in to see the rest.'));
}

// showExplore is the Explore page: logs, traces and profiles in the log store (explore.js, loaded when first opened).
async function showExplore() {
  document.body.className = 'home explore';
  document.title = 'Explore'; // explore.js names the view
  bar.hidden = true;
  applyTheme({}, '');
  updateNav();
  await (await import('/static/explore.js')).explore(main);
}

// showOnCall is the on-call page, or a notification's link to a page (oncall.js).
async function showOnCall() {
  document.body.className = 'home';
  document.title = 'On-call';
  bar.hidden = true;
  applyTheme({}, '');
  updateNav();
  await (await import('/static/oncall.js')).onCallPage(main);
}

// showSLO and showIncidents are the SLO and Incidents pages, and one SLO or incident: /slo/<id>, /incidents/<id>
// (slo.js, incidents.js).
async function showSLO() {
  document.body.className = 'home explore';
  document.title = 'SLOs';
  bar.hidden = true;
  applyTheme({}, '');
  updateNav();
  await (await import('/static/slo.js')).sloPage(main, location.pathname.split('/')[2]);
}
// showReports is the Reports page: dashboards as PDF and PNG, now or on a schedule (reports.js).
async function showReports() {
  document.body.className = 'home';
  document.title = 'Reports';
  bar.hidden = true;
  applyTheme({}, '');
  updateNav();
  await (await import('/static/reports.js')).reportsPage(main);
}
async function showIncidents() {
  document.body.className = 'home explore';
  document.title = 'Incidents';
  bar.hidden = true;
  applyTheme({}, '');
  updateNav();
  await (await import('/static/incidents.js')).incidentsPage(main, location.pathname.split('/')[2]);
}
// showFleet is the fleet page: agents' versions, modules and policies, and roll-outs (fleet.js).
async function showFleet() {
  document.body.className = 'home explore';
  document.title = 'Fleet';
  bar.hidden = true;
  applyTheme({}, '');
  updateNav();
  await (await import('/static/fleet.js')).fleetPage(main);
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

// exportDashboard saves the dashboard as a file (its look, widgets and background) to keep or to bring to another
// server; importDashboard makes a new dashboard from such a file.
function exportDashboard(slug) {
  const a = h('a', { href: `/api/dashboards/${encodeURIComponent(slug)}/export`, download: '', hidden: true });
  document.body.append(a);
  a.click();
  a.remove();
}
function importDashboard() {
  const pick = h('input', { type: 'file', accept: '.json,application/json', hidden: true });
  pick.addEventListener('change', async () => {
    const file = pick.files[0];
    pick.remove();
    if (!file) return;
    let body;
    try {
      body = JSON.parse(await file.text());
    } catch {
      return toast('That file isn’t a dashboard file.', true);
    }
    const b = await attempt(() => api('/dashboards/import', { method: 'POST', body }), 'Dashboard imported');
    if (b) go('/d/' + b.slug);
  });
  document.body.append(pick);
  pick.click();
}

// ---- a dashboard's look

// A theme is a stylesheet, made from the template /static/theme.css: CSS variables and any other rules. Importing
// one replaces the dashboard's colors, background and style (not its grid); the style settings then adjust it.
const GRID_KEYS = ['cols', 'row', 'gap', 'showGrid'];
const themeName = (css, file) => css.match(/^\s*\/\*(?:(?!\*\/)[^])*?\bName:[ \t]*(.+)/i)?.[1].replace(/\*\/.*/, '').trim().slice(0, 100) ||
  file.replace(/(\.theme)?\.css$/i, '').slice(0, 100);

function importTheme(t, done) {
  const pick = h('input', { type: 'file', accept: '.css,text/css', hidden: true });
  pick.addEventListener('change', async () => {
    const file = pick.files[0];
    pick.remove();
    if (!file) return;
    const css = await file.text();
    if (css.length > 100_000) return toast('That theme is too large: themes can be up to 100 KB.', true);
    for (const k of Object.keys(t)) if (!GRID_KEYS.includes(k)) delete t[k];
    Object.assign(t, { sheet: css, sheetName: themeName(css, file.name) });
    done();
  });
  document.body.append(pick);
  pick.click();
}

// exportTheme is the dashboard's look as a theme file: its imported theme, then its style settings as variables,
// then its custom CSS. Uploaded backgrounds, shaders and videos stay with the dashboard.
function exportTheme(d) {
  const t = d.theme, vars = themeVars({ ...t, cols: '', row: '', gap: '' });
  if (t.bg?.includes('/api/dashboards/') || t.bgType === 'shader' || t.bgType === 'video') vars['--bg'] = t.bgB || t.base;
  const lines = Object.entries(vars).filter(([, v]) => v).map(([k, v]) => `  ${k}: ${v};`);
  return [
    `/* UniDash theme\n * Name: ${(t.sheetName || d.name).replace(/\*\//g, '')}\n * Exported ${new Date().toISOString().slice(0, 10)}. Import it in Dashboard settings → Style → Import theme.\n */`,
    t.sheet?.replace(/^\s*\/\*[^]*?\*\/\s*/, m => /UniDash theme/i.test(m) ? '' : m).trim(),
    lines.length && `/* The dashboard's style settings */\n:root {\n${lines.join('\n')}\n}`,
    d.css?.trim() && `/* Custom CSS */\n${d.css.trim()}`,
  ].filter(Boolean).join('\n\n') + '\n';
}

// THEMES come with UniDash (/static/themes): picking one is importing it, so Export, Remove and the style settings
// work on it as on any imported theme. Midnight is theme.css itself, UniDash's own look: picking it clears the theme.
// pv is the button's preview: the page's two colors, a card's and the accent; wallpaper themes move (--shader).
const THEMES = [
  { name: 'Midnight', file: '', pv: ['#22305a', '#0a0d14', '#121826', '#7c9cff'] },
  { name: 'Daylight', file: 'daylight.css', pv: ['#cfe2fd', '#e9edf6', '#ffffff', '#3b6cf6'] },
  { name: 'Ember', file: 'ember.css', pv: ['#7a3412', '#0d0806', '#1e1512', '#ff8a4c'] },
  { name: 'Forest', file: 'forest.css', pv: ['#1d3a2c', '#050a07', '#121c17', '#e8ff8a'] },
  { name: 'Mono', file: 'mono.css', pv: ['#3a3a3a', '#0a0a0a', '#000000', '#f2f2f2'] },
  { name: 'Ops Dark', file: 'ops-dark.css', pv: ['#111217', '#111217', '#181b1f', '#3d71d9'] },
  { name: 'Ops Light', file: 'ops-light.css', pv: ['#f4f5f5', '#f4f5f5', '#ffffff', '#3871dc'] },
  { name: 'Neon', file: 'neon.css', pv: ['#2b0c4b', '#0b0618', 'rgb(0 240 255 / 0.35)', '#ff2bd6'] },
  { name: 'Blueprint', file: 'blueprint.css', pv: ['#0f4a80', '#0d3b66', 'rgb(234 244 255 / 0.25)', '#ffd166'] },
  { name: 'Aurora', file: 'aurora.css', pv: ['#3b2a6e', '#070b16', 'rgb(255 255 255 / 0.18)', '#8be9fd'] },
  { name: 'Terminal', file: 'terminal.css', pv: ['#0d1d0d', '#050805', 'rgb(57 255 20 / 0.25)', '#39ff14'] },
  { name: 'Paper', file: 'paper.css', pv: ['#fffaf0', '#f6f1e7', 'rgb(43 33 24 / 0.12)', '#b4532a'] },
  { name: 'Outrun', file: 'outrun.css', pv: ['#ff2e97', '#12002b', 'rgb(24 3 50 / 0.8)', '#ffb000'] },
  { name: 'Deep Space', file: 'deep-space.css', pv: ['#5b2a86', '#05040d', 'rgb(167 139 250 / 0.25)', '#2dd4bf'] },
  { name: 'Lava Lamp', file: 'lava-lamp.css', pv: ['#ff5e3a', '#1a0626', 'rgb(38 10 52 / 0.8)', '#ffc23d'] },
  { name: 'Abyss', file: 'abyss.css', pv: ['#0e6a8a', '#021019', 'rgb(127 247 255 / 0.2)', '#7ff7ff'] },
];
const ACCENTS = ['#7c9cff', '#5eead4', '#4ade80', '#fbbf24', '#ff8a4c', '#f472b6'];
const FONTS = [['Inter', 'Inter, system-ui, sans-serif'], ['System', 'system-ui, -apple-system, "Segoe UI", sans-serif'],
  ['Rounded', 'ui-rounded, "SF Pro Rounded", Nunito, system-ui, sans-serif'], ['Serif', 'ui-serif, Georgia, serif'],
  ['Mono', '"Roboto Mono", ui-monospace, monospace']];
const SHADERS = ['aurora', 'waves', 'grain', 'silk', 'nebula', 'embers', 'fireflies', 'lava', 'caustics', 'topo', 'rain', 'synthwave']; // built into shaders.js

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

// themeVars are the CSS variables a dashboard's style settings set, on top of its imported theme. Without cards,
// widgets stand on the page's background: no card color, border, shadow or blur.
function themeVars(t) {
  const px = v => v && v + 'px', flat = t.cards === 'off';
  return {
    '--bg': t.bg, '--base': t.base, '--accent': t.accent, '--text': t.text, '--font': t.font,
    '--good': t.good, '--warn': t.warn, '--bad': t.bad, '--panel': t.cardColor,
    '--card': flat ? 'transparent' : (t.cardColor || t.cardOpacity) && `rgb(${rgb(t.cardColor || '#121826').join(' ')} / ${(t.cardOpacity || 72) / 100})`,
    '--card-line': flat && 'transparent', '--card-shadow': flat && 'none',
    '--blur': flat ? '0px' : px(t.blur), '--radius': px(t.radius), '--gap': px(t.gap), '--row': px(t.row), '--cols': t.cols,
    'color-scheme': t.base && (light(t.base) ? 'light' : 'dark'),
  };
}

function applyTheme(t, css) {
  const s = document.documentElement.style;
  for (const [k, v] of Object.entries(themeVars(t))) v ? s.setProperty(k, v) : s.removeProperty(k);
  document.getElementById('theme').textContent = t.sheet || '';
  document.getElementById('custom').textContent = css || '';
  guardStyles();
  backgroundEffect(t);
}

// A dashboard's theme sheet and custom CSS are its editors': they're off while the settings or the assistant's panel
// is open, so they can't restyle (relabel, hide) what an admin reads and presses there.
function guardStyles() {
  const off = !!document.querySelector('dialog.admin-settings[open], .as-panel');
  for (const id of ['theme', 'custom']) document.getElementById(id).disabled = off;
}
new MutationObserver(guardStyles).observe(document.body, { childList: true }); // both are added to the body

let fx = null; // the running shader or video: { key, colors, stop }
const failToast = msg => toast('Background shader: ' + msg, true);
let fxFail = failToast; // the settings panel shows shader errors itself while it's open

// A theme's wallpaper (--shader, a built-in one) runs when the dashboard doesn't set a background of its own.
async function backgroundEffect(t) {
  const cs = getComputedStyle(document.documentElement), css = k => cs.getPropertyValue(k).trim();
  const wall = !t.bgType && !t.bg && SHADERS.includes(css('--shader')) && css('--shader');
  const key = wall ? 'shader:' + wall : t.bgType === 'shader' ? 'shader:' + (t.shader || 'aurora') : t.bgType === 'video' && t.video ? 'video:' + t.video : '';
  let colors = wall ? [css('--shader-a') || css('--panel'), css('--shader-b') || css('--base'), css('--shader-accent') || css('--accent')]
    : [t.bgA || '#1f2b47', t.bgB || t.base || '#0a0d14', t.accent || '#7c9cff'];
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
    fx = { key, ...shader(bgfx, wall || t.shader || 'aurora', colors, msg => wall ? console.warn(`Wallpaper ${wall}: ${msg}`) : fxFail(msg)) }; // a theme's falls back to its --bg quietly
  }
}

// ---- a dashboard

// loadWidgets imports the widget.js of each module that has one, once.
const widgetCode = new Map(); // module id → its widget.js exports, or null if it failed to load
async function loadWidgets(mods) {
  await Promise.all(Object.entries(mods).filter(([id, m]) => m.widget && !widgetCode.has(id)).map(async ([id]) => {
    try {
      widgetCode.set(id, await import(`/modules/${id}/widget.js`));
    } catch (e) {
      console.error(`widget ${id}:`, e);
      widgetCode.set(id, null);
    }
  }));
}

// tagFor is the custom element for one of a module's widgets: the class widget.js exports under the widget's
// name, else its default class. Tags are w-<module> for the default class and w-<module>_<name> for the others.
const tags = new Map(); // class → tag: a class can only be defined once
function tagFor(id, kind) {
  const code = widgetCode.get(id), cls = code && (kind && code[kind] || code.default);
  if (typeof cls !== 'function') return 'w-json';
  if (!tags.has(cls)) {
    const tag = cls === code.default ? 'w-' + id : `w-${id}_${kind}`;
    if (!customElements.get(tag)) customElements.define(tag, cls);
    tags.set(cls, tag);
  }
  return tags.get(cls);
}

// kindOf is the module's widget that a dashboard widget shows: the one it names, else the module's first.
const kindOf = (mod, kind) => mod?.widgets?.find(k => k.name === kind) || mod?.widgets?.[0] || {};
// layoutOf is what one of a module's widgets shows (docs/modules.md, Layouts): its own layout, else the module's
// ("report" in snapshots taken before it was called layout), else a log module's kept lines, as in reports.
const layoutOf = (mod, kind) => [kindOf(mod, kind).layout, kindOf(mod, kind).report, mod?.layout, mod?.report].find(l => l?.length)
  || (mod?.logs ? [{ element: 'logs' }] : undefined);
// minSize is the smallest a widget may be made, in grid units, on a grid of n columns.
function minSize(w, n = cols()) {
  const m = kindOf(cur.d.modules[w.module], w.kind).min || [];
  return [Math.min(m[0] || 1, n), m[1] || 1];
}
// resized is from made dw columns and dh rows bigger, but not below the widget's minimum (or its size, if a
// module raised its minimum since).
function resized(w, from, dw, dh) {
  const [mw, mh] = minSize(w);
  return { ...from, w: Math.max(from.w + dw, Math.min(mw, from.w)), h: Math.max(from.h + dh, Math.min(mh, from.h)) };
}

// ---- a dashboard's time range and variables: their defaults are saved with it, a viewer's choice is in the
// address (?from=now-1h&to=now&var-host=desk), so a link shows the same

const RANGES = [['now-15m', 'Last 15 minutes'], ['now-1h', 'Last hour'], ['now-6h', 'Last 6 hours'], ['now-24h', 'Last 24 hours'],
  ['now-7d', 'Last 7 days'], ['now-30d', 'Last 30 days']];
const DEFAULT_TIME = { from: 'now-6h', to: 'now' };
const UNIT_MS = { s: 1e3, m: 6e4, h: 36e5, d: 864e5, w: 6048e5 };
// toMs is one end of a time range in ms: "now", "now-6h" (s, m, h, d or w) or a date and time.
const toMs = (s, now) => {
  const m = /^now(?:-(\d+)([smhdw]))?$/.exec(s);
  return m ? now - (m[1] ? m[1] * UNIT_MS[m[2]] : 0) : Date.parse(s);
};
const rangeOf = (t, now = Date.now()) => ({ from: toMs(t.from, now), to: toMs(t.to, now) });
const quick = t => t.to === 'now' && RANGES.some(([v]) => v === t.from);
const when = ms => new Date(ms).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
const spanText = t => quick(t) ? RANGES.find(([v]) => v === t.from)[1] : (r => `${when(r.from)} – ${when(r.to)}`)(rangeOf(t));
// timeOf is the time range to show: the address's, else the dashboard's.
function timeOf(d) {
  const q = new URLSearchParams(location.search), t = { from: q.get('from'), to: q.get('to') }, r = rangeOf(t);
  return r.from < r.to ? t : d.time || DEFAULT_TIME;
}

const VAR = /\$(?:\{([a-z0-9_]+)\}|([a-z_][a-z0-9_]*))/g; // $name or ${name}
const first = v => [].concat(v ?? [])[0] ?? '';
// varQuery is variables' values as ?var-<name>=, repeated for a variable with several.
const varQuery = vars => new URLSearchParams(Object.entries(vars).flatMap(([k, v]) => [].concat(v).map(x => ['var-' + k, x]))).toString();
function urlVars() {
  const q = new URLSearchParams(location.search), out = {};
  for (const k of new Set([...q.keys()].filter(k => k.startsWith('var-')))) out[k.slice(4)] = q.getAll(k);
  return out;
}
// resolve is a widget's feed with its variables' values; '' while one has none. A variable with several
// values gives its first.
function resolve(feed) {
  let ok = true;
  const out = feed.replace(VAR, (m, a, b) => {
    const v = first(cur.vars[a || b]);
    ok &&= v !== '';
    return v;
  });
  return ok ? out : '';
}
const withVars = text => text.replace(VAR, (m, a, b) => (a || b) in cur.vars ? [].concat(cur.vars[a || b]).join(', ') : m);

// loadChoices finds what each variable can be: the agents, a label's values (of the lines a query matches,
// in range r), or its own list.
async function loadChoices(d, r) {
  const out = {};
  await Promise.all((d.variables || []).map(async v => {
    out[v.name] = v.kind === 'agent' ? d.agents || [] : v.kind === 'custom' ? v.values || [] : v.kind === 'values' ? await labelValues(v, r).catch(() => []) : [];
  }));
  return out;
}
async function labelValues(v, r) {
  if (!v.query) return (await api(`/query/labels/${encodeURIComponent(v.label_name)}/values`)).values || [];
  const secs = Math.max(1, Math.round((r.to - r.from) / 1000)); // one step over the whole range
  const q = `count by (${v.label_name}) (count_over_time(${v.query} [${secs}s]))`;
  const res = await api('/query?' + new URLSearchParams({ q, from: new Date(r.from).toISOString(), to: new Date(r.to).toISOString(), step: secs }));
  return [...new Set((res.series || []).map(x => x.labels[v.label_name]).filter(Boolean))].sort();
}
// pickVars is each variable's value: as given (from the address), else its default, else its first choice.
function pickVars(d, given, choices) {
  const out = {};
  for (const v of d.variables || []) {
    const val = given[v.name] ?? (v.default || choices[v.name]?.[0] || '');
    out[v.name] = v.multi ? [].concat(val).filter(x => x !== '') : first(val);
  }
  return out;
}

// tell gives a widget a new value of this.range, this.options or this.vars, then calls its class's method of the
// same name, if it has one. The value is set on the element itself, so it hides the method there: UniDash calls
// the method from the class.
function tell(el, name, v) {
  el[name] = v;
  try {
    let p = el.constructor.prototype, d; // a method, not an accessor: a getter like the query panel's isn't run on the prototype
    while (p && !(d = Object.getOwnPropertyDescriptor(p, name))) p = Object.getPrototypeOf(p);
    if (typeof d?.value === 'function') d.value.call(el, v);
  } catch (e) {
    console.error(e);
  }
}

// writeURL puts the viewer's time range (when it isn't the dashboard's) and variables in the address.
function writeURL() {
  const q = new URLSearchParams(varQuery(cur.vars)), t = cur.time, def = cur.d.time || DEFAULT_TIME;
  if (t.from !== def.from || t.to !== def.to) q.set('from', t.from), q.set('to', t.to);
  if (new URLSearchParams(location.search).has('kiosk')) q.set('kiosk', '');
  history.replaceState(null, '', location.pathname + (q.size ? '?' + q : ''));
}

function setTime(t) {
  cur.time = t;
  writeURL();
  setRange();
  drawTools();
}
// setRange works the range out again ("now" has moved on) and tells the widgets.
function setRange() {
  cur.range = rangeOf(cur.time);
  for (const c of cards()) tell(c.el, 'range', { ...cur.range });
}
// setVar changes a variable. Widgets whose feed it changes start again (the whole dashboard reloads); the
// others hear of it.
function setVar(name, value) {
  const before = cards().map(c => c.el.feed).join();
  cur.vars = { ...cur.vars, [name]: value };
  writeURL();
  if (cards().map(c => resolve(c.w.feed)).join() !== before) return reload();
  for (const c of cards()) {
    c.head.textContent = cardName(c.w);
    tell(c.el, 'vars', { ...cur.vars });
  }
  drawTools();
}

// drawTools fills the dashboard's bar: a picker per variable, and the time range.
function drawTools() {
  const d = cur.d, t = cur.time;
  const pick = v => {
    const label = v.label || v.name, val = cur.vars[v.name], opts = [...new Set([...cur.choices[v.name] || [], ...[].concat(val).filter(Boolean)])];
    const ctl = v.kind === 'text' ? ui.input(val, x => setVar(v.name, x.trim()), { label, placeholder: v.default })
      : v.multi ? ui.menu(val.join(', ') || 'None', () => opts.length ? opts.map(o => ({
        label: o, checked: val.includes(o), onclick: on => setVar(v.name, on ? [...val, o] : val.filter(x => x !== o)),
      })) : [{ label: 'Nothing to pick', disabled: true }], { small: true, title: label })
        : ui.select(opts.length ? opts : [['', 'None']], val, x => setVar(v.name, x), { label });
    return h('div', { class: 'dash-var' }, h('span', {}, label), ctl);
  };
  cur.tools.replaceChildren(
    (d.variables || []).length > 0 ? h('div', { class: 'dash-vars', inert: cur.editing || !!cur.snap, title: cur.editing ? 'Variables can be changed after Done' : null }, d.variables.map(pick)) : '',
    cur.snap ? h('span', { class: 'snap-note' }, icon('image', 14), `Snapshot · ${spanText(t)} · taken ${when(cur.snap.created * 1000)}${cur.snap.by ? ' by ' + cur.snap.by : ''}`)
      : ui.select([...RANGES, ...quick(t) ? [] : [['', spanText(t)]], ['custom', 'Custom…']], quick(t) ? t.from : '', v => v === 'custom' ? customRange() : setTime({ from: v, to: 'now' }),
        { label: 'Time range' }));
}

// customRange asks for a time range from one date and time to another.
function customRange() {
  const local = ms => new Date(ms - new Date(ms).getTimezoneOffset() * 6e4).toISOString().slice(0, 16);
  const from = h('input', { type: 'datetime-local', value: local(cur.range.from), required: true });
  const to = h('input', { type: 'datetime-local', value: local(cur.range.to), required: true });
  const iso = el => new Date(el.value).toISOString().replace('.000Z', 'Z');
  const d = modal('Time range', h('form', {
    onsubmit: e => {
      e.preventDefault();
      if (!(new Date(from.value) < new Date(to.value))) return toast('The start must be before the end', true);
      d.close();
      setTime({ from: iso(from), to: iso(to) });
    },
  }, field('From', from), field('To', to), buttons(cancel(() => d), h('button', { class: 'primary' }, 'Apply'))));
  d.addEventListener('close', drawTools); // back to the range shown, if it was cancelled
}

ui.addStyle(`
.dash-tools { position: relative; z-index: 2; display: flex; flex-wrap: wrap; justify-content: flex-end; align-items: center; gap: 8px 12px; padding: var(--gap) var(--gap) 0; }
.dash-tools select, .dash-tools .ui-input input { width: auto; max-width: 100%; min-height: 32px; padding-block: 4px; font-size: 13px; }
.dash-tools > select { margin-left: auto; }
.dash-vars { display: flex; flex-wrap: wrap; gap: 8px 12px; margin-right: auto; }
.dash-var { display: flex; align-items: center; gap: 6px; font-size: 13px; color: var(--muted); }
.dash-vars[inert] { opacity: 0.6; }
.var-edit { display: grid; gap: 8px; padding: 12px; border: 1px solid var(--line); border-radius: 10px; }
.var-edit .ui-row > :first-child { flex: 1; }
`);

// The query panel: a built-in widget made from a query instead of a module's feed. Its feed is "query", and its
// element w-panel comes from /static/panel.js, imported when a dashboard first has one.
// Its kinds are the built-in widgets: a kind's options start a new card, and tag is the element if not w-panel.
const PANEL = { name: 'Query panel', size: [6, 4], description: 'A chart, table or logs from a query of the log store', widgets: [
  { name: '', label: 'Query panel', sub: 'Logs and metrics', description: 'A chart, table or logs from a query of the log store' },
  { name: 'text', label: 'Text', sub: 'Markdown', size: [4, 3], options: { viz: 'text' }, description: 'Notes in Markdown, with the dashboard’s variables filled in' },
  { name: 'dashboards', label: 'Dashboard list', sub: 'Links, starred first', size: [3, 4], tag: 'w-dashlist', description: 'Links to dashboards, starred ones first' },
  { name: 'oncall', label: 'Who’s on call', sub: 'On-call schedules', size: [3, 3], tag: 'w-oncall', description: 'Who is on call now and next on each schedule, and who is being paged' },
  { name: 'slo', label: 'SLO', sub: 'Error budget', size: [3, 3], tag: 'w-slo', description: 'One SLO: how it does against its objective, and the error budget left' },
  { name: 'incidents', label: 'Incidents', sub: 'Open incidents', size: [4, 3], tag: 'w-incidents', description: 'The open incidents, with their severity and status' },
  { name: 'assistant', label: 'Assistant', sub: 'Ask about this dashboard', size: [4, 6], tag: 'w-assistant', description: 'A chat with the assistant about this dashboard, when a server admin has set it up' },
] };
let panelCode = null;
const loadPanel = () => panelCode ||= Promise.all([import('/static/panel.js').then(m => {
  if (!customElements.get('w-panel') && typeof m.default === 'function') customElements.define('w-panel', m.default);
}, e => console.warn('query panel:', e)), import('/static/assistant.js').catch(e => console.warn('assistant:', e)), // w-assistant
  import('/static/oncall.js').catch(e => console.warn('on-call:', e)), // w-oncall
  import('/static/slo.js').catch(e => console.warn('SLO:', e)), import('/static/incidents.js').catch(e => console.warn('incidents:', e))]); // w-slo, w-incidents

// openDashboard shows a dashboard, or snapshot snap of it (whose data snapshot.js has the API answer with).
export async function openDashboard(slug, snap) {
  const given = snap ? snap.vars : urlVars();
  let d = snap ? snap.dashboard : await api(`/dashboards/${slug}?${varQuery(given)}`);
  const time = snap ? { from: new Date(snap.from).toISOString(), to: new Date(snap.to).toISOString() } : timeOf(d);
  const choices = await loadChoices(d, rangeOf(time)), vars = pickVars(d, given, choices);
  // The server used the address's values or the defaults; a variable that has neither starts at its first choice.
  if (!snap && (d.variables || []).some(v => !(v.name in given) && !v.default && first(vars[v.name]))) d = await api(`/dashboards/${slug}?${varQuery(vars)}`);
  await Promise.all([loadWidgets(d.modules), d.widgets.some(w => w.feed === 'query') && loadPanel()]);
  closePanel();
  cur?.es?.close();
  cur = { d, snap, editing: false, time, range: rangeOf(time), vars, choices, tools: h('div', { class: 'dash-tools' }) };
  d.theme ||= {};
  document.title = d.name;
  applyTheme(d.theme, d.css);
  cur.grid = h('div', { class: 'grid' });
  for (const w of [...d.widgets].sort((a, b) => a.y - b.y || a.x - b.x)) cur.grid.append(card(w));
  main.replaceChildren(cur.tools, cur.grid);
  const mine = cur, clock = setInterval(() => { // relative ranges move on with the clock
    if (cur !== mine) clearInterval(clock);
    else if (cur.time.from.startsWith('now') || cur.time.to.startsWith('now')) setRange();
  }, 60_000);
  if (!d.widgets.length) {
    main.append(h('div', { class: 'empty' }, h('p', {}, d.edit ? 'This dashboard is empty.' : 'Nothing here yet.'),
      d.edit && h('button', { class: 'primary', onclick: () => { setEditing(true); openPalette(); } }, icon('plus'), 'Add widgets')));
  }
  setEditing(false);
  connect();
}
const reload = () => cur && openDashboard(cur.d.slug);

// openSnapshot shows a snapshot (/s/<key>): a dashboard frozen with its data, read-only, without logging in.
async function openSnapshot(key) {
  const snap = await api('/snapshots/' + key);
  (await import('/static/snapshot.js')).freeze(snap);
  return openDashboard(snap.dashboard.slug, snap);
}

const cols = () => +cur?.d.theme.cols || 12;
const cards = () => [...cur.grid.querySelectorAll(':scope > .card')];

function setEditing(on) {
  cur.editing = on;
  document.body.className = on ? 'dash editing' : 'dash';
  bar.hidden = !on;
  for (const c of cards()) c.tabIndex = on ? 0 : -1;
  if (!on && panel?.kind === 'palette') closePanel();
  drawCells();
  drawTools();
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

// modOf is the module a dashboard widget shows, or the query panel's stand-in.
const modOf = w => w.feed === 'query' ? PANEL : cur.d.modules[w.module] || {};
// cardName is a widget's title, with its variables' values: its own, else its kind's or its module's name.
function cardName(w) {
  const mod = modOf(w), kind = kindOf(mod, w.kind);
  return withVars(w.title || (mod.widgets?.length > 1 && kind.label) || mod.name || w.feed);
}

function card(w) {
  const mod = modOf(w), kind = kindOf(mod, w.kind), name = cardName(w), feed = w.feed === 'query' ? 'query' : resolve(w.feed);
  const tag = w.feed === 'query' ? (customElements.get(kind.tag || 'w-panel') ? kind.tag || 'w-panel' : 'w-json')
    : mod.widget ? tagFor(w.module, kind.name) : layoutOf(mod, kind.name)?.length ? 'w-layout' : 'w-json';
  const el = Object.assign(document.createElement(tag), {
    feed, module: w.module, kind: kind.name || '', manifest: { ...mod, actions: mod.actions?.filter(a => !a.hidden) }, canControl: cur.d.canControl, guest: !!cur.d.guest, dashboard: cur.d.slug, // hidden actions get no button
    act: (a, args, to) => runAction(w, a, args, to), refresh: () => refreshWidget(w), size: { w: w.w, h: w.h, width: 0, height: 0 }, cardId: w.id, // a viewer's choices are kept by it
    records: feed && w.feed !== 'query' && !feed.startsWith('*/') ? recordsClient(feed, w.module) : undefined, user: me.user || '', // forms fill {user} with it
    options: structuredClone(w.options || {}), range: { ...cur.range }, vars: { ...cur.vars },
  });
  const status = h('p', { class: 'status' }, tag === 'w-json' && w.feed === 'query' ? 'The query panel isn’t installed on this server.'
    : feed ? '' : 'Pick a value for its variables at the top.'), body = h('div', { class: 'body' }, el);
  const head = h('h2', {}, name);
  const c = h('section', { class: 'card', 'aria-label': name, tabindex: cur.editing ? 0 : -1 },
    h('header', {},
      h('span', { class: 'grip edit-only' }, icon('grip', 14)),
      head,
      cur.d.canControl && mod.interval > 0 && feed && !feed.startsWith('*/') &&
        h('button', { class: 'icon view-only', 'aria-label': 'Refresh', title: 'Refresh', onclick: () => refreshWidget(w) }, icon('refresh', 14)),
      h('button', { class: 'icon edit-only', 'aria-label': 'Edit widget', title: 'Edit', onclick: () => widgetDialog(w) }, icon('pencil', 14)),
      h('button', { class: 'icon edit-only', 'aria-label': 'Remove widget', title: 'Remove', onclick: () => removeWidget(w) }, icon('x', 14))),
    body,
    status,
    h('span', { class: 'resize edit-only', title: 'Drag to resize', 'aria-hidden': 'true' }, icon('resize', 14)));
  Object.assign(c, { w, el, status, kind, head });
  c.classList.toggle('zoom', kind.scale === 'zoom');
  place(c);
  makeMovable(c);
  // The widget knows its size, in grid units and in its own pixels, as this.size; resize(size) hears of changes.
  new ResizeObserver(([e]) => {
    const z = parseFloat(getComputedStyle(el).zoom) || 1; // not --zoom: phones don't zoom
    el.size = { w: c.w.w, h: c.w.h, width: Math.round(e.contentRect.width / z), height: Math.round(e.contentRect.height / z) };
    try { el.resize?.(el.size); } catch (err) { console.error(err); }
  }).observe(body);
  return c;
}

// place puts a card where its widget says. A widget with scale: 'zoom' grows and shrinks with its card, as
// many times as its card is bigger than the size it was made for (on a default 12-column grid with 80 px rows).
function place(c) {
  ['x', 'y', 'w', 'h'].forEach(k => c.style.setProperty('--' + k, c.w[k] + (k === 'x' || k === 'y' ? 1 : 0)));
  const [sw, sh] = c.kind?.size || [], t = cur.d.theme;
  if (c.kind?.scale !== 'zoom' || !sw || !sh) return c.style.removeProperty('--zoom');
  const row = +(t.row || 80), gap = +(t.gap || 12);
  const z = Math.min(c.w.w * 12 / (cols() * sw), (c.w.h * (row + gap) - gap) / (sh * 92 - 12));
  c.style.setProperty('--zoom', Math.min(3, Math.max(0.5, z)).toFixed(3));
}

// recordsClient is a widget's ctx.records: its feed's rows of its module's records tables (docs/modules.md, Records),
// read and written as the viewer may. changed(table) is for connect, which hears of changes in the event stream.
function recordsClient(feed, module) {
  const path = (t, key) => `/feeds/${feed}/records/${encodeURIComponent(t)}${key == null ? '' : '/' + encodeURIComponent(key)}`;
  const heard = new Map(); // table → its onChange functions
  const client = {
    async list(table, { where } = {}) { // every page
      const rows = [];
      for (let after = null; ;) {
        const q = new URLSearchParams({ limit: 5000 });
        if (after != null) q.set('after', after);
        for (const [k, v] of Object.entries(where || {})) q.append('where', `${k}:${v}`);
        const page = await api(`${path(table)}?${q}`);
        rows.push(...page.rows);
        if (page.next == null) return rows;
        after = page.next;
      }
    },
    get: (table, key) => api(path(table, key)), // the row, or an error with status 404
    put: (table, key, cols) => api(path(table, key), { method: 'PUT', body: cols }),
    async remove(table, key) { await api(path(table, key), { method: 'DELETE' }); },
    batch: (table, { upsert = [], delete: keys = [] } = {}) => api(path(table), { method: 'POST', body: { upsert, delete: keys } }),
    canWrite: table => !cur.d.guest && !cur.snap && !!cur.d.writes?.[module]?.includes(table),
    onChange(table, fn) {
      if (!heard.has(table)) heard.set(table, new Set());
      heard.get(table).add(fn);
      return () => heard.get(table).delete(fn);
    },
  };
  return Object.defineProperty(client, 'changed', {
    value: table => heard.get(table)?.forEach(fn => { try { fn(); } catch (err) { console.error(err); } }),
  });
}

// connect gives the widgets their feeds' messages from the event stream, or in a snapshot from the frames it kept.
function connect() {
  const mine = cur;
  const byFeed = new Map();
  for (const c of cards()) byFeed.set(c.el.feed, [...(byFeed.get(c.el.feed) || []), c]);
  const take = m => {
    if (m.reload) return cur.editing || reload();
    if (m.dev) return devNote(m.dev);
    if (m.dropped) return dropped(m.dropped);
    if (m.records) return (byFeed.get(m.f) || []).forEach(c => c.el.records?.changed(m.records)); // records.go: read that table again
    for (const c of [...(byFeed.get(m.f) || []), ...(byFeed.get('*/' + m.m) || [])]) {
      const many = c.el.feed.startsWith('*/');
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
  if (cur.snap) return cur.snap.frames.forEach(take);
  const es = cur.es = new EventSource(`/api/dashboards/${cur.d.slug}/events?${varQuery(cur.vars)}`);
  es.onmessage = e => cur === mine ? take(JSON.parse(e.data)) : es.close();
  // The browser reconnects by itself when the stream ends, but gives up on an error answer, such as a load
  // balancer's 502 while the instance behind it is replaced (docs/cluster.md): then this tries again.
  es.onerror = () => es.readyState === EventSource.CLOSED && setTimeout(() => cur === mine && cur.es === es && connect(), 2000);
}

// devNote is what "unidash module dev" says about its module (only that throwaway instance sends it): load the page
// again for its new files, or show why they didn't load until they do.
function devNote(d) {
  if (d.reload) return cur.editing || location.reload();
  const note = document.getElementById('dev-note');
  if (!d.error) return note?.remove();
  (note || document.body.appendChild(h('pre', { id: 'dev-note', role: 'alert' }))).textContent = d.error;
}

let lastDrop = 0;
function dropped(n) {
  if (Date.now() - lastDrop < 10000) return;
  lastDrop = Date.now();
  toast(`This browser can't keep up: skipped ${n} updates`, true);
}

// runAction presses a widget's button, on its feed or on another of its module's (to: a table row's). An action that
// returns data (returns: json) gives it back to the widget, with no notice; errors still show.
async function runAction(w, name, args, to) {
  const a = cur.d.modules[w.module]?.actions?.find(x => x.name === name);
  const label = a?.label || name;
  if (a?.terminal) return cur.d.guest ? toast('Log in to open a terminal', true) : ui.terminalDialog(to || resolve(w.feed), name, args, label); // terminal.go
  if (a?.confirm && !confirm(`${label}?`)) return;
  const call = () => api(`/dashboards/${cur.d.slug}/widgets/${w.id}/actions/${name}?${to ? new URLSearchParams({ feed: to }) + '&' : ''}${varQuery(cur.vars)}`, { method: 'POST', body: args ? { args } : undefined });
  if (a?.returns === 'json') return attempt(call);
  const out = await attempt(call);
  if (out !== undefined) toast(out.trim() || `${label}: done`);
  return out;
}

const refreshWidget = w => attempt(() => api(`/dashboards/${cur.d.slug}/widgets/${w.id}/refresh?${varQuery(cur.vars)}`, { method: 'POST' }));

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
    w.w = Math.max(minSize(w, n)[0], Math.min(Math.round((w.x + w.w) * r), n) - x);
    w.x = Math.min(x, n - w.w);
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
      tryPlace(c, resize ? resized(c.w, o, dx, dy) : { ...o, x: o.x + dx, y: o.y + dy });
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
    tryPlace(c, e.shiftKey ? resized(w, w, k[0], k[1]) : { ...w, x: w.x + k[0], y: w.y + k[1] });
  });
}

// widgetDialog changes which data a widget shows, which of the module's widgets shows it, its title, and its options,
// with the editor its class gives (static editor(options), returning an element whose value is the new options).
async function widgetDialog(w) {
  const isPanel = w.feed === 'query', got = isPanel ? [] : await attempt(() => api('/feeds'));
  if (!got) return;
  // Feeds made of variables: $host/system for each variable and each module agents have, and the widget's own.
  const agentFeeds = [...new Map(got.filter(f => !/^(server|\*)\//.test(f.id)).map(f => [f.module, f])).values()];
  const feeds = [...got, ...(cur.d.variables || []).flatMap(v => agentFeeds.map(f => ({ ...f, id: `$${v.name}/${f.id.split('/')[1]}`, label: `$${v.name} · ${feedName(f)}`, online: true })))];
  if (!isPanel && !feeds.some(f => f.id === w.feed)) feeds.push({ id: w.feed, label: w.feed, module: w.module, manifest: cur.d.modules[w.module], online: true });
  const kind = h('select', { 'aria-label': 'Widget' }), kindField = field('Widget', kind);
  const optsBox = h('div', { class: 'widget-options' });
  let editor = null, shown = '';
  // drawEditor shows the options editor of the widget picked, starting from this widget's options if it's the same.
  const drawEditor = async () => {
    const f = isPanel ? { module: '' } : feeds.find(x => x.id === sel.value), key = f.module + '/' + kind.value;
    if (key === shown) return;
    shown = key;
    let cls = customElements.get(kindOf(PANEL, w.kind).tag || 'w-panel');
    if (!isPanel) {
      await loadWidgets({ [f.module]: f.manifest || {} });
      const code = widgetCode.get(f.module);
      cls = code && (kind.value && code[kind.value] || code.default);
    }
    if (key !== shown) return; // picked another meanwhile
    const o = structuredClone(f.module === (w.module || '') && kind.value === (w.kind || '') ? w.options || {} : {});
    const decls = isPanel ? [] : kindOf(f.manifest || {}, kind.value).options || [];
    try {
      editor = typeof cls?.editor === 'function' ? cls.editor(o) : decls.length ? await optionsEditor(decls, f.id, o) : null;
    } catch (e) {
      console.error(e);
      editor = null;
    }
    if (key !== shown) return;
    optsBox.replaceChildren(...editor ? [h('h3', { class: 'label' }, 'Options'), editor] : []);
  };
  const kinds = () => {
    const ks = kindsOf(feeds.find(x => x.id === sel.value) || {}), was = kind.value || w.kind || ks[0].name;
    kind.replaceChildren(...ks.map(k => h('option', { value: k.name, selected: k.name === was }, k.label || k.name)));
    kindField.hidden = ks.length < 2;
    drawEditor();
  };
  kind.addEventListener('change', drawEditor);
  const sel = h('select', { required: true, onchange: kinds },
    feeds.map(f => h('option', { value: f.id, selected: w.feed === f.id }, f.label + (f.online ? '' : ' (offline)'))));
  if (isPanel) { // a built-in widget stays the kind it is
    kind.append(h('option', { value: w.kind || '' }));
    drawEditor();
  } else kinds();
  const title = h('input', { value: w.title || '', maxlength: 100, placeholder: isPanel ? 'Default: ' + kindOf(PANEL, w.kind).label : 'Default: the module name' });
  let toLib = false;
  const libNote = w.lib && h('p', { class: 'hint' }, 'This widget is from the library: changing it here changes it on every dashboard that uses it. ',
    ui.button('Unlink', () => { delete w.lib; libNote.textContent = 'Unlinked: this dashboard keeps its own copy when you press Done.'; }, { small: true, kind: 'ghost' }));
  const d = modal('Edit widget', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const f = isPanel ? { id: 'query', module: '' } : feeds.find(x => x.id === sel.value);
      const same = f.module === (w.module || '') && kind.value === (w.kind || '');
      const options = editor ? editor.value : same ? w.options : undefined;
      if (options != null && (typeof options !== 'object' || Array.isArray(options))) return toast('The widget’s options aren’t valid', true);
      if (options && new TextEncoder().encode(JSON.stringify(options)).length > 16 << 10) return toast('The widget’s options are too large: up to 16 KB', true);
      const lib = toLib, done = async () => { // Apply and save to the library: the widget becomes the item's first use
        const it = lib && await attempt(() => api('/library', { method: 'POST', body: { feed: w.feed, kind: w.kind, title: w.title, options: w.options, w: w.w, h: w.h } }), 'Saved to the library');
        if (it) w.lib = it.id;
        d.close();
      };
      toLib = false;
      // A library widget changes in the library first, so on every dashboard that uses it.
      if (w.lib && await attempt(() => api('/library/' + w.lib, { method: 'PUT', body: { feed: f.id, kind: kind.value, title: title.value.trim(), options: options || undefined } })) === undefined) return;
      const c = cards().find(x => x.w === w);
      if (same && f.id === w.feed) { // only the title or the options: the widget stays and hears of them
        Object.assign(w, { title: title.value.trim(), options: options || undefined });
        c.head.textContent = cardName(w);
        if (editor) tell(c.el, 'options', structuredClone(options || {}));
        return done();
      }
      cur.d.modules[f.module] = f.manifest || {};
      await loadWidgets({ [f.module]: cur.d.modules[f.module] });
      Object.assign(w, { feed: f.id, module: f.module, kind: kind.value, title: title.value.trim(), options: options || undefined });
      const [mw, mh] = minSize(w), big = { ...w, w: Math.max(w.w, mw), h: Math.max(w.h, mh) };
      if (fits(big)) Object.assign(w, big); // grown to the new widget's minimum, where there's room
      c?.replaceWith(card(w));
      drawCells();
      done();
    },
  }, libNote, !isPanel && [field('Data', sel), kindField], field('Title', title, cur.d.variables?.length ? 'It can use variables, like $' + cur.d.variables[0].name : null), optsBox,
  buttons(cancel(() => d), !w.lib && me.user && h('button', { type: 'button', onclick: e => { toLib = true; e.target.form.requestSubmit(); } }, 'Apply and save to the library'),
    h('button', { class: 'primary' }, 'Apply'))));
  d.querySelector('h2').after(searchSettings(d.querySelector('form'), { min: 10 })); // widgets with many options
}

// optionsEditor is the Edit dialog's form for the options a widget declares in module.json (when its class has no
// editor of its own), its lists filled from its feed's latest message and history. Its value keeps what it doesn't
// change, and only what was changed is saved, so the others follow the module's defaults.
async function optionsEditor(decls, feed, o) {
  const id = resolve(feed), keys = decls.filter(d => String(d.from).startsWith('history:')).map(d => d.from.slice(8));
  let msgs = [], history;
  if (id && !id.startsWith('*/')) {
    msgs = (await api('/feeds/' + id).catch(() => null))?.data?.slice(-1) || [];
    const q = { feed: id, keys: keys.join(), from: Math.floor(cur.range.from / 1000), to: Math.ceil(cur.range.to / 1000) };
    if (keys.length) history = await api('/history?' + new URLSearchParams(q)).catch(() => undefined);
  }
  const changed = {}, md = modData({ msgs, history, options: decls, values: o });
  const el = ui.col(...ui.optionFields(decls, md, md.opts, (k, v) => { changed[k] = v; }));
  return Object.defineProperty(el, 'value', { get: () => ({ ...o, ...changed }) });
}

function removeWidget(w) {
  cur.d.widgets = cur.d.widgets.filter(x => x !== w);
  cards().find(c => c.w === w)?.remove();
  drawCells();
  updateNav();
}

const feedName = f => f.manifest?.name || f.module;
const kindsOf = f => f.manifest?.widgets?.length ? f.manifest.widgets : [{ name: '' }];
// kindSize is the size a new widget starts at: what the module asks for, within the grid.
const kindSize = (f, k) => {
  const [w, hgt] = k.size || f.manifest?.size || [];
  return [Math.min(w || 4, cols()), hgt || 2];
};

// addFeed puts widget k of feed f at spot, or in the first free spot.
async function addFeed(f, k, spot) {
  const [w, hgt] = kindSize(f, k);
  if (f.id === 'query') await loadPanel();
  else {
    cur.d.modules[f.module] = f.manifest || {};
    await loadWidgets({ [f.module]: cur.d.modules[f.module] });
  }
  const nw = { id: Math.random().toString(36).slice(2, 10), feed: f.id, module: f.module, kind: k.name || '', title: k.lib?.title || '', lib: k.lib?.id, options: k.options && structuredClone(k.options), w, h: hgt, ...(spot || freeSpot(w, hgt)) };
  cur.d.widgets.push(nw);
  const c = card(nw);
  if (f.id !== 'query') c.status.textContent = 'Press Done to start showing data';
  cur.grid.append(c);
  main.querySelector('.empty')?.remove();
  drawCells();
  updateNav();
  c.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
}

// openPalette lists every feed as a module tile, one per widget for modules with several: drag one onto the
// grid, or press its + button.
async function openPalette() {
  const [feeds, lib] = await Promise.all([attempt(() => api('/feeds')), api('/library').catch(() => [])]);
  if (!feeds || !cur?.editing) return;
  const group = f => f.kinds ? 'From the library' : f.id === 'query' ? 'Built in' : f.id.startsWith('server/') ? 'This server' : f.id.startsWith('*/') ? 'All machines' : f.id.split('/')[0];
  const rank = g => g === 'From the library' ? -2 : g === 'Built in' ? -1 : g === 'This server' ? 0 : g === 'All machines' ? 2 : 1;
  const panelFeed = { id: 'query', module: '', label: PANEL.name, online: true, manifest: PANEL };
  // Library widgets (library.go): a tile each, adding a widget that stays the item, as on every dashboard that uses it.
  const libFeeds = lib.map(it => {
    const m = it.feed === 'query' ? PANEL : it.manifest;
    return { id: it.feed, module: it.module, online: true, manifest: m, kinds: [{ ...kindOf(m, it.kind), name: it.kind || '', size: [it.w, it.h], options: it.options, lib: it,
      label: it.title || m?.name || it.feed, sub: it.feed + (it.uses ? ` · on ${it.uses} dashboard${it.uses === 1 ? '' : 's'}` : '') }] };
  });
  const tiles = [panelFeed, ...feeds, ...libFeeds].flatMap(f => (f.kinds || kindsOf(f)).map((k, i, all) => {
    const name = all.length > 1 || k.lib ? k.label : feedName(f), sub = f === panelFeed || k.lib ? k.sub : all.length > 1 ? `${feedName(f)} · ${f.id}` : f.id;
    const t = h('div', { class: 'tile' + (f.online ? '' : ' off'), title: k.description || f.manifest?.description || 'Drag onto the grid', onpointerdown: e => dragFeed(e, f, k, t) },
      icon('grip'), h('span', { class: 'ini', 'aria-hidden': 'true' }, name[0]?.toUpperCase()),
      h('span', { class: 'txt' }, h('b', {}, name), h('small', {}, sub)),
      h('button', { type: 'button', class: 'icon', 'aria-label': `Add ${name} (${sub})`, title: 'Put it in the first free spot', onclick: () => addFeed(f, k) }, icon('plus')),
      k.lib?.edit && h('button', { type: 'button', class: 'icon', 'aria-label': `Delete ${name} from the library`, title: 'Delete from the library', onclick: () => deleteItem(k.lib) }, icon('trash')));
    return { t, g: group(f), name: k.lib ? name.toLowerCase() : `${feedName(f)} ${f.id} ${String(i).padStart(2, '0')}`, text: `${name} ${sub} ${group(f)}`.toLowerCase() };
  })).sort((a, b) => rank(a.g) - rank(b.g) || a.g.localeCompare(b.g) || a.name.localeCompare(b.name));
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

// deleteItem deletes a library widget, asking first; dashboards that use it keep their copy, no longer shared.
async function deleteItem(it) {
  const name = it.title || it.feed, n = it.uses;
  if (!confirm(n ? `Delete “${name}” from the library? ${n} dashboard${n === 1 ? ' uses' : 's use'} it and will keep a copy that is no longer shared.` : `Delete “${name}” from the library?`)) return;
  if (await attempt(() => api(`/library/${it.id}${n ? '?unlink=1' : ''}`, { method: 'DELETE' }), 'Deleted from the library') !== undefined) openPalette();
}

// dragFeed drags a module tile over the grid, showing where it would land, and adds it there on release.
function dragFeed(e, f, k, tile) {
  if (e.button !== 0 || e.target.closest('button') || matchMedia('(max-width: 700px)').matches) return;
  e.preventDefault();
  const [w, hgt] = kindSize(f, k);
  const float = h('div', { class: 'drag-float' }, h('b', {}, tile.querySelector('b').textContent), h('small', {}, f.id));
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
    if (started && spot && ev.type === 'pointerup') addFeed(f, k, spot);
  };
  addEventListener('pointermove', move);
  addEventListener('pointerup', end);
  addEventListener('pointercancel', end);
}

async function save() {
  const { slug, name, public: pub, openControls, theme, css, widgets, owner, time, variables, folder, tags } = cur.d;
  const body = { name, public: pub, openControls, theme, css, owner, time, variables, folder, tags, widgets: widgets.map(({ module, ...w }) => w) };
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
  ui.leave(p.el); // slides out
  p.onclose?.(how);
}
addEventListener('keydown', e => {
  if (e.key === 'Escape' && panel && !document.querySelector('dialog[open]') && !e.target.closest?.('select')) closePanel('cancel');
});

// assistant opens or closes the assistant's chat (assistant.js), told what the viewer is looking at; Ctrl+/ too.
const assistant = async () => (await import('/static/assistant.js')).toggle(() => ({ page: location.pathname + location.search, title: document.title,
  dashboard: cur?.d.slug, from: cur && new Date(cur.range.from).toISOString(), to: cur && new Date(cur.range.to).toISOString(), vars: cur?.vars }));
addEventListener('keydown', e => {
  if (e.key === '/' && (e.ctrlKey || e.metaKey) && me.user && !location.pathname.startsWith('/s/')) {
    e.preventDefault();
    assistant();
  }
});

// settingsPanel edits the dashboard's name, sharing, grid, background and style, previewing every change live.
// Outside edit mode Done saves at once; while editing, the toolbar's Done saves it with the widgets.
function settingsPanel() {
  const d = cur.d, t = d.theme;
  const saved = { theme: { ...t }, css: d.css, name: d.name, public: d.public, openControls: d.openControls, spots: d.widgets.map(w => [w, { ...w }]),
    time: d.time, variables: structuredClone(d.variables), folder: d.folder, tags: d.tags };
  // Versions (organize.js) and the folders to pick from load once, not on every redraw.
  const versions = h('section', { class: 'sec' }), folders = h('datalist', { id: 'folder-list' });
  import('/static/organize.js').then(m => m.versionsSection(versions, d, () => { closePanel(); reload(); }));
  const snapshots = h('section', { class: 'sec' }); // snapshot.js: of the range and variables shown when taken
  import('/static/snapshot.js').then(m => m.snapshotsSection(snapshots, d, () => ({ range: cur.range, vars: cur.vars })));
  api('/dashboards').then(l => folders.replaceChildren(...[...new Set(l.map(b => b.folder).filter(Boolean))].sort().map(f => h('option', { value: f }))), () => {});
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
    Object.assign(d, { css: saved.css, name: saved.name, public: saved.public, openControls: saved.openControls, time: saved.time, variables: structuredClone(saved.variables),
      folder: saved.folder, tags: saved.tags });
    varsChanged();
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
  const bgKind = () => t.bgType || (t.bg?.includes('url(') ? 'image' : t.bg && !t.bg.includes('gradient') ? 'solid' : !t.bg && t.sheet ? 'theme' : 'gradient');
  let type = bgKind();
  const pv = h('div', { class: 'bg-preview' });
  const preview = () => {
    pv.hidden = type === 'shader' || type === 'video';
    pv.style.background = t.bg || 'var(--bg)';
  };

  const row = (label, ...ctl) => h('div', { class: 'row' }, h('span', {}, label), ...ctl);
  // The variables' pickers preview at the top; widgets use them once saved.
  let varTimer = 0;
  const varsChanged = () => {
    clearTimeout(varTimer);
    varTimer = setTimeout(async () => {
      const mine = cur, choices = await loadChoices(d, cur.range);
      if (cur !== mine) return;
      cur.choices = choices;
      cur.vars = pickVars(d, cur.vars, choices);
      drawTools();
    }, 400);
  };
  const KINDS = [['agent', 'Agents'], ['values', 'Values of a label'], ['custom', 'A list'], ['text', 'Text']];
  const variable = (v, i, list) => {
    const set = (k, x) => {
      if (x === '' || x == null || x === false) delete v[k];
      else v[k] = x;
      varsChanged();
    };
    const box = (label, k, placeholder, hint) => field(label, ui.input(v[k] || '', x => set(k, x.trim()), { label, placeholder }), hint);
    return h('div', { class: 'var-edit' },
      h('div', { class: 'ui-row' },
        field('Name', ui.input(v.name, x => set('name', x.trim()), { label: 'Name', placeholder: 'host' })),
        field('Kind', ui.select(KINDS, v.kind, x => {
          v.kind = x;
          if (x === 'custom') v.values ||= [];
          varsChanged();
          render();
        }, { label: 'Kind' })),
        h('button', { type: 'button', class: 'icon', 'aria-label': `Remove the variable ${v.name}`, title: 'Remove', onclick: () => { list.splice(i, 1); varsChanged(); render(); } }, icon('x'))),
      box('Label', 'label', 'Default: the name'),
      v.kind === 'values' && [box('Label name', 'label_name', 'unit', 'Its values in the log store are the choices.'),
        box('Query', 'query', '{module="logs"}', 'Optional: only the values of lines this log query matches in the time range.')],
      v.kind === 'custom' && field('Values', ui.input((v.values || []).join(', '), x => {
        v.values = x.split(',').map(y => y.trim()).filter(Boolean);
        varsChanged();
      }, { label: 'Values', placeholder: 'a, b, c' }), 'Separated by commas.'),
      box('Default', 'default', v.kind === 'text' ? '' : 'Default: the first choice'),
      v.kind !== 'text' && ui.toggle('Several values can be picked', !!v.multi, on => set('multi', on)));
  };
  const sec = (title, ...kids) => h('section', { class: 'sec' }, h('h3', { class: 'label' }, title), ...kids);
  const themePx = v => parseFloat(getComputedStyle(document.documentElement).getPropertyValue(v)) || 16; // the theme's, when not set here
  const slider = (label, k, min, max, def, unit, step = 1) => row(label, ui.slider(+(t[k] || def), v => set(k, v), { min, max, step, unit, label }));
  const custom = () => delete t.preset; // a hand-picked color: no preset (as dashboards saved before themes had) any more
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
  const useTheme = async th => {
    const css = !th.file ? '' : await attempt(() => fetch('/static/themes/' + th.file).then(r => r.ok ? r.text() : Promise.reject(new Error(`${th.name}: ${r.statusText}`))));
    if (css == null) return;
    for (const k of Object.keys(t)) if (!GRID_KEYS.includes(k)) delete t[k];
    if (css) Object.assign(t, { sheet: css, sheetName: themeName(css, th.file) });
    type = bgKind();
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
        return [row('Shape', ui.radios([['radial', 'Radial'], ['linear', 'Linear']], t.bgShape || 'radial', v => {
          delete t.bgPos;
          set('bgShape', v === 'radial' ? '' : v);
          render();
        }, { label: 'Shape' })), colors, t.bgShape === 'linear' ? slider('Angle', 'bgPos', 0, 360, 180, '°') : slider('Glow position', 'bgPos', 0, 100, 20, '%')];
      case 'shader': {
        const err = h('p', { class: 'error', role: 'alert' });
        fxFail = msg => (err.textContent = msg);
        const own = !SHADERS.includes(t.shader || 'aurora');
        let timer = 0;
        return [row('Effect', ui.select([...SHADERS.map(s => [s, s[0].toUpperCase() + s.slice(1)]), ['custom', 'Your own GLSL']],
          own ? 'custom' : t.shader || 'aurora', async v => {
            set('shader', v === 'custom' ? (await import('/static/shaders.js')).TEMPLATE : v);
            render();
          }, { label: 'Effect' })),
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
    theme: 'The theme sets the background. Pick one above to use your own instead.',
    shader: 'Shaders draw a moving background with the graphics card, from the two colors and the accent.',
    image: 'The image covers the screen. An upload is stored right away, up to 20 MB.',
    video: 'The video covers the screen, stays muted, loops and pauses while the tab is hidden. An upload is stored right away, up to 20 MB.',
  };

  const sections = () => {
    const plain = !t.sheet && !t.preset && !['base', 'accent', 'text', 'cardColor'].some(k => t[k]); // UniDash's own look
    const themeButtons = THEMES.map(th => h('button', { type: 'button', class: 'preset', 'aria-pressed': String(th.file ? t.sheetName === th.name : plain), onclick: () => useTheme(th) },
      h('span', { class: 'pv', style: `background: radial-gradient(circle at 20% 0%, ${th.pv[0]}, ${th.pv[1]} 90%)` },
        h('i', { style: 'background: ' + th.pv[2] }), h('i', { style: 'background: ' + th.pv[2] }), h('b', { style: 'background: ' + th.pv[3] })), th.name));
    const swatches = ACCENTS.map(c => h('button', {
      type: 'button', class: 'swatch', style: '--c: ' + c, title: c, 'aria-label': 'Accent ' + c, 'aria-pressed': String((t.accent || (t.sheet ? '' : ACCENTS[0])).toLowerCase() === c),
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
        ui.toggle('Anyone can view it without logging in', d.public, v => (d.public = v)),
        ui.toggle('Viewers can use its buttons too (turn on, shut down…)', d.openControls, v => (d.openControls = v)),
        h('p', { class: 'hint' }, 'Viewers without a login see and press no more than whoever saved it last may.'),
        d.share && row('Who can see it', h('button', { type: 'button', onclick: shareDialog }, 'Choose…')),
        row('Folder', h('input', { value: d.folder || '', maxlength: 100, list: 'folder-list', placeholder: 'None', 'aria-label': 'Folder', oninput: e => (d.folder = e.target.value) }), folders),
        row('Tags', h('input', { value: (d.tags || []).join(', '), placeholder: 'Separated by commas', 'aria-label': 'Tags',
          oninput: e => (d.tags = e.target.value.split(',').map(x => x.trim()).filter(Boolean)) })),
        h('p', { class: 'hint' }, 'The dashboard list groups dashboards by folder; search and the tag chips find them. Up to 10 tags.')),
      sec('Time and variables',
        row('Time range', ui.select([...RANGES, ...quick(d.time || DEFAULT_TIME) ? [] : [['saved', spanText(d.time)]], ...quick(cur.time) || cur.time === d.time ? [] : [['shown', 'As shown now: ' + spanText(cur.time)]]],
          quick(d.time || DEFAULT_TIME) ? (d.time || DEFAULT_TIME).from : 'saved', v => {
            if (v !== 'saved') d.time = v === 'shown' ? { ...cur.time } : { from: v, to: 'now' };
          }, { label: 'Time range' })),
        h('p', { class: 'hint' }, 'What it opens with. Viewers can pick another at the top; theirs is kept in the address, not here.'),
        (d.variables ||= []).map(variable),
        h('div', {}, ui.button('Add variable', () => {
          const names = new Set(d.variables.map(v => v.name));
          let n = 1;
          while (names.has('var' + n)) n++;
          d.variables.push({ name: 'var' + n, kind: 'custom', values: ['a', 'b'] });
          varsChanged();
          render();
        }, { icon: 'plus', small: true })),
        h('p', { class: 'hint' }, 'Variables are pickers at the top. A widget’s data can use them, like $host/system, and so can its title.')),
      sec('Grid',
        row('Columns', ui.select([...new Set([6, 8, 12, 16, 24, n])].sort((a, b) => a - b).map(c => [c, c + ' columns']), n, v => {
          setCols(v);
          changed();
        }, { label: 'Columns' })),
        slider('Row height', 'row', 40, 200, 80, 'px', 4),
        slider('Gap between widgets', 'gap', 0, 40, 12, 'px'),
        ui.toggle('Show the grid while editing', t.showGrid !== 'no', v => set('showGrid', v ? '' : 'no'))),
      sec('Background',
        ui.segmented([['solid', 'Solid'], ['gradient', 'Gradient'], ['shader', 'Shader'], ['image', 'Image'], ['video', 'Video']], type, v => {
          type = v;
          fxFail = failToast;
          set('bgType', v);
          render();
        }, { label: 'Background' }),
        pv, background(), hints[type] && h('p', { class: 'hint' }, hints[type])),
      sec('Style',
        h('div', { class: 'presets', role: 'group', 'aria-label': 'Themes' }, themeButtons),
        h('p', { class: 'hint' }, 'Themes set fonts, corners, cards, backgrounds, charts and maps. Ember, Forest, Mono, Outrun, Deep Space, Lava Lamp and Abyss have moving wallpapers.'),
        t.sheet && h('div', { class: 'row' }, h('span', {}, 'Theme ', h('b', {}, t.sheetName || 'imported')),
          h('button', { type: 'button', class: 'ghost', onclick: () => { delete t.sheet; delete t.sheetName; changed(); render(); } }, 'Remove')),
        h('div', { class: 'row' }, h('span', {}, 'Theme file'), h('div', { class: 'ui-row' },
          ui.button('Import…', () => importTheme(t, () => { type = bgKind(); changed(); render(); }), { icon: 'upload', small: true }),
          ui.download('Export', () => exportTheme(d), { filename: `${d.slug}.theme.css`, type: 'text/css', small: true }),
          ui.download('Template', new URL('/static/theme.css', location.href), { filename: 'unidash-theme.css', small: true, kind: 'ghost' }))),
        row('Accent', h('div', { class: 'swatches' }, swatches,
          h('label', { class: 'plus', title: 'Any color' }, icon('plus', 14), h('input', {
            type: 'color', value: t.accent || ACCENTS[0], 'aria-label': 'Any accent color',
            oninput: e => {
              custom();
              set('accent', e.target.value);
              for (const s of swatches) s.setAttribute('aria-pressed', 'false');
            },
          })))),
        ui.toggle('Widgets on cards', t.cards !== 'off', v => set('cards', v ? '' : 'off')),
        slider('Card opacity', 'cardOpacity', 0, 100, 72, '%'),
        slider('Corner radius', 'radius', 0, 32, themePx('--radius'), 'px'),
        slider('Card blur', 'blur', 0, 40, themePx('--blur'), 'px'),
        row('Font', ui.select([...t.sheet ? [['', 'From the theme']] : [], ...FONTS.map(([name, v]) => [v, name]),
          ...(t.font && !FONTS.some(([, v]) => v === t.font) ? [[t.font, 'Custom']] : [])],
        t.font || (t.sheet ? '' : FONTS[0][1]), v => set('font', v), { label: 'Font' }))),
      versions,
      snapshots,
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
  scroll.before(searchSettings(scroll));
  const render = () => {
    const top = scroll.scrollTop;
    scroll.replaceChildren(...sections());
    scroll.scrollTop = top;
    preview();
  };
  render();
}

// shareDialog sets which users and groups see or change the dashboard, and for admins its owner. Saved at once.
async function shareDialog() {
  const d = cur.d;
  const [users, all] = await Promise.all([api(`/dashboards/${d.slug}/share`), me.admin ? api('/users') : []]);
  const label = u => u.group ? `${u.name} (group)` : u.name;
  const pick = u => h('select', { name: u.name, 'aria-label': 'Access for ' + label(u), 'data-group': u.group && '1' },
    [['', u.all ? 'Sees it (all shared dashboards)' : 'No access'], ['view', 'Can view'], ['edit', 'Can view and change']]
      .map(([v, t]) => h('option', { value: v, selected: u.access === v }, t)));
  const rows = users.map(u => field(label(u), pick(u)));
  const owner = me.admin && h('select', {}, h('option', { value: '' }, 'Nobody: shared'),
    all.filter(u => !u.admin).map(u => h('option', { value: u.name, selected: u.name === d.owner }, u.name)));
  const box = modal('Who can see it', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const sel = rows.map(r => r.querySelector('select')), of = g => Object.fromEntries(sel.filter(s => !!s.dataset.group === g).map(s => [s.name, s.value]));
      const body = { users: of(false), groups: of(true) };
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

// With organizations on (orgs.go), an organization's admin gets its settings; the server's admins get the server's too.
const roleName = () => (me.orgsOn ? me.orgName + ' · ' : '') + (me.serverAdmin ? 'Admin' : me.admin ? 'Organization admin' : 'User');
const settingsTitle = () => me.serverAdmin ? 'Server settings' : 'Organization settings';

async function switchOrg(id) {
  if (await attempt(() => api('/me/org', { method: 'POST', body: { org: id } })) !== undefined) location.assign('/');
}

async function settingsDialog() {
  const body = h('div', {}, 'Loading…');
  const d = modal(settingsTitle(), body, buttons(h('button', { class: 'primary', onclick: () => d.close() }, 'Close')));
  d.classList.add('admin-settings'); // guardStyles
  d.querySelector('h2').after(searchSettings(body));
  const fill = async () => {
    // imported late: they import this file
    const [{ backupsSection, availabilitySection }, users, { auditSection }, { historySection, recordingSection, tracesSection }, { tokensSection }, { clusterSection }, orgs] = await Promise.all([
      import('/static/backups.js'), import('/static/users.js'), import('/static/logs.js'), import('/static/history.js'), import('/static/tokens.js'), import('/static/cluster.js'),
      import('/static/orgs.js')]);
    const server = me.serverAdmin; // the rest is the organization's, or everything while organizations are off
    body.replaceChildren(...await Promise.all([sourcesSection(fill), agentsSection(fill), server && import('/static/catalog.js').then(m => m.catalogSection(fill)),
      server ? users.usersSection(changed, me.orgsOn) : users.groupsSection(fill), me.orgsOn && orgs.membersSection(fill),
      server && users.loginsSection(changed), server && users.loginSection(changed), tokensSection(), server && rulesSection(),
      (server || me.orgsOn) && historySection(server, me.orgsOn && me.orgName), server && tracesSection(), recordingSection(), server && backupsSection(fill), availabilitySection(), server && me.cluster && clusterSection(), auditSection(server),
      server ? orgs.orgsSection(fill) : me.orgsOn && orgs.usageSection(), server && import('/static/assistant.js').then(m => m.assistantSection()),
      server && import('/static/places.js').then(m => m.placesSection())].filter(Boolean)));
    if (server) await markProvisioned(body);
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
        mods[i.module]?.blocked ? h('span', { class: 'badge crashed', title: mods[i.module].blocked }, 'blocked')
          : i.off && h('span', { class: 'badge crashed', title: i.off }, 'stopped'),
        provBadge(i)),
      h('button', { onclick: () => showLogs({ feed: 'server/' + i.name }) }, 'Logs'),
      mods[i.module]?.push && h('button', { onclick: () => pushDialog(i, mods[i.module], fill) }, 'Push key'),
      h('button', { onclick: () => sourceDialog(i, mods, fill), disabled: provLocked(i) }, 'Edit'),
      h('button', { onclick: () => remove(i), disabled: provLocked(i) }, 'Remove')))),
    h('div', {}, h('button', { onclick: () => sourceDialog(null, mods, fill) }, 'Add source')));
}

// pushDialog shows where devices push to a source whose module takes pushes (docs/modules.md, Pushes from devices),
// and makes, replaces or removes its push key. A new key is shown once, like a token's.
function pushDialog(i, m, fill) {
  const addr = `${location.origin}/api/push/${i.name}`;
  const body = h('div');
  const set = async (method, ok) => {
    const r = await attempt(() => api(`/instances/${i.name}/push-key`, { method }), ok);
    if (r === undefined) return;
    i.pushKey = method === 'POST';
    draw(r.key);
    fill();
  };
  const draw = key => body.replaceChildren(
    h('p', { class: 'hint' }, m.push === 'stdin' ? "Each push goes to the module's run script, which turns it into messages." : 'Each push becomes a message of this source.'),
    field('Push address', h('input', { class: 'cmd', readOnly: true, value: addr, onfocus: ev => ev.target.select() }),
      'POST JSON or a form, or GET with fields in the URL (?temp=21.5). Send the key as "Authorization: Bearer <key>" or as the password of basic auth; devices that can only call a URL add ?key=<key>, but a URL can end up in logs on the way.'),
    ...(key ? [h('p', {}, "Copy the key now: it's shown only once."),
      h('textarea', { class: 'cmd', readOnly: true, rows: 1, value: key, onfocus: ev => ev.target.select() })]
      : [h('p', { class: 'hint' }, i.pushKey ? 'It has a key. Replacing it stops the old one at once.' : 'It has no key yet, so it takes no pushes.')]),
    buttons(i.pushKey && h('button', { type: 'button', onclick: () => confirm(`Remove the push key of ${i.name}? Devices using it stop getting through.`) && set('DELETE', 'Push key removed') }, 'Remove key'),
      h('button', { type: 'button', onclick: () => (!i.pushKey || confirm('Replace the key? Devices using the old one stop getting through.')) && set('POST') }, i.pushKey ? 'Replace key' : 'Make key'),
      h('button', { type: 'button', class: 'primary', onclick: () => d.close() }, 'Done')));
  draw();
  const d = modal(`Pushes to ${i.name}`, body);
}

// Items from provisioning files (docs/provisioning.md) are read-only unless their file says editable.
export const provLocked = x => !!x?.provisioned && !x.editable;
export const provBadge = x => x?.provisioned && h('span', { class: 'badge neutral', title: `From ${x.provisioned}${x.editable ? ': changes last until the file changes' : ': change the file instead'}` }, 'Provisioned');

// markProvisioned badges the settings forms (data-setting: their name in state.json) a provisioning file sets, and
// locks them unless it says editable.
async function markProvisioned(el) {
  const set = (await api('/provisioning').catch(() => ({}))).settings || {};
  for (const f of el.querySelectorAll('form[data-setting]')) {
    const p = set[f.dataset.setting];
    if (!p) continue;
    f.prepend(provBadge(p));
    if (provLocked(p)) for (const i of f.elements) i.disabled = true;
  }
}

const showLogs = async what => (await import('/static/logs.js')).logsDialog(what);

// capLine lists what a module can do, colored by risk, and the programs it needs. A widget.js counts as high risk
// whatever the capabilities say: it runs in every viewer's browser with their permissions.
const risks = { power: 'high', control: 'high', shell: 'critical', 'remote-desktop': 'critical', 'widget.js': 'high', 'elements.js': 'high' };
const capLine = m => m.capabilities?.length ? h('p', { class: 'hint' }, 'Can: ',
  [...m.capabilities, ...(m.widget ? ['widget.js'] : []), ...(m.elementsJS ? ['elements.js'] : [])].map(c => h('span', { class: 'badge ' + (risks[c] || ''), title: (risks[c] || 'normal') + ' risk' + (c.endsWith('.js') ? ": its code runs in every viewer's browser, with their permissions" : '') }, c)),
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
    inst?.runAs?.startsWith('deleted:') && h('option', { value: inst.runAs, selected: true }, `${inst.runAs.slice(8)} (deleted: it doesn't run)`),
    users.map(u => h('option', { value: u.name, selected: u.name === inst?.runAs }, u.name + (u.admin ? ' (admin)' : ''))));
  const name = h('input', { value: inst?.name || '', required: true, pattern: '[a-z0-9][a-z0-9\\-]*', maxlength: 64, disabled: !!inst });
  const box = h('div', { class: 'settings' });
  const internal = h('input', { type: 'checkbox', checked: !!inst?.internal }); // server admins only: the server drops it for others
  const mod = h('select', { required: true, disabled: !!inst, onchange: () => showSettings() },
    Object.entries(mods).map(([id, m], _, all) => h('option', { value: id, selected: inst?.module === id },
      all.filter(([, o]) => o.name === m.name).length > 1 ? `${m.name} (folder ${id}${m.version ? ', version ' + m.version : ''})` : m.name)));
  let auto = !inst;
  name.addEventListener('input', () => (auto = false));
  const showSettings = () => {
    const m = mods[mod.value] || {};
    if (auto) name.value = mod.value;
    box.replaceChildren(...[m.description && h('p', { class: 'hint' }, m.description), capLine(m),
      m.blocked && h('p', { class: 'warn' }, "Can't run on this server: " + m.blocked),
      ...(m.settings || []).filter(s => s.role !== 'agent' && !s.moved).map(s => settingField(s, inst?.settings?.[s.key], !!inst))].filter(Boolean));
  };
  showSettings();
  const d = modal(inst ? `Edit ${inst.name}` : 'Add a server source', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const settings = readSettings(box);
      if (await attempt(() => api('/instances/' + name.value, { method: 'PUT', body: { module: mod.value, settings, runAs: runAs.value, internal: internal.checked } }), 'Saved') === undefined) return;
      d.close();
      fill();
    },
  }, field('Module', mod), field('Name', name, 'Lowercase letters, digits and dashes. Its feed is server/<name>.'), box,
  field('Runs as', runAs, 'What the module may do through the API: as a user, only what that user may see and press; full access reads every feed and presses every button. Its actions show in the audit log either way.'),
  me.serverAdmin && me.orgsOn && h('label', { class: 'check', title: 'An organization’s sources may not reach this server, loopback or cloud metadata (169.254.x.x); main-organization sources aren’t limited. The organization’s admin saving it again takes this back.' },
    internal, 'May reach internal addresses (this server, loopback, cloud metadata)'),
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
  d.querySelector('h2').after(searchSettings(d.querySelector('form'), { min: 10 })); // modules with many settings
}

async function agentsSection(fill) {
  const list = await api('/agents');
  const remove = async a => {
    if (confirm(`Remove the agent ${a.name}? Its token stops working.`) && await attempt(() => api('/agents/' + a.name, { method: 'DELETE' })) !== undefined) fill();
  };
  return h('section', {}, h('h3', {}, 'Agents'),
    h('p', { class: 'hint' }, 'Other machines that run modules and stream them to this server.'),
    h('ul', { class: 'list' }, list.map(a => h('li', {},
      h('span', {}, h('i', { class: 'dot' + (a.online ? ' on' : '') }), a.name, ' ', agentSummary(a), provBadge(a)),
      h('button', { onclick: () => showLogs({ agent: a.name, modules: a.modules }) }, 'Logs'),
      h('button', { onclick: () => agentConfigDialog(a, fill), disabled: provLocked(a) }, 'Configure'),
      h('button', { onclick: () => remove(a), disabled: provLocked(a) }, 'Remove')))),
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
  return [h('small', {}, ['online', a.instance && 'on ' + a.instance, a.address, !mods && (a.modules.filter(m => m !== 'agent').join(', ') || 'no modules'),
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
      if (r && typeof r === 'object') answer.replaceChildren(ui.keyValue(Object.fromEntries(Object.entries(r).map(([k, v]) => [labels.get(k) || k, agentValue(k, v)]))));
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
      m.manifest ? (m.manifest.settings || []).filter(s => s.role !== 'server' && !s.moved).map(s => settingField(s, m.settings?.[s.key], true))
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
    c.online ? `Online${c.instance ? ', on ' + c.instance : ''}. Changes apply right away.` : 'Offline. Changes apply as soon as it is online.'),
  h('fieldset', {}, h('legend', {}, 'Agent data'),
    h('p', { class: 'hint' }, 'What the agent reports about itself on its agent feed.'),
    h('label', { class: 'check' }, useDefault, 'Use the default fields'), pickBox,
    field('Send every (seconds)', every, "0 means only when a module's status changes, or on request."),
    h('div', {}, ask), answer),
  rows.map(r => r.box), rows.every(r => r.id === 'agent') && h('p', { class: 'hint' }, 'No modules yet. The agent reports them when it connects.'),
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
  d.querySelector('h2').after(searchSettings(d.querySelector('form'), { min: 10 }));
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
        h('textarea', { class: 'cmd', readOnly: true, rows: 2, value: `sudo ./install.sh agent ${location.origin}${a.pin ? ' ' + a.pin : ''}`, onfocus: ev => ev.target.select() }),
        h('p', {}, 'When it asks for the agent token, paste this:'),
        h('input', { class: 'cmd', readOnly: true, value: a.token, onfocus: ev => ev.target.select() }),
        h('p', { class: 'hint' }, 'The token stays off the command line, where the process list, the shell\'s history and sudo\'s log would keep it. It is shown only once: if you lose it, remove the agent and add it again.'),
        buttons(h('button', { class: 'primary', onclick: () => d.close() }, 'Done'))));
    },
  }, field('Name', name, 'Like gaming-pc: lowercase letters, digits and dashes.'), buttons(cancel(() => d), h('button', { class: 'primary' }, 'Create'))));
}

async function rulesSection() {
  const [r, profiles] = await Promise.all([api('/rules'), api('/rules/profiles')]);
  const KB = 1 << 10, MB = 1 << 20, GB = 1 << 30;
  const num = (v, attrs, unit = MB) => h('input', { type: 'number', min: 0, step: 'any', value: +(v / unit).toFixed(3), required: true, ...attrs });
  const rate = num(r.maxRate), msg = num(r.maxMessage, { min: 0.001, max: 64 }), keep = num(r.maxKeep), logdb = num(r.maxLogDB, {}, GB);
  const read = h('input', { type: 'checkbox', checked: r.agentRead });
  // The log store's limits: [rule, input, unit]. A profile fills them in together.
  const logs = [['maxLogStore', num(r.maxLogStore, {}, GB), GB], ['maxLogMemory', num(r.maxLogMemory, { min: 1 }), MB],
    ['logChunk', num(r.logChunk, { min: 16, max: 65536 }, KB), KB], ['logChunkAge', num(r.logChunkAge, { min: 1, max: 1440, step: 1 }, 60), 60],
    ['logFastFor', num(r.logFastFor, { max: 168 }, 3600), 3600],
    ['maxLogRate', num(r.maxLogRate, { step: 1 }, 1), 1],
    ['maxLogLine', num(r.maxLogLine, { min: 1, max: 4096 }, KB), KB], ['maxStreams', num(r.maxStreams, { min: 1, step: 1 }, 1), 1],
    ['agentSpool', num(r.agentSpool), MB], ['querySplit', num(r.querySplit, { step: 1 }, 60), 60],
    ['queryParallel', num(r.queryParallel, { min: 1, max: 256, step: 1 }, 1), 1], ['queryCache', num(r.queryCache), MB], ['queryRecent', num(r.queryRecent), MB],
    ['maxSpanRate', num(r.maxSpanRate, { step: 1 }, 1), 1], ['maxProfile', num(r.maxProfile, { max: 64 }), MB], ['maxSpansRead', num(r.maxSpansRead, { step: 1 }, 1), 1],
    ['pushItems', num(r.pushItems, { min: 1, step: 1 }, 1), 1], ['pushOutput', num(r.pushOutput, { min: 1 }), MB],
    ['pushReading', num(r.pushReading, { min: 1, max: 4096, step: 1 }, 1), 1], ['pushDecoding', num(r.pushDecoding, { min: 1, max: 4096, step: 1 }, 1), 1],
    ['pushBodyTime', num(r.pushBodyTime, { min: 1, max: 3600, step: 1 }, 1), 1], ['sourcePushRate', num(r.sourcePushRate, { step: 1 }, 1), 1],
    ['maxRecords', num(r.maxRecords, { min: 1, max: 10000000, step: 1 }, 1), 1]];
  const logIn = Object.fromEntries(logs.map(([k, el]) => [k, el]));
  const cacheUrl = h('input', { value: r.queryCacheUrl || '', placeholder: 'redis://user:password@host:6379/0 or memcached://user:password@host:11211' });
  const durability = h('select', {}, h('option', { value: 'safe', selected: r.logDurability !== 'fast' }, 'Safe: on disk before a push is answered'),
    h('option', { value: 'fast', selected: r.logDurability === 'fast' }, 'Fast: on disk once compressed'));
  const profile = h('select', {
    onchange: () => {
      const p = profiles[profile.value];
      for (const [k, el, unit] of logs) el.value = +(p[k] / unit).toFixed(3);
      durability.value = p.logDurability;
    },
  }, [['small', 'Small: a Raspberry Pi'], ['server', 'Server'], ['cluster', 'Cluster node']].map(([v, t]) => h('option', { value: v, selected: v === (r.profile || 'server') }, t)));
  return h('section', {}, h('h3', {}, 'Rules'),
    h('p', { class: 'hint' }, 'Failsafe limits for agents. Within them, data is sent the moment a module prints it.'),
    h('form', {
      'data-setting': 'rules',
      onsubmit: e => {
        e.preventDefault();
        const body = { maxRate: Math.round(rate.value * MB), maxMessage: Math.round(msg.value * MB), maxKeep: Math.round(keep.value * MB),
          maxLogDB: Math.round(logdb.value * GB), agentRead: read.checked, profile: profile.value, logDurability: durability.value, queryCacheUrl: cacheUrl.value.trim(),
          ...Object.fromEntries(logs.map(([k, el, unit]) => [k, Math.round(el.value * unit)])) };
        attempt(() => api('/rules', { method: 'PUT', body }), 'Rules saved');
      },
    },
    field('Upload limit per agent (MB/s)', rate, '0 means unlimited. Agents over it are slowed down, not cut off.'),
    field('Largest message (MB)', msg, 'Bigger messages are dropped and shown as an error.'),
    field('Recent data kept per feed (MB)', keep, 'Sent to a widget when it opens. Modules also set how many messages they keep.'),
    field('History storage limit (GB)', logdb, 'Disk space for stored history: readings and other module tables. The oldest goes first. 0 means no limit. Default 2.'),
    field('Records per feed and table', logIn.maxRecords, 'Rows each source or agent keeps in each records table of its module, like a network map\'s devices. Writes past it are refused. The profile below fills it in.'),
    h('label', { class: 'check' }, read, "Agents' modules can read and refresh other machines' data"),
    h('fieldset', {}, h('legend', {}, 'Logs'),
      h('p', { class: 'hint' }, 'For modules that write logs, like the journal. A profile fills these in for the machine; each can still be changed.'),
      field('Profile', profile),
      field('Log storage limit (GB)', logIn.maxLogStore, 'Disk space for log lines. The oldest go first. 0 means no limit.'),
      field('Memory for recent lines (MB)', logIn.maxLogMemory, 'Lines wait here, and are searched here, until they are compressed and written. More memory means fewer, bigger writes.'),
      field('Durability', durability, 'Safe also writes new lines to a log on disk, and answers a push or confirms an agent\'s lines once they are there (pushes waiting together share one sync), so a crash loses nothing. Fast skips that for speed: a crash loses what is still in memory, a normal stop loses nothing.'),
      field('Chunk size (KB)', logIn.logChunk, 'How many lines are compressed together.'),
      field('Chunk age (minutes)', logIn.logChunkAge, 'The longest new lines of a stream wait in memory to be compressed together, or a third of it once the stream is quiet. Longer makes fewer, bigger chunks of quiet streams: smaller on disk, quicker to search. With Fast durability at most 15, as a crash loses what is in memory.'),
      field('Fast chunks for (hours)', logIn.logFastFor, 'Chunks this new are kept in a format searches read several times faster, about a third bigger on disk; then they are rewritten smaller. 0 writes them small at once.'),
      field('Lines a second per feed', logIn.maxLogRate, 'Faster sources are slowed down, not cut off. 0 means no limit.'),
      field('Longest line (KB)', logIn.maxLogLine, 'Longer lines are cut.'),
      field('Label combinations per feed', logIn.maxStreams, 'Past this, lines with new combinations keep their labels as fields instead.'),
      field("Agents' log queue (MB)", logIn.agentSpool, 'Each agent keeps its log lines on its disk until the server confirms it saved them, so none are lost while the server is away. Past this, the oldest go first.'),
      field('Split queries every (minutes)', logIn.querySplit, 'A longer search or chart runs in parts of this much time, several at once. 0 means never split.'),
      field('Parts of a query at once', logIn.queryParallel, 'More is faster on a machine with more cores.'),
      field('Results cache (MB)', logIn.queryCache, "Charts over past hours and days are kept here, so they don't have to be counted again. 0 turns it off."),
      field('Newest counts (MB)', logIn.queryRecent, 'The counts of the newest part of a chart, where lines still arrive, are kept here, so a chart asked again only counts the lines that came since. It works with the results cache on. 0 turns it off.'),
      field('Keep cached results in', cacheUrl, 'Empty keeps them in memory. A Redis or memcached address keeps them there instead, shared by all the servers of a cluster. rediss:// and memcacheds:// connect with TLS; add ?ca=/path/to/ca.pem when its certificate is from your own CA.')),
    h('fieldset', {}, h('legend', {}, 'Traces and profiles'),
      h('p', { class: 'hint' }, 'Spans and profiles are kept in the log store too, so its limits above apply to them. The profile fills these in as well.'),
      field('Spans a second per feed', logIn.maxSpanRate, 'Faster sources are slowed down, not cut off. 0 means no limit.'),
      field('Longest profile (MB)', logIn.maxProfile, 'Uncompressed. Bigger profiles are refused, with the reason. 0 means no limit.'),
      field('Spans read per search', logIn.maxSpansRead, 'A trace search or lookup that would read more stops with an error: give it a shorter time range. 0 means no limit.')),
    h('fieldset', {}, h('legend', {}, 'Pushes'),
      h('p', { class: 'hint' }, "What one push of logs, spans or profiles to this server's own address may cost, so no sender can take its memory. The profile fills these in as well; receiver modules take the same as settings of their own."),
      field('Lines, spans or profiles per push', logIn.pushItems, 'Bigger pushes are refused, saying to send smaller batches.'),
      field('Largest push, expanded (MB)', logIn.pushOutput, 'What a push becomes as lines or spans, the labels and attributes they share counted for each. Past it, a push (or its remaining spans) is refused.'),
      field('Pushes read at once', logIn.pushReading, 'Their bodies are held in memory, up to 10 MB each.'),
      field('Pushes decoded at once', logIn.pushDecoding, 'At most as many as are read at once. More is faster on a machine with more cores and memory.'),
      field('Time to send a push (seconds)', logIn.pushBodyTime, 'A body that takes longer is refused, so slow senders can\'t hold up the others.'),
      field('Pushes from devices a second per source', logIn.sourcePushRate, 'For server sources whose module takes pushes from devices. Faster senders get 429 and should try again. 0 means no limit.')),
    buttons(h('button', { class: 'primary' }, 'Save rules'))));
}

// The widget of modules with a layout and no widget.js: the layout, drawn live by ui.layout.
customElements.define('w-layout', class extends HTMLElement {
  connectedCallback() { this.view || this.append(this.view = ui.layout(layoutOf(this.manifest, this.kind), this)); }
  push(data, feed) { this.connectedCallback(); this.view.push(data, feed); }
  range(r) { this.view?.range(r); }
  options(o) { this.view?.options(o); }
});

// The fallback widget for modules without a widget.js or a layout: shows the latest message.
customElements.define('w-json', class extends HTMLElement {
  push(data) {
    this.replaceChildren(data && typeof data === 'object' && !Array.isArray(data) ? ui.keyValue(data)
      : h('pre', {}, typeof data === 'string' ? data : JSON.stringify(data, null, 2)));
  }
});

if (!location.pathname.startsWith('/s/')) me = await api('/me').catch(() => me); // a snapshot asks for nothing but itself
showInvites();
const back = new URLSearchParams(location.search); // the single sign-on pages' links back (oidc.go ssoPage)
if (back.has('login') || back.has('account')) {
  history.replaceState(null, '', location.pathname);
  if (!me.user) loginDialog();
  else if (back.has('account')) accountDialog();
}
route();
