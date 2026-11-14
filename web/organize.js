// Organizing dashboards: the dashboard list (folders, tags, search, favorites and each user's home), a dashboard's
// versions (in its settings), playlists (/play/<slug>) and kiosk mode (?kiosk). app.js imports this file when needed.

import * as ui from './ui.js';
import { h, icon, field } from './ui.js';
import { api, attempt, toast, modal, buttons, cancel, link, openDashboard } from '/static/app.js';

const saved = { // per-browser conveniences, so they may be missing
  get: k => { try { return JSON.parse(localStorage.getItem('unidash.' + k)); } catch { return null; } },
  set: (k, v) => { try { localStorage.setItem('unidash.' + k, JSON.stringify(v)); } catch { /* private window */ } },
};
const ago = s => s ? new Date(s * 1000).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' }) : 'Before versions were kept';

// ---- the dashboard list

// homePage fills main with the dashboards: a search box, a chip per tag, starred ones first, then by folder
// (each folder folds away), and the playlists. list is GET /api/dashboards.
export async function homePage(main, list, me, { newDashboard, importDashboard }) {
  const playlists = await api('/playlists').catch(() => []);
  const closed = new Set(saved.get('closedFolders') || []), picked = new Set();
  let q = '';
  const body = h('div', { class: 'org' });
  const tags = [...new Set(list.flatMap(d => d.tags || []))].sort();
  const search = h('input', { type: 'search', placeholder: 'Search by name, tag or folder', 'aria-label': 'Search dashboards', oninput: e => { q = e.target.value; draw(); } });
  const chips = tags.length > 0 && h('div', { class: 'chips', role: 'group', 'aria-label': 'Tags' }, tags.map(t => h('button', {
    type: 'button', class: 'ui-chip', 'aria-pressed': 'false',
    onclick: e => {
      picked.has(t) ? picked.delete(t) : picked.add(t);
      e.currentTarget.setAttribute('aria-pressed', String(picked.has(t)));
      draw();
    },
  }, t)));

  const star = async d => {
    const favorites = list.filter(b => !!b.favorite !== (b === d)).map(b => b.slug); // d flips
    if (await attempt(() => api('/me/favorites', { method: 'PUT', body: { favorites } })) === undefined) return;
    d.favorite = !d.favorite;
    draw();
  };
  const setHome = async d => {
    if (await attempt(() => api('/me/home', { method: 'PUT', body: { home: d.home ? '' : d.slug } }),
      d.home ? 'The dashboard list is your home page again' : `${d.name} is your home page now`) === undefined) return;
    for (const b of list) b.home = b === d && !d.home;
    draw();
  };
  const meta = d => ([d.owner && (d.owner === me.user ? 'Yours' : d.owner + "'s"), !d.public && 'private'].filter(Boolean).join(' · ') || 'Shared') +
    (d.provisioned ? ' · Provisioned' : '');
  const card = d => h('div', { class: 'board-item' },
    h('a', { class: 'board', href: '/d/' + d.slug, onclick: link }, h('span', { class: 'name' }, d.name),
      d.tags?.length > 0 && h('span', { class: 'tags' }, d.tags.map(t => h('span', { class: 'ui-chip' }, t))),
      h('small', {}, meta(d))),
    me.user && h('div', { class: 'board-acts' },
      h('button', { type: 'button', class: 'icon' + (d.home ? ' on' : ''), 'aria-pressed': String(!!d.home), onclick: () => setHome(d),
        title: d.home ? 'Your home page: / opens it. Press to open the list instead.' : 'Make it your home page' }, icon('home', 16)),
      h('button', { type: 'button', class: 'icon star' + (d.favorite ? ' on' : ''), 'aria-pressed': String(!!d.favorite), onclick: () => star(d),
        title: d.favorite ? 'Starred: shown first. Press to unstar.' : 'Star: show it first' }, icon('star', 16))));
  const boards = ds => h('div', { class: 'boards' }, ds.map(card));
  const folder = (name, ds) => {
    const det = h('details', { class: 'folder', open: !!(q || picked.size) || !closed.has(name) },
      h('summary', {}, icon('chevron-right', 14), h('span', {}, name), h('small', {}, String(ds.length))), boards(ds));
    det.addEventListener('toggle', () => {
      if (q || picked.size) return; // opened by a search: not the user's choice
      det.open ? closed.delete(name) : closed.add(name);
      saved.set('closedFolders', [...closed]);
    });
    return det;
  };

  const draw = () => {
    const words = q.toLowerCase().split(/\s+/).filter(Boolean);
    const hit = d => [...picked].every(t => d.tags?.includes(t)) &&
      words.every(w => [d.name, d.folder, ...d.tags || []].some(s => (s || '').toLowerCase().includes(w)));
    const shown = list.filter(hit), stars = shown.filter(d => d.favorite);
    const folders = [...new Set(shown.map(d => d.folder).filter(Boolean))].sort((a, b) => a.localeCompare(b));
    const loose = shown.filter(d => !d.folder);
    body.replaceChildren(...[
      stars.length > 0 && [h('h2', { class: 'group' }, icon('star', 14), 'Starred'), boards(stars)],
      folders.map(f => folder(f, shown.filter(d => d.folder === f))),
      loose.length > 0 && [(stars.length > 0 || folders.length > 0) && h('h2', { class: 'group' }, 'Not in a folder'), boards(loose)],
      !shown.length && list.length > 0 && h('p', { class: 'empty' }, 'No dashboards match.')].flat(Infinity).filter(Boolean));
  };
  draw();
  main.replaceChildren(...[ // unlike h(), replaceChildren shows false as text
    h('header', { class: 'home-head' }, h('span', { class: 'logo' }, icon('grid')), h('h1', {}, 'Dashboards')),
    list.length > 0 && h('div', { class: 'home-tools' }, search, chips),
    body,
    h('div', { class: 'boards' },
      me.create && h('button', { class: 'board add', onclick: newDashboard }, icon('plus'), 'New dashboard'),
      me.create && h('button', { class: 'board add', onclick: importDashboard }, icon('upload'), 'Import a dashboard')),
    (playlists.length > 0 || me.create) && playlistSection(playlists, me)].filter(Boolean));
}

// ---- playlists

function playlistSection(playlists, me) {
  const card = p => h('div', { class: 'board-item' },
    h('a', { class: 'board', href: '/play/' + p.slug, onclick: link }, h('span', { class: 'name' }, icon('play', 14), ' ', p.name),
      h('small', {}, [`${p.dashboards.length} dashboard${p.dashboards.length === 1 ? '' : 's'}`, `every ${p.seconds} s`, p.kiosk && 'kiosk', p.public && 'public'].filter(Boolean).join(' · '))),
    p.edit && h('div', { class: 'board-acts' }, h('button', { type: 'button', class: 'icon on', title: 'Change the playlist', 'aria-label': 'Change ' + p.name, onclick: () => playlistDialog(p) }, icon('pencil', 16))));
  return h('section', { class: 'org' }, h('h2', { class: 'group' }, icon('play', 14), 'Playlists'),
    h('div', { class: 'boards' }, playlists.map(card),
      me.create && h('button', { class: 'board add', onclick: () => playlistDialog() }, icon('plus'), 'New playlist')));
}

// playlistDialog makes a playlist, or changes p.
async function playlistDialog(p) {
  const all = await api('/dashboards').catch(() => []);
  const names = Object.fromEntries(all.map(d => [d.slug, d.name]));
  const v = structuredClone(p || { name: '', dashboards: [], seconds: 60, kiosk: true, public: false });
  const rows = h('ol', { class: 'play-list' });
  const drawRows = () => rows.replaceChildren(...v.dashboards.map((slug, i) => h('li', {}, h('span', {}, names[slug] || slug),
    ui.button('', () => { v.dashboards.splice(i - 1, 0, ...v.dashboards.splice(i, 1)); drawRows(); }, { icon: 'arrow-up', title: 'Earlier', small: true, disabled: i === 0 }),
    ui.button('', () => { v.dashboards.splice(i + 1, 0, ...v.dashboards.splice(i, 1)); drawRows(); }, { icon: 'arrow-down', title: 'Later', small: true, disabled: i === v.dashboards.length - 1 }),
    ui.button('', () => { v.dashboards.splice(i, 1); drawRows(); }, { icon: 'x', title: 'Take it out', small: true }))),
  ...v.dashboards.length ? [] : [h('li', { class: 'hint' }, 'No dashboards yet: add some below.')]);
  drawRows();
  const add = ui.select(all.map(d => [d.slug, d.name]), '', slug => {
    v.dashboards.push(slug);
    drawRows();
    add.value = '';
  }, { label: 'Add a dashboard', placeholder: 'Add a dashboard…' });
  const name = h('input', { value: v.name, required: true, maxlength: 100 });
  const secs = h('input', { type: 'number', min: 5, max: 86400, value: v.seconds, required: true });
  const kiosk = h('input', { type: 'checkbox', checked: v.kiosk }), pub = h('input', { type: 'checkbox', checked: v.public });
  const d = modal(p ? 'Change the playlist' : 'New playlist', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const body = { name: name.value, dashboards: v.dashboards, seconds: +secs.value, kiosk: kiosk.checked, public: pub.checked };
      const ok = await attempt(() => p ? api('/playlists/' + p.slug, { method: 'PUT', body }) : api('/playlists', { method: 'POST', body }), 'Playlist saved');
      if (ok === undefined) return;
      d.close();
      dispatchEvent(new PopStateEvent('popstate')); // redraws the list
    },
  }, field('Name', name), h('div', { class: 'ui-field' }, h('span', {}, 'Dashboards, in order'), rows, add),
  field('Seconds on each dashboard', secs, 'Each shows with its own time range. Touching the screen or a key pauses it for 30 seconds; ← and → go back and on.'),
  h('label', { class: 'check' }, kiosk, 'Kiosk mode: no menu button or bar, and no mouse cursor while it’s still (Esc, or a long press, shows them)'),
  h('label', { class: 'check' }, pub, 'Anyone can play it without logging in (they see only its public dashboards)'),
  buttons(p && h('button', {
    type: 'button', class: 'danger', onclick: async () => {
      if (!confirm(`Delete the playlist "${p.name}"? Its dashboards stay.`) || await attempt(() => api('/playlists/' + p.slug, { method: 'DELETE' })) === undefined) return;
      d.close();
      dispatchEvent(new PopStateEvent('popstate'));
    },
  }, 'Delete'), cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
}

let player = null; // the playing playlist: { stop }

// play shows a playlist's dashboards in turn, each for its seconds with its own time range. A touch, click, scroll
// or key (other than ← and →) pauses it for 30 seconds; the bar at the bottom right shows with the menu button.
export async function play(slug) {
  player?.stop();
  const p = await api('/playlists/' + slug), path = location.pathname, wantKiosk = new URLSearchParams(location.search).has('kiosk') || p.kiosk;
  if (!p.dashboards.length) throw new Error(`The playlist “${p.name}” has no dashboards you can see.`);
  document.documentElement.classList.toggle('kiosk', wantKiosk);
  let i = -1, left = 0, last = Date.now(), touched = 0, stopped = false, busy = false;
  const label = h('span', { class: 'what' }), bar = h('i'), pause = h('button', { type: 'button', class: 'icon small', onclick: () => { stopped = !stopped; touched = 0; tick(); } });
  const el = h('div', { class: 'play-bar', role: 'group', 'aria-label': 'Playlist ' + p.name },
    ui.button('', () => step(-1), { icon: 'chevron-left', title: 'Previous (←)', small: true }), pause,
    ui.button('', () => step(1), { icon: 'chevron-right', title: 'Next (→)', small: true }), label, h('span', { class: 'track' }, bar));
  document.body.append(el);
  const step = async by => {
    if (busy) return;
    busy = true;
    for (let tries = 0; tries < p.dashboards.length; tries++) { // skips any that fail, like one deleted meanwhile
      i = (i + by + p.dashboards.length) % p.dashboards.length;
      history.replaceState(null, '', path + (wantKiosk ? '?kiosk' : '')); // each dashboard opens with its own range and variables
      try {
        await openDashboard(p.dashboards[i]);
        break;
      } catch (e) {
        if (tries === p.dashboards.length - 1) toast(e.message, true);
      }
    }
    if (location.pathname !== path) return stop();
    document.title = `${document.title} · ${p.name}`;
    label.textContent = `${i + 1} / ${p.dashboards.length}`;
    left = p.seconds * 1000;
    busy = false;
    tick();
  };
  const held = () => stopped || Date.now() - touched < 30_000;
  const tick = () => {
    const now = Date.now();
    if (location.pathname !== path) return stop();
    if (!held() && !busy && !document.hidden) left -= now - last;
    last = now;
    pause.replaceChildren(icon(held() ? 'play' : 'pause', 14));
    pause.title = stopped ? 'Play' : held() ? 'Paused while you use it: press to play now' : 'Pause';
    pause.setAttribute('aria-label', pause.title);
    bar.style.width = `${Math.max(0, Math.min(100, 100 - left / (p.seconds * 10)))}%`;
    if (left <= 0 && !busy) step(1);
  };
  const touch = e => {
    if (e.target.closest?.('.play-bar') || e.type === 'keydown' && ['ArrowLeft', 'ArrowRight', 'Escape'].includes(e.key)) return;
    touched = Date.now();
  };
  const keys = e => {
    if (e.target.closest?.('input, select, textarea, [contenteditable]') || document.querySelector('dialog[open]')) return;
    if (e.key === 'ArrowLeft' || e.key === 'ArrowRight') {
      e.preventDefault();
      step(e.key === 'ArrowLeft' ? -1 : 1);
    }
  };
  const evs = [['pointerdown', touch], ['wheel', touch], ['keydown', touch], ['keydown', keys]];
  for (const [ev, fn] of evs) addEventListener(ev, fn, { passive: ev !== 'keydown' });
  const timer = setInterval(tick, 250);
  function stop() {
    clearInterval(timer);
    for (const [ev, fn] of evs) removeEventListener(ev, fn);
    el.remove();
    if (player?.stop === stop) player = null;
  }
  player = { stop };
  await step(1);
}

// ---- kiosk mode: <html class="kiosk"> hides the menu button, the bar and, while the mouse is still, the cursor.
// Esc, or holding a finger or the mouse button down for a second (touch screens have no Esc), shows them for 10 seconds.

let idleTimer = 0, showTimer = 0;
const root = document.documentElement;
addEventListener('pointermove', () => {
  root.classList.remove('kiosk-idle');
  clearTimeout(idleTimer);
  idleTimer = setTimeout(() => root.classList.add('kiosk-idle'), 3000);
}, { passive: true });
const show = () => {
  if (!root.classList.contains('kiosk')) return;
  root.classList.add('kiosk-show');
  clearTimeout(showTimer);
  showTimer = setTimeout(() => root.classList.remove('kiosk-show'), 10_000);
};
addEventListener('keydown', e => e.key === 'Escape' && show());
let holdTimer = 0;
addEventListener('pointerdown', () => (clearTimeout(holdTimer), holdTimer = setTimeout(show, 1000)), { passive: true });
for (const ev of ['pointerup', 'pointercancel']) addEventListener(ev, () => clearTimeout(holdTimer), { passive: true });

// ---- versions, in Dashboard settings

// versionsSection fills sec with the dashboard's versions: when and by whom each was saved, Compare (with the
// dashboard as it is saved now) and Restore. restored runs after a restore.
export async function versionsSection(sec, d, restored) {
  const list = h('div', { class: 'versions' }, 'Loading…');
  sec.replaceChildren(h('h3', { class: 'label' }, 'Versions'), h('p', { class: 'hint' },
    `Each save keeps the one before, up to 50. This one was saved ${d.saved ? ago(d.saved) : 'before versions were kept'}${d.savedBy ? ' by ' + d.savedBy : ''}.`), list);
  const vs = await api(`/dashboards/${d.slug}/versions`).catch(e => (list.textContent = e.message, null));
  if (!vs) return;
  list.replaceChildren(...vs.length ? vs.map(v => h('div', { class: 'version' },
    h('span', {}, h('b', {}, `#${v.n}`), ' ', ago(v.time), h('small', {}, [v.user && 'by ' + v.user, `${v.widgets} widget${v.widgets === 1 ? '' : 's'}`, v.name !== d.name && `“${v.name}”`].filter(Boolean).join(' · '))),
    ui.button('Compare', () => compare(d, v), { small: true, kind: 'ghost' }),
    ui.button('Restore', async () => {
      if (!confirm(`Restore version ${v.n} from ${ago(v.time)}? The dashboard as it is saved now is kept as a version, and unsaved changes are lost.`)) return;
      if (await attempt(() => api(`/dashboards/${d.slug}/versions/${v.n}/restore`, { method: 'POST' }), `Version ${v.n} restored`) !== undefined) restored();
    }, { small: true }))) : [h('p', { class: 'hint' }, 'No earlier versions yet.')]);
}

async function compare(d, v) {
  const [old, now] = await Promise.all([api(`/dashboards/${d.slug}/versions/${v.n}`), api(`/dashboards/${d.slug}`)]).catch(e => (toast(e.message, true), []));
  if (!old) return;
  const changes = diffDashboards(old, now);
  const m = modal(`Version ${v.n} → now`, h('p', { class: 'hint' }, `What changed from version ${v.n} (${ago(v.time)}) to the dashboard as it is saved now.`),
    changes.length ? h('ul', { class: 'diff' }, changes.map(([kind, text]) => h('li', { 'data-kind': kind }, h('span', { class: 'ui-chip' }, kind), ' ', text)))
      : h('p', {}, 'Nothing: they are the same.'),
    buttons(h('button', { class: 'primary', onclick: () => m.close() }, 'Close')));
}

// diffDashboards lists what changed from dashboard a to b, readably: [[kind, text]] with kind added, removed,
// moved, resized, changed or settings.
export function diffDashboards(a, b) {
  const out = [], str = x => JSON.stringify(x ?? null), show = x => x == null || x === '' ? 'nothing' : typeof x === 'string' ? `“${x}”` : str(x);
  const name = w => w.title ? `“${w.title}” (${w.feed})` : w.feed;
  const A = new Map((a.widgets || []).map(w => [w.id, w])), B = new Map((b.widgets || []).map(w => [w.id, w]));
  for (const [id, w] of B) if (!A.has(id)) out.push(['added', `Widget ${name(w)} at ${w.x}, ${w.y}`]);
  for (const [id, w] of A) if (!B.has(id)) out.push(['removed', `Widget ${name(w)}`]);
  for (const [id, w] of B) {
    const o = A.get(id);
    if (!o) continue;
    if (o.x !== w.x || o.y !== w.y) out.push(['moved', `Widget ${name(w)} from ${o.x}, ${o.y} to ${w.x}, ${w.y}`]);
    if (o.w !== w.w || o.h !== w.h) out.push(['resized', `Widget ${name(w)} from ${o.w} × ${o.h} to ${w.w} × ${w.h}`]);
    for (const [k, label] of [['feed', 'data'], ['title', 'title'], ['kind', 'kind']]) {
      if ((o[k] || '') !== (w[k] || '')) out.push(['changed', `Widget ${name(w)}: ${label} from ${show(o[k])} to ${show(w[k])}`]);
    }
    if (str(o.options || {}) !== str(w.options || {})) out.push(['changed', `Widget ${name(w)}: its options`]);
  }
  for (const [k, label] of [['name', 'Name'], ['folder', 'Folder'], ['public', 'Viewable without logging in'], ['openControls', 'Viewers can use its buttons'], ['owner', 'Owner']]) {
    if ((a[k] || '') !== (b[k] || '')) out.push(['settings', `${label}: from ${show(a[k] || '')} to ${show(b[k] || '')}`]);
  }
  if ((a.tags || []).join(', ') !== (b.tags || []).join(', ')) out.push(['settings', `Tags: from ${show((a.tags || []).join(', '))} to ${show((b.tags || []).join(', '))}`]);
  if (str(a.time) !== str(b.time)) out.push(['settings', `Time range: from ${a.time ? a.time.from + ' – ' + a.time.to : 'the default'} to ${b.time ? b.time.from + ' – ' + b.time.to : 'the default'}`]);
  const va = new Map((a.variables || []).map(v => [v.name, v])), vb = new Map((b.variables || []).map(v => [v.name, v]));
  for (const [n, v] of vb) if (!va.has(n)) out.push(['settings', `Variable $${n} added`]);
  for (const n of va.keys()) if (!vb.has(n)) out.push(['settings', `Variable $${n} removed`]);
  for (const [n, v] of vb) if (va.has(n) && str(va.get(n)) !== str(v)) out.push(['settings', `Variable $${n} changed`]);
  const ta = a.theme || {}, tb = b.theme || {};
  for (const k of [...new Set([...Object.keys(ta), ...Object.keys(tb)])].sort()) {
    if ((ta[k] || '') !== (tb[k] || '')) out.push(['settings', k === 'sheet' || k === 'shader' ? `Look: ${k === 'sheet' ? 'the theme file' : 'the shader'}` : `Look: ${k} from ${show(ta[k])} to ${show(tb[k])}`]);
  }
  if ((a.css || '') !== (b.css || '')) out.push(['settings', 'Custom CSS']);
  return out;
}

ui.addStyle(`
.home-tools { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 12px; padding: 8px 24px 0; }
.home-tools input[type=search] { width: min(24rem, 100%); }
.home-tools .chips { display: flex; flex-wrap: wrap; gap: 4px; }
.org .boards { padding-bottom: 8px; }
section.org:last-child .boards { padding-bottom: 96px; } /* room for the menu button */
.org .group, .org summary { display: flex; align-items: center; gap: 8px; margin: 0; padding: 16px 24px 0; font-size: 12px; font-weight: 600; letter-spacing: 0.06em; text-transform: uppercase; color: var(--muted); }
.org summary { cursor: pointer; list-style: none; width: fit-content; }
.org summary::-webkit-details-marker { display: none; }
.org summary .ic { transition: rotate 0.15s; }
.org details[open] > summary .ic { rotate: 90deg; }
.org summary small { font-weight: 400; letter-spacing: 0; }
.org .group .ic { color: var(--warn); fill: currentColor; }
.board-item { position: relative; display: grid; }
.board-item .board .name { padding-right: 64px; }
.board .tags { display: flex; flex-wrap: wrap; gap: 4px; }
.board-acts { position: absolute; top: 10px; right: 10px; display: flex; gap: 2px; }
.board-acts button:not(.on) { opacity: 0; }
.board-item:hover .board-acts button, .board-acts button:focus-visible { opacity: 1; }
.board-acts .on { color: var(--accent); }
.board-acts .star.on { color: var(--warn); }
.board-acts .star.on .ic { fill: currentColor; }
@media (hover: none) { .board-acts button { opacity: 1; } }
@media (max-width: 700px) { .home-tools, .org .group, .org summary { padding-inline: 16px; } }
.play-list { display: grid; gap: 4px; margin: 0 0 8px; padding: 0; list-style: none; }
.play-list li { display: flex; align-items: center; gap: 4px; padding: 4px 4px 4px 10px; border: 1px solid var(--line); border-radius: 8px; }
.play-list li span { flex: 1; }
.play-list li.hint { border-style: dashed; }
.play-bar {
  position: fixed; right: 20px; bottom: 20px; z-index: 20; display: flex; align-items: center; gap: 4px; padding: 6px 12px 6px 6px;
  background: var(--panel); border-radius: var(--radius-pill); box-shadow: 0 8px 24px rgb(0 0 0 / 0.45);
  font-size: 13px; color: var(--muted); font-variant-numeric: tabular-nums;
  opacity: 0; translate: 0 8px; pointer-events: none; transition: opacity 0.25s, translate 0.25s;
}
body:has(#pill.show) .play-bar, .play-bar:focus-within, html.kiosk-show .play-bar { opacity: 1; translate: 0; pointer-events: auto; }
.play-bar .what { margin: 0 6px; }
.play-bar .track { width: 72px; height: 4px; border-radius: 2px; background: var(--control); overflow: hidden; }
.play-bar .track i { display: block; height: 100%; background: var(--accent); }
body.editing .play-bar { display: none; }
@media (max-width: 700px) { .play-bar { bottom: 76px; right: 16px; } }
html.kiosk:not(.kiosk-show) :is(#pill, .dash-tools, .play-bar) { display: none !important; }
html.kiosk.kiosk-show #pill { opacity: 1; translate: 0; pointer-events: auto; }
html.kiosk.kiosk-idle:not(.kiosk-show), html.kiosk.kiosk-idle:not(.kiosk-show) * { cursor: none !important; }
.versions { display: grid; gap: 2px; max-height: 320px; overflow: auto; }
.version { display: flex; align-items: center; gap: 6px; padding: 6px 4px; border-bottom: 1px solid var(--line); font-size: 13px; }
.version > span { flex: 1; min-width: 0; }
.version small { display: block; color: var(--muted); }
.diff { display: grid; gap: 6px; max-height: 60vh; overflow: auto; margin: 0; padding: 0; list-style: none; font-size: 14px; }
.diff [data-kind=added] .ui-chip { background: color-mix(in srgb, var(--good) 18%, transparent); color: var(--good); }
.diff [data-kind=removed] .ui-chip { background: color-mix(in srgb, var(--bad) 18%, transparent); color: var(--bad); }
`);
