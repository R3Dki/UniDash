// Snapshots: a dashboard frozen with its data for a time range, at a link anyone can open without logging in
// (/s/<key>). freeze makes such a page answer its own API requests from the snapshot; snapshotsSection is the list in
// Dashboard settings. app.js imports this file when needed.

import * as ui from './ui.js';
import { h } from './ui.js';
import { api, attempt, toast, bytes } from '/static/app.js';

// freeze makes every request the page makes to the API answered by snapshot snap, so nothing asks the server for
// data: history, records, query panels' answers, log cards' lines and counts, annotations and feeds' latest messages come from it, and anything else isn't in
// it. The event stream isn't a fetch: app.js plays the snapshot's frames to the widgets instead.
export function freeze(snap) {
  const real = window.fetch.bind(window);
  window.fetch = async (input, init = {}) => {
    const u = new URL(input?.url ?? input, location.href);
    if (u.origin !== location.origin || !u.pathname.startsWith('/api/')) return real(input, init);
    const a = answer(snap, u, init);
    if (a?.error) return new Response(a.error, { status: 422 });
    return a ? Response.json(a.data) : new Response('Not in this snapshot', { status: 404 });
  };
  document.documentElement.classList.add('snapshot');
}

// recorded is a query panel's answer: the one recorded for that query with the nearest step (and the same limit,
// for logs), as the panel's width picks the step; else one from a snapshot taken before steps were in the key.
function recorded(snap, prefix, step, limit) {
  let best, far = Infinity;
  for (const [k, v] of Object.entries(snap.queries)) {
    if (!k.startsWith(prefix + '\n')) continue;
    const [s, l] = k.slice(prefix.length + 1).split('\n');
    const d = Math.abs(Math.log(+s / (step || +s))) + (limit == null || l == null || l === limit ? 0 : 100);
    if (d < far) [best, far] = [v, d];
  }
  return best ?? snap.queries[prefix];
}

// answer is what the snapshot has for one request: { data } or { error }, or nothing.
function answer(snap, u, init) {
  const p = u.pathname, q = u.searchParams;
  if (snap.apis?.[p + u.search]) return snap.apis[p + u.search]; // the SLO and Incidents widgets' answers
  if (p === '/api/history') return { data: !q.has('keys') && snap.history[q.get('feed')] || { fields: [], points: [] } }; // its range, whatever was asked; split by keys too, in that one
  if (p === '/api/query') return recorded(snap, 'q:' + q.get('q'), +q.get('step'), q.get('limit'));
  if (p === '/api/query/volume') return recorded(snap, 'v:' + q.get('q'), +q.get('step')); // a log card's counts by level
  if (p === '/api/annotations') { // as the server picks them: in the range (ms, as ui.annotations asks), on the dashboard or everywhere, about the feed or none, with every tag
    const from = +q.get('from') || -Infinity, to = +q.get('to') || Infinity, board = q.get('dashboard'), feed = q.get('feed');
    const tags = (q.get('tags') || '').split(',').map(t => t.trim()).filter(Boolean);
    return { data: (snap.annotations || []).filter(a => a.time <= to && (a.end || a.time) >= from && (!board || !a.dashboard || a.dashboard === board)
      && (!feed || !a.feed || a.feed === feed) && tags.every(t => a.tags?.includes(t))) };
  }
  const rec = /^\/api\/feeds\/([^/]+\/[^/]+)\/records\/([^/]+)$/.exec(p); // the rows its cards' layouts read, as one page
  if (rec && (init.method || 'GET') === 'GET') return { data: { rows: snap.records?.[rec[1]]?.[decodeURIComponent(rec[2])] || [], next: null } };
  const feed = /^\/api\/feeds\/([^/]+\/[^/]+)(\/actions\/query)?$/.exec(p);
  if (feed?.[2]) {
    let args = {};
    try { args = JSON.parse(init.body).args || {}; } catch { /* no arguments */ }
    return recorded(snap, `s:${feed[1]} ${args.q}`, +args.step);
  }
  if (feed && (init.method || 'GET') === 'GET') return { data: { connected: true, error: '', age: null, data: snap.frames.filter(m => m.f === feed[1] && 'd' in m).map(m => m.d) } };
}

ui.addStyle(`
.snapshot #pill { display: none; }
.snap-note { display: inline-flex; align-items: center; gap: 6px; margin-left: auto; font-size: 13px; color: var(--muted); }
.snap-take { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin: 8px 0; }
.snap-take select { width: auto; }
.snap-link { display: flex; gap: 6px; align-items: center; margin: 6px 0 2px; }
.snap-link input { flex: 1; min-width: 0; font-size: 12px; }
`);

const EXPIRY = [[0, 'Never'], [3600, '1 hour'], [86400, '1 day'], [604800, '7 days'], [2592000, '30 days']];
const when = s => new Date(s * 1000).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });
const span = (from, to) => `${when(from / 1000)} – ${when(to / 1000)}`;

// linkRow shows a snapshot's link, to copy or open.
function linkRow(key) {
  const url = new URL('/s/' + key, location.href).href;
  const box = h('input', { value: url, readonly: true, 'aria-label': 'Snapshot link', onfocus: e => e.target.select() });
  return h('div', { class: 'snap-link' }, box,
    ui.button('', async () => {
      try {
        await navigator.clipboard.writeText(url);
        toast('Link copied');
      } catch {
        box.select(); // plain http has no clipboard: it's selected to copy by hand
      }
    }, { icon: 'copy', small: true, title: 'Copy the link' }),
    ui.button('', () => window.open(url, '_blank', 'noopener'), { icon: 'external', small: true, title: 'Open it' }));
}

// snapshotsSection fills sec with Take a snapshot and the dashboard's snapshots. view() gives the time range and the
// variables shown now: { range: { from, to } in ms, vars }.
export function snapshotsSection(sec, d, view) {
  let expires = 604800;
  const list = h('div', { class: 'versions' }, 'Loading…');
  const take = async () => { // the new one comes first in the list, with its link
    const { range, vars } = view();
    const body = { from: Math.round(range.from), to: Math.round(range.to), expires, vars: Object.fromEntries(Object.entries(vars).map(([k, v]) => [k, [].concat(v)])) };
    if (await attempt(() => api(`/dashboards/${d.slug}/snapshots`, { method: 'POST', body }), 'Snapshot taken')) await fill();
  };
  const fill = async () => {
    const all = await api(`/dashboards/${d.slug}/snapshots`).catch(e => (list.textContent = e.message, null));
    if (!all) return;
    list.replaceChildren(...all.length ? all.map(s => h('div', { class: 'version', style: 'flex-wrap: wrap' },
      h('span', {}, h('b', {}, span(s.from, s.to)), h('small', {}, [`by ${s.by}`, when(s.created), s.expires ? 'expires ' + when(s.expires) : 'never expires', bytes(s.size)].join(' · '))),
      ui.button('Delete', async () => {
        if (!confirm(`Delete the snapshot from ${when(s.created)}? Its link stops working.`)) return;
        if (await attempt(() => api(`/dashboards/${d.slug}/snapshots/${s.id}`, { method: 'DELETE' }), 'Snapshot deleted') !== undefined) fill();
      }, { small: true, kind: 'ghost' }),
      s.key && h('div', { style: 'flex-basis: 100%' }, linkRow(s.key)))) : [h('p', { class: 'hint' }, 'No snapshots yet.')]);
  };
  sec.replaceChildren(h('h3', { class: 'label' }, 'Snapshots'),
    h('p', { class: 'hint' }, 'A snapshot freezes this dashboard with its data for the time range shown, as you see it, at a link anyone can open without logging in. Only you and admins see the links of yours.'),
    h('div', { class: 'snap-take' },
      ui.select(EXPIRY.map(([v, t]) => [v, 'Expires: ' + t]), expires, v => (expires = +v), { label: 'When it expires' }),
      ui.button('Take a snapshot', take, { small: true, icon: 'image' })),
    list);
  fill();
}
