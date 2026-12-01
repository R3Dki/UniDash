// The Reports page (/reports): reports of the organization's dashboards as PDF and PNG, made now (Report now) or on a
// schedule and sent through a notify source, with a preview drawn by the server as it'll send it. Its makers and the
// organization's admins see and change them. app.js imports this file when the page opens. The API is /api/reports
// (reports.go).
import * as ui from './ui.js';
import { h, icon, addStyle } from './ui.js';
import { api, attempt, modal, buttons, cancel, field } from '/static/app.js';

addStyle(`
.rep-page { display: grid; gap: 12px; padding: 8px 24px 96px; min-width: 0; }
.rep-card { display: grid; gap: 6px; padding: 14px; background: var(--card); border: 1px solid var(--line); border-radius: var(--radius); }
.rep-card h2 { font-size: 15px; margin: 0; }
.rep-card small, .rep-page .hint { color: var(--muted); }
.rep-row { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 12px; }
dialog.modal.rep-editor { width: min(44rem, calc(100% - 2rem)); }
.rep-editor .ui-row > .ui-field { flex: 1 1 9rem; min-width: 0; }
.rep-editor fieldset { display: grid; gap: 10px; margin: 0; padding: 10px 12px; border: 1px solid var(--line); border-radius: var(--radius-control); }
.rep-preview { display: block; width: 100%; max-height: 70vh; object-fit: contain; object-position: top; border: 1px solid var(--line); border-radius: var(--radius-control); }
.rep-pdf { height: 70vh; background: var(--field); }
@media (max-width: 640px) { .rep-page { padding: 4px 16px 96px; } }
`);

const EVERY = [['', 'Only by hand'], ['daily', 'Daily'], ['weekly', 'Weekly'], ['monthly', 'Monthly']];
const DAYS = [['mon', 'Monday'], ['tue', 'Tuesday'], ['wed', 'Wednesday'], ['thu', 'Thursday'], ['fri', 'Friday'], ['sat', 'Saturday'], ['sun', 'Sunday']];
const RANGES = [['', 'The dashboard’s'], ['now-1h', 'Last hour'], ['now-24h', 'Last 24 hours'], ['now-7d', 'Last 7 days'], ['now-30d', 'Last 30 days']];
// THEMES are the dashboard's own colors or a theme that comes with UniDash (web/themes, app.js's THEMES).
const THEMES = [['', 'The dashboard’s colors'], ['Daylight', 'Daylight (for paper)'], ['Midnight', 'Midnight'], ['Ember', 'Ember'], ['Forest', 'Forest'], ['Mono', 'Mono'], ['Ops Dark', 'Ops Dark'], ['Ops Light', 'Ops Light'], ['Neon', 'Neon'], ['Blueprint', 'Blueprint'], ['Aurora', 'Aurora'], ['Terminal', 'Terminal'], ['Paper', 'Paper'], ['Outrun', 'Outrun'], ['Deep Space', 'Deep Space'], ['Lava Lamp', 'Lava Lamp'], ['Abyss', 'Abyss']];
const when = s => new Date(s * 1000).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' });

// schedule says when a report runs, in words.
function schedule(r) {
  if (!r.every) return 'Only by hand';
  const at = `at ${r.at || '08:00'}${r.tz ? ' ' + r.tz : ''}`;
  if (r.every === 'weekly') return `Every ${DAYS.find(d => d[0] === r.day)?.[1] || r.day} ${at}`;
  if (r.every === 'monthly') return `Monthly on ${r.day === 'last' ? 'the last day' : 'day ' + r.day} ${at}`;
  return `Daily ${at}`;
}

let me = {}; // GET /api/me: the viewer; the editor's Owner field is for admins

export async function reportsPage(main) {
  let list;
  [list, me] = await Promise.all([api('/reports'), api('/me').catch(() => ({}))]);
  document.title = 'Reports';
  const reload = () => reportsPage(main);
  main.replaceChildren(
    h('header', { class: 'home-head' }, h('span', { class: 'logo' }, icon('download')), h('h1', {}, 'Reports'),
      h('div', { class: 'ex-tools' }, (me.create || me.admin) && ui.button('New report', () => editor(null, reload), { icon: 'plus', kind: 'primary' }))),
    h('div', { class: 'rep-page' },
      h('p', { class: 'hint' }, 'A report draws a dashboard as PDF or PNG for a time range, now or on a schedule, and sends it through a notify source: attached where the channel takes files, else as a link to a snapshot.'),
      list.length ? list.map(r => card(r, reload)) : ui.empty('No reports yet.', 'download')));
}

function card(r, reload) {
  const run = r.run;
  return h('div', { class: 'rep-card' },
    h('div', { class: 'rep-row' }, h('h2', {}, r.name), r.paused && ui.badge('paused', 'neutral'), r.provisioned && ui.badge('provisioned', 'neutral'),
      run && ui.badge(run.ok ? 'last run worked' : 'last run failed', run.ok ? 'good' : 'bad')),
    h('small', {}, [`/d/${r.dashboard}`, r.formats.map(f => f.toUpperCase()).join(' and '), schedule(r), r.send ? `to ${r.send}${r.channels ? ' (' + r.channels + ')' : ''}` : 'not sent', r.owner.startsWith('deleted:') ? `by ${r.owner.slice(8)}, a deleted user: it doesn’t run` : `by ${r.owner}`].join(' · ')),
    run && h('small', {}, `${when(run.t)}${run.by === 'schedule' ? '' : ' by ' + run.by}: ${run.result || (run.ok ? 'done' : 'failed')}`, run.link && [' · ', h('a', { href: run.link, target: '_blank', rel: 'noopener' }, 'snapshot')],
      (run.files || []).map(f => [' · ', h('a', { href: f, target: '_blank', rel: 'noopener' }, f.split('.').pop().toUpperCase())])),
    r.next > 0 && h('small', {}, 'Next: ' + when(r.next)),
    h('div', { class: 'rep-row' },
      ui.button('Report now', async () => {
        if (await attempt(() => api(`/reports/${r.id}/run`, { method: 'POST' }), r.send ? 'Report sent' : 'Report made')) reload();
      }, { small: true, icon: 'play' }),
      ui.button('Preview', () => preview(r), { small: true, kind: 'ghost' }),
      r.edit && ui.button('Edit', () => editor(r, reload), { small: true, kind: 'ghost', icon: 'pencil' }),
      r.edit && ui.button('Delete', async () => {
        if (!confirm(`Delete the report “${r.name}”?`)) return;
        if (await attempt(() => api('/reports/' + r.id, { method: 'DELETE' }), 'Report deleted') !== undefined) reload();
      }, { small: true, kind: 'ghost' })));
}

// file asks the server to draw the report in format, without sending or keeping it.
async function file(body, format) {
  const r = await fetch('/api/reports/preview', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ...body, format }) });
  if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
  return URL.createObjectURL(await r.blob());
}

// preview shows the report as it'd be sent, in a dialog: a PDF in a frame (from a link the server keeps 10 minutes), a
// PNG as an image, with its files to download.
async function preview(body) {
  const format = body.formats?.[0] || 'pdf';
  const shown = format === 'pdf'
    ? await attempt(() => api('/reports/preview', { method: 'POST', body: { ...body, format, link: true } }).then(r => r.url))
    : await attempt(() => file(body, 'png'));
  if (!shown) return;
  const urls = format === 'pdf' ? [] : [shown];
  const save = f => ui.button('Download ' + f.toUpperCase(), async () => {
    const u = f === format ? shown : await attempt(() => file(body, f));
    if (!u) return;
    if (u.startsWith('blob:') && u !== shown) urls.push(u);
    h('a', { href: u, download: `${body.dashboard}.${f}` }).click();
  }, { small: true, icon: 'download' });
  const d = modal('Preview: ' + (body.name || body.dashboard),
    format === 'pdf' ? h('iframe', { class: 'rep-preview rep-pdf', src: shown, title: 'The report, as it would be sent' })
      : h('img', { class: 'rep-preview', src: shown, alt: 'The report, as it would be sent' }),
    buttons(...(body.formats?.length ? body.formats : ['pdf']).map(save), h('button', { type: 'button', onclick: () => d.close() }, 'Close')));
  d.classList.add('rep-editor');
  d.addEventListener('close', () => urls.forEach(u => URL.revokeObjectURL(u)));
}

async function editor(r, done) {
  const x = structuredClone(r || { formats: ['pdf'], every: 'daily', at: '08:00', day: 'mon', tz: Intl.DateTimeFormat().resolvedOptions().timeZone });
  const [boards, feeds] = await Promise.all([api('/dashboards'), api('/feeds').catch(() => [])]);
  const input = (v, attrs = {}) => h('input', { value: v ?? '', ...attrs });
  const pick = (list, v) => h('select', {}, list.map(([k, label]) => h('option', { value: k, selected: k === (v ?? '') }, label)));
  const name = input(x.name, { required: true, maxlength: 100, placeholder: 'Daily operations' });
  const board = pick(boards.map(b => [b.slug, b.name]), x.dashboard);
  const vars = input(Object.entries(x.vars || {}).map(([k, v]) => `${k}=${v.join('|')}`).join(' '), { placeholder: 'host=desk' });
  const range = pick(RANGES, x.time?.from && x.time.to === 'now' ? x.time.from : '');
  const pdf = h('input', { type: 'checkbox', checked: x.formats.includes('pdf') }), png = h('input', { type: 'checkbox', checked: x.formats.includes('png') });
  const paper = pick([['a4', 'A4'], ['letter', 'Letter']], x.paper || 'a4'), landscape = h('input', { type: 'checkbox', checked: !!x.landscape });
  const width = input(x.width || '', { type: 'number', min: 400, max: 4000, placeholder: '1200' }), theme = pick(THEMES, x.theme);
  const every = pick(EVERY, x.every), at = input(x.at || '08:00', { type: 'time' }), tz = input(x.tz, { placeholder: 'Europe/Rome' });
  const day = pick(DAYS, x.day), mday = input(x.every === 'monthly' ? x.day : '1', { placeholder: '1 to 28, or last' });
  const notify = feeds.filter(f => f.module === 'notify' && f.id.startsWith('server/')).map(f => [f.id, f.label || f.id]);
  const send = pick([['', notify.length ? 'Don’t send it' : 'No notify source to send through'], ...notify], x.send);
  const channels = input(x.channels, { placeholder: 'phone,mail' }), message = h('textarea', { rows: 2, maxlength: 2000 }, x.message || '');
  const keep = input(x.keep || '', { type: 'number', min: 1, max: 365, placeholder: '30' }), paused = h('input', { type: 'checkbox', checked: !!x.paused });
  const owner = r && me.admin && input(x.owner, { required: true, maxlength: 64, autocapitalize: 'none' }); // admins hand a report over
  const showDay = () => { day.parentElement.hidden = every.value !== 'weekly'; mday.parentElement.hidden = every.value !== 'monthly'; };
  every.onchange = showDay;
  const body = () => {
    const o = { name: name.value, dashboard: board.value, formats: [pdf.checked && 'pdf', png.checked && 'png'].filter(Boolean), paper: paper.value,
      landscape: landscape.checked, width: +width.value || 0, theme: theme.value, every: every.value, at: at.value, tz: tz.value.trim(),
      day: every.value === 'weekly' ? day.value : every.value === 'monthly' ? mday.value.trim() : '', send: send.value, channels: channels.value.trim(),
      message: message.value, keep: +keep.value || 0, paused: paused.checked, vars: {}, owner: owner ? owner.value.trim() : undefined };
    for (const kv of vars.value.split(/\s+/).filter(Boolean)) {
      const [k, v = ''] = kv.split('=');
      o.vars[k] = v.split('|');
    }
    if (range.value) o.time = { from: range.value, to: 'now' };
    else if (r?.time && !RANGES.some(([v]) => v && v === r.time.from)) o.time = r.time; // one set by hand or in a file stays
    return o;
  };
  const d = modal(r ? 'Edit report' : 'New report', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const ok = await attempt(() => api(r ? '/reports/' + r.id : '/reports', { method: r ? 'PUT' : 'POST', body: body() }), 'Report saved');
      if (ok !== undefined) {
        d.close();
        done();
      }
    },
  },
  h('div', { class: 'ui-col' },
    field('Name', name), owner && field('Owner', owner, x.owner?.startsWith('deleted:') ? 'A deleted user: it doesn’t run until you pick a member it runs as' : 'It runs as them, with what they may see'),
    h('div', { class: 'ui-row' }, field('Dashboard', board), field('Time range', range), field('Variables', vars, 'name=value, | between several')),
    h('fieldset', {}, h('legend', {}, 'Files'),
      h('div', { class: 'ui-row' }, h('label', { class: 'check' }, pdf, 'PDF'), field('Paper', paper), h('label', { class: 'check' }, landscape, 'Landscape')),
      h('div', { class: 'ui-row' }, h('label', { class: 'check' }, png, 'PNG'), field('Width', width, 'Pixels')),
      field('Colors', theme)),
    h('fieldset', {}, h('legend', {}, 'When'),
      h('div', { class: 'ui-row' }, field('Every', every), field('Day', day), field('Day of the month', mday), field('At', at), field('Time zone', tz)),
      h('label', { class: 'check' }, paused, 'Paused')),
    h('fieldset', {}, h('legend', {}, 'Send'),
      h('div', { class: 'ui-row' }, field('Through', send), field('Channels', channels, 'Empty: the source’s defaults')),
      field('Message', message), field('Keep its files and snapshot', keep, 'Days; empty: 30'))),
  buttons(h('button', { type: 'button', onclick: () => preview(body()) }, 'Preview'), cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
  d.classList.add('rep-editor');
  showDay();
}
