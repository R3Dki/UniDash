// The Incidents page (/incidents, /incidents/<id>): the organization's incidents, open ones first, searchable, and one
// in detail: its status, severity, roles, timeline (notes, changes, alerts that joined, annotations and buttons pressed
// meanwhile), a note box, paging an escalation chain, the summary and its Markdown export for a postmortem. The
// Incidents widget (w-incidents, built in next to the query panel; options: { all: true } for closed ones too) lists
// them on a dashboard. app.js imports this file when the page first opens or a dashboard has a built-in widget. The
// API is /api/incidents (incidents.go).
import * as ui from './ui.js';
import { h, icon, addStyle } from './ui.js';
import { api, attempt, modal, buttons, cancel, field, link } from '/static/app.js';

addStyle(`
.inc-page { display: grid; gap: 16px; padding: 8px 24px 96px; min-width: 0; }
.inc-bar { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 12px; }
.inc-bar .ui-field { flex: 1 1 14rem; }
.inc-list { list-style: none; margin: 0; padding: 0; display: grid; gap: 8px; }
.inc-list a { display: grid; grid-template-columns: auto minmax(0, 1fr) auto; gap: 2px 10px; align-items: center; padding: 10px 14px; color: inherit; text-decoration: none;
  background: var(--card); border: 1px solid var(--line); border-radius: var(--radius); }
.inc-list a:hover { border-color: var(--accent); }
.inc-list b { overflow-wrap: anywhere; }
.inc-list small, .inc-page .hint { color: var(--muted); }
.inc-list .tags { display: flex; gap: 4px; }
.inc-detail { display: grid; grid-template-columns: minmax(0, 2fr) minmax(16rem, 1fr); gap: 16px; align-items: start; }
.inc-box { display: grid; gap: 10px; min-width: 0; padding: 14px; background: var(--card); border: 1px solid var(--line); border-radius: var(--radius); }
.inc-box h2 { font-size: 15px; margin: 0; }
.inc-tl { list-style: none; margin: 0; padding: 0; display: grid; gap: 0; }
.inc-tl li { display: grid; grid-template-columns: 6.5rem minmax(0, 1fr); gap: 10px; padding: 6px 0 6px 10px; border-left: 3px solid var(--k, var(--line)); }
.inc-tl time { color: var(--muted); font-size: 12px; font-variant-numeric: tabular-nums; }
.inc-tl .txt { white-space: pre-wrap; overflow-wrap: anywhere; }
.inc-tl small { color: var(--muted); }
.inc-tl [data-k=alert] { --k: var(--bad); } .inc-tl [data-k=note] { --k: var(--accent); } .inc-tl [data-k=status] { --k: var(--good); }
.inc-tl [data-k=annotation], .inc-tl [data-k=action] { --k: var(--warn); }
.inc-note textarea { min-height: 5rem; }
.inc-summary textarea { min-height: 8rem; }
w-incidents { display: block; height: 100%; overflow: auto; }
w-incidents ul { list-style: none; margin: 0; padding: 0; display: grid; gap: 6px; }
w-incidents a { display: flex; flex-wrap: wrap; align-items: center; gap: 2px 8px; color: inherit; text-decoration: none; }
w-incidents a b { flex: 1 1 8rem; min-width: 0; overflow-wrap: anywhere; font-weight: 500; }
@media (max-width: 800px) { .inc-detail { grid-template-columns: minmax(0, 1fr); } .inc-page { padding: 4px 16px 96px; } }
`);

const SEVERITY = { critical: 'bad', major: 'warn', minor: 'neutral' };
const STATUS = { investigating: 'bad', identified: 'warn', monitoring: 'accent', resolved: 'good' };
const STATUSES = ['investigating', 'identified', 'monitoring', 'resolved'];
const when = ms => new Date(ms).toLocaleString([], { month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
const clock = ms => new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
const day = ms => new Date(ms).toLocaleDateString([], { weekday: 'short', month: 'short', day: 'numeric' });
function lasted(a, b) {
  const m = Math.max(0, Math.round((b - a) / 60000));
  return m < 60 ? `${m} min` : m < 2880 ? `${Math.floor(m / 60)} h ${m % 60} min` : `${Math.round(m / 1440)} days`;
}
const badges = inc => [ui.badge(inc.severity, SEVERITY[inc.severity]), ui.badge(inc.status, STATUS[inc.status])];

function head(title, ...tools) {
  return h('header', { class: 'home-head' }, h('span', { class: 'logo' }, icon('alert')), h('h1', {}, title), h('div', { class: 'ex-tools' }, tools));
}

// navigate opens another page of the app, as its links do.
function navigate(path) {
  history.pushState(null, '', path);
  dispatchEvent(new PopStateEvent('popstate'));
}

// incidentsPage shows the list, or one incident when id is given.
export async function incidentsPage(main, id) {
  const me = await api('/me').catch(() => ({}));
  return id ? detail(main, +id, me) : list(main);
}

async function list(main) {
  document.title = 'Incidents';
  const params = new URLSearchParams(location.search);
  let status = params.get('status') || '', q = params.get('q') || '';
  const box = h('div', {});
  const load = async () => {
    const u = new URLSearchParams({ ...status && { status }, ...q && { q } });
    history.replaceState(null, '', '/incidents' + (u.size ? '?' + u : ''));
    const items = await attempt(() => api('/incidents?' + u));
    if (!items) return;
    box.replaceChildren(items.length ? h('ul', { class: 'inc-list' }, items.map(inc => h('li', {}, h('a', { href: '/incidents/' + inc.id, onclick: link },
      h('small', {}, '#' + inc.id), h('b', {}, inc.title), h('span', { class: 'tags' }, badges(inc)),
      h('span'), h('small', {}, `${when(inc.start)} · ${inc.end ? 'lasted ' + lasted(inc.start, inc.end) : 'open for ' + lasted(inc.start, Date.now())}${inc.roles?.commander ? ' · commander ' + inc.roles.commander : ''}`)))))
      : ui.empty(q || status ? 'No incidents match' : 'No incidents. Good.', 'check-circle'));
  };
  let typing = 0;
  main.replaceChildren(head('Incidents', ui.button('Open an incident', openDialog, { icon: 'plus', kind: 'primary' })),
    h('div', { class: 'inc-page' },
      h('div', { class: 'inc-bar' },
        ui.field('Search', ui.input(q, v => { q = v.trim(); clearTimeout(typing); typing = setTimeout(load, 300); }, { live: true, placeholder: 'Words in the title, summary or notes' })),
        ui.segmented([['', 'All'], ['open', 'Open'], ['closed', 'Resolved']], status, v => { status = v; load(); }, { label: 'Show' })),
      box));
  await load();
}

// openDialog opens a new incident by hand.
function openDialog() {
  const title = h('input', { required: true, maxlength: 200 });
  const sev = h('select', {}, Object.keys(SEVERITY).map(k => h('option', { value: k }, k)));
  const page = h('input', { maxlength: 100, placeholder: 'An escalation chain, like platform' });
  const text = h('textarea', { rows: 3, maxlength: 5000 });
  const d = modal('Open an incident', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const r = await attempt(() => api('/incidents', { method: 'POST', body: { title: title.value, severity: sev.value, page: page.value.trim(), text: text.value.trim() } }));
      if (!r) return;
      d.close();
      navigate('/incidents/' + r.id);
    },
  }, field('Title', title), field('Severity', sev), field('Page', page, 'Optional: who gets paged, through on-call'), field('What’s happening', text),
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Open'))));
}

async function detail(main, id, me) {
  const inc = await api('/incidents/' + id);
  document.title = `Incident ${id}: ${inc.title}`;
  const reload = () => detail(main, id, me);
  const change = async (body, ok) => { if (await attempt(() => api('/incidents/' + id, { method: 'PUT', body }), ok) !== undefined) reload(); };
  const users = await api('/users').then(l => l.map(u => u.name), () => []); // admins get them to pick from; others type a name

  // the timeline, by day
  const items = [];
  let lastDay = '';
  for (const e of inc.timeline) {
    if (day(e.t) !== lastDay) items.push(h('li', { 'data-k': 'day' }, h('time', {}), h('b', {}, lastDay = day(e.t))));
    items.push(h('li', { 'data-k': e.kind }, h('time', { dateTime: new Date(e.t).toISOString(), title: new Date(e.t).toLocaleString() }, clock(e.t)),
      h('div', {}, h('div', { class: 'txt' }, e.kind === 'note' || e.kind === 'annotation' || e.kind === 'action' ? h('small', {}, e.kind + ' · ') : null, e.text),
        e.by && h('small', {}, e.by))));
  }
  const note = ui.textarea('', null, { label: 'Add a note', placeholder: 'What you found, what you did…', rows: 3 });
  const addNote = async () => {
    const text = note.value.trim();
    if (text && await attempt(() => api(`/incidents/${id}/notes`, { method: 'POST', body: { text } })) !== undefined) reload();
  };
  note.addEventListener?.('keydown', e => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) addNote(); });

  // roles: the commander and any others
  const roles = { commander: '', ...inc.roles };
  const roleRow = role => ui.row(h('b', { style: 'flex: 1' }, role[0].toUpperCase() + role.slice(1)),
    ui.input(roles[role] || '', v => change({ roles: { [role]: v.trim() } }), { label: role, placeholder: 'Nobody: a user name', suggestions: users }));
  const newRole = ui.input('', null, { label: 'Role', placeholder: 'Another role, like scribe' });
  const roleUser = ui.input('', null, { label: 'Who', placeholder: 'User name', suggestions: users });

  const summary = ui.textarea(inc.summary || '', null, { label: 'Summary', placeholder: 'What happened, its impact, the cause, what follows (Markdown)', rows: 6 });
  const chain = ui.input(inc.page || '', null, { placeholder: 'An escalation chain, like platform' });
  const md = () => api(`/incidents/${id}/summary`);
  const paged = inc.paged;
  main.replaceChildren(
    head(`#${id} ${inc.title}`, ui.button('All incidents', () => navigate('/incidents'), { kind: 'ghost' }),
      ui.button('Export summary', async () => {
        const text = await attempt(md);
        if (text === undefined) return;
        const a = h('a', { href: URL.createObjectURL(new Blob([text], { type: 'text/markdown' })), download: `incident-${id}.md`, hidden: true });
        document.body.append(a);
        a.click();
        a.remove();
      }, { icon: 'download' }),
      me.admin && ui.button('Delete', async () => {
        if (await attempt(() => api('/incidents/' + id, { method: 'DELETE' }), 'Deleted') !== undefined) navigate('/incidents');
      }, { icon: 'trash', kind: 'ghost', confirm: `Delete incident ${id}? Its timeline goes with it.` })),
    h('div', { class: 'inc-page' },
      h('div', { class: 'inc-bar' }, badges(inc), h('span', { class: 'hint' },
        `Opened ${when(inc.start)}${inc.by ? ' by ' + inc.by : ''} · ${inc.end ? 'resolved after ' + lasted(inc.start, inc.end) : 'open for ' + lasted(inc.start, Date.now())}`)),
      h('div', { class: 'inc-detail' },
        h('div', { class: 'ui-col' },
          h('section', { class: 'inc-box inc-note' }, note, ui.row(ui.button('Add note', addNote, { kind: 'primary', small: true }), h('small', { class: 'hint' }, 'Ctrl+Enter adds it too'))),
          h('section', { class: 'inc-box' }, h('h2', {}, 'Timeline'), h('ol', { class: 'inc-tl' }, items)),
          h('section', { class: 'inc-box inc-summary' }, summary, ui.row(ui.button('Save summary', () => change({ summary: summary.value }, 'Saved'), { small: true })))),
        h('div', { class: 'ui-col' },
          h('section', { class: 'inc-box' }, h('h2', {}, 'Status'),
            ui.segmented(STATUSES.map(s => [s, s[0].toUpperCase() + s.slice(1)]), inc.status, v => change({ status: v }), { label: 'Status' }),
            ui.select(Object.keys(SEVERITY).map(k => [k, k[0].toUpperCase() + k.slice(1)]), inc.severity, v => change({ severity: v }), { label: 'Severity' })),
          h('section', { class: 'inc-box' }, h('h2', {}, 'Roles'), Object.keys(roles).sort((a, b) => (b === 'commander') - (a === 'commander') || a.localeCompare(b)).map(roleRow),
            ui.row(newRole, roleUser, ui.button('Add', () => {
              const role = newRole.value.trim().toLowerCase();
              if (role && roleUser.value.trim()) change({ roles: { [role]: roleUser.value.trim() } });
            }, { small: true }))),
          h('section', { class: 'inc-box' }, h('h2', {}, 'Paging'),
            paged && h('p', {}, ui.badge(paged.state, { triggered: 'bad', acknowledged: 'warn', resolved: 'good' }[paged.state] || 'neutral'),
              ` ${inc.page}${paged.ackBy ? ' · acknowledged by ' + paged.ackBy : ''}`),
            paged?.people?.length > 0 && h('p', { class: 'hint' }, 'Notified: ' + paged.people.join(', ')),
            ui.row(chain, ui.button('Page', async () => {
              const r = await attempt(() => api(`/incidents/${id}/page`, { method: 'POST', body: { chain: chain.value.trim() } }));
              if (r) { ui.toast(r.result); reload(); }
            }, { small: true }))),
          h('section', { class: 'inc-box' }, h('h2', {}, 'Title'), ui.row(ui.input(inc.title, v => v.trim() && v.trim() !== inc.title && change({ title: v.trim() }), { label: 'Title' })))))));
}

// ---- the Incidents widget

export class IncidentsWidget extends HTMLElement {
  static editor(options) {
    const o = { all: !!options?.all };
    return Object.defineProperty(ui.col(ui.checkbox('Resolved ones too', o.all, v => (o.all = v))), 'value', { get: () => (o.all ? { all: true } : {}) });
  }

  connectedCallback() {
    this.load();
    this.timer ||= setInterval(() => this.isConnected && this.load(), 30_000);
  }
  disconnectedCallback() {
    clearInterval(this.timer);
    this.timer = 0;
  }
  options() { this.load(); }
  async load() {
    let items;
    try {
      items = await api('/incidents?limit=50' + (this.options?.all ? '' : '&status=open'));
    } catch (e) {
      return this.replaceChildren(ui.empty(e.message, 'alert'));
    }
    this.replaceChildren(items.length ? h('ul', {}, items.map(inc => h('li', {}, h('a', { href: '/incidents/' + inc.id },
      h('b', {}, inc.title), badges(inc), h('small', {}, inc.end ? 'lasted ' + lasted(inc.start, inc.end) : lasted(inc.start, Date.now()))))))
      : ui.empty(this.options?.all ? 'No incidents' : 'No open incidents', 'check-circle'));
  }
}

if (!customElements.get('w-incidents')) customElements.define('w-incidents', IncidentsWidget);
