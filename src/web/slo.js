// The SLO page (/slo, /slo/<id>): the organization's SLOs with their error budget, and one in detail, with its SLI
// over the window, the budget burning down, burn rates and its burn-rate alerts; admins add, change and delete them.
// The SLO widget (w-slo, built in next to the query panel; options: { slo: id }) shows one on a dashboard. app.js
// imports this file when the page first opens or a dashboard has a built-in widget. The API is /api/slos (slo.go).
import * as ui from './ui.js';
import { h, icon, addStyle } from './ui.js';
import { api, attempt, modal, buttons, cancel, field, link } from '/static/app.js';

addStyle(`
.slo-page { display: grid; gap: 16px; padding: 8px 24px 96px; min-width: 0; }
.slo-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 300px), 1fr)); gap: 12px; }
.slo-card { display: grid; gap: 8px; padding: 14px; color: inherit; text-decoration: none; background: var(--card); border: 1px solid var(--line); border-radius: var(--radius); }
.slo-card:hover { border-color: var(--accent); }
.slo-card h2 { font-size: 15px; margin: 0; }
.slo-card small, .slo-page .hint { color: var(--muted); }
.slo-row { display: flex; flex-wrap: wrap; align-items: baseline; gap: 6px 16px; }
.slo-box { display: grid; gap: 10px; min-width: 0; padding: 14px; background: var(--card); border: 1px solid var(--line); border-radius: var(--radius); }
.slo-box h2 { font-size: 15px; margin: 0; }
.slo-box pre { margin: 0; padding: 8px 10px; background: var(--field); border-radius: var(--radius-control); font: 12px/1.5 var(--mono); white-space: pre-wrap; overflow-wrap: anywhere; }
.slo-tiles { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 180px), 1fr)); gap: 12px; }
.slo-alerts { list-style: none; margin: 0; padding: 0; display: grid; gap: 8px; }
.slo-alerts li { display: flex; flex-wrap: wrap; align-items: center; gap: 4px 10px; }
.slo-alerts code { font-size: 12px; overflow-wrap: anywhere; }
dialog.modal.slo-editor { width: min(44rem, calc(100% - 2rem)); }
.slo-editor textarea { font: 12px/1.5 var(--mono); min-height: 4.5rem; }
.slo-editor fieldset { display: grid; gap: 10px; margin: 0; padding: 10px 12px; border: 1px solid var(--line); border-radius: var(--radius-control); }
.slo-editor .ui-row > .ui-field { flex: 1 1 9rem; min-width: 0; }
w-slo { display: grid; gap: 8px; align-content: start; height: 100%; overflow: auto; }
w-slo a { color: inherit; text-decoration: none; font-weight: 600; }
@media (max-width: 640px) { .slo-page { padding: 4px 16px 96px; } }
`);

const WINDOWS = { '7d': 'the last 7 days', '28d': 'the last 28 days', '30d': 'the last 30 days', month: 'this calendar month' };
const BURNS = { '1h': '1 hour', '6h': '6 hours', '1d': '1 day', '3d': '3 days' };
const pct = (v, digits = 3) => v == null ? '—' : `${+v.toFixed(digits)} %`;
const times = v => v == null ? '—' : `${v.toFixed(1)}×`;
const tone = rem => rem <= 0 ? 'bad' : rem < 0.25 ? 'warn' : 'good';
const STATE_TONE = { firing: 'bad', pending: 'warn', watching: 'good', broken: 'bad', paused: 'neutral', disabled: 'off' };

// budgetBar is how much of the error budget is left, as a bar: overspent shows empty, with the number below 0.
const budgetBar = st => ui.bar(Math.max(0, Math.min(100, st.remaining * 100)), {
  label: 'Error budget left', detail: `${+(st.remaining * 100).toFixed(1)} %`, tone: tone(st.remaining), unit: '%', digits: 1,
});

function head(title, ...tools) {
  return h('header', { class: 'home-head' }, h('span', { class: 'logo' }, icon('activity')), h('h1', {}, title), h('div', { class: 'ex-tools' }, tools));
}

// sloPage shows the list, or one SLO when id is given.
export async function sloPage(main, id) {
  const me = await api('/me').catch(() => ({}));
  if (id) return detail(main, id, me);
  const list = await api('/slos');
  document.title = 'SLOs';
  main.replaceChildren(head('SLOs', me.admin && ui.button('New SLO', () => editor(null), { icon: 'plus', kind: 'primary' })),
    h('div', { class: 'slo-page' }, list.length ? h('div', { class: 'slo-grid' }, list.map(card))
      : ui.empty(me.admin ? 'No SLOs yet. Add one to follow an objective, like 99.9 % of requests good over 30 days, and its error budget.' : 'No SLOs yet.', 'activity')));
}

function card(o) {
  const st = o.status, firing = (st.alerts || []).filter(a => a.state === 'firing');
  return h('a', { class: 'slo-card', href: '/slo/' + o.id, onclick: link },
    h('div', { class: 'slo-row' }, h('h2', {}, o.name), firing.length > 0 && ui.badge(`${firing.length} firing`, 'bad'), o.provisioned && ui.badge('provisioned', 'neutral')),
    h('small', {}, `${o.target} % over ${WINDOWS[o.window]}`),
    h('div', { class: 'slo-row' }, ui.text(pct(st.sli), { size: 'lg', weight: 600 }),
      h('small', {}, st.total ? `burning ${times(st.burn?.['1h'])} over the last hour` : 'nothing counted yet')),
    budgetBar(st),
    st.fill && h('small', { class: st.fill.problem ? 'bad' : null }, st.fill.problem || `Filling in the past: ${Math.round(st.fill.progress * 100)} %`),
    st.problem && h('small', { class: 'bad' }, st.problem));
}

async function detail(main, id, me) {
  const o = await api('/slos/' + encodeURIComponent(id)), st = o.status;
  document.title = o.name;
  const rows = (st.points || []).map(p => ({ t: new Date(p.t), sli: p.sli, objective: o.target, left: +(p.remaining * 100).toFixed(2) }));
  const how = o.good ? h('pre', {}, `good:  ${o.good}\ntotal: ${o.total}`)
    : o.goodRule ? h('pre', {}, `good:  recording rule ${o.goodRule}\ntotal: recording rule ${o.totalRule}`)
      : h('pre', {}, `${o.feed} ${o.field} ${o.op} ${o.value}: good\n${o.feed} ${o.field}: total`);
  main.replaceChildren(
    head(o.name, ui.button('All SLOs', () => navigate('/slo'), { kind: 'ghost' }),
      me.admin && !o.provisioned && ui.button('Edit', () => editor(o), { icon: 'pencil' }),
      me.admin && !o.provisioned && ui.button('Delete', async () => {
        if (await attempt(() => api('/slos/' + encodeURIComponent(id), { method: 'DELETE' }), 'Deleted') !== undefined) navigate('/slo');
      }, { icon: 'trash', kind: 'ghost', confirm: `Delete the SLO ${o.name} and its alerts?` })),
    h('div', { class: 'slo-page' },
      o.description && h('p', { class: 'hint' }, o.description),
      st.problem && ui.alert(st.problem, { tone: 'bad' }),
      st.fill && ui.alert(st.fill.problem || `Filling in its past from the logs, spans and history there are: ${Math.round(st.fill.progress * 100)} % done. The numbers grow as it goes.`,
        { tone: st.fill.problem ? 'bad' : 'warn', title: st.fill.problem ? 'Filling in its past failed for now; it tries again' : null }),
      !st.total && !st.fill && ui.alert('Nothing counted yet: there was nothing to count in its window, and good and total are recorded every 5 minutes.', { tone: 'warn' }),
      h('div', { class: 'slo-tiles' },
        h('div', { class: 'slo-box' }, ui.stat(st.sli, { label: 'SLI', unit: ' %', digits: 3, sub: `objective ${o.target} % over ${WINDOWS[o.window]}`, size: 'lg' })),
        h('div', { class: 'slo-box' }, ui.stat(st.remaining * 100, { label: 'Error budget left', unit: ' %', digits: 1, tone: tone(st.remaining), sub: `${st.total - st.good} bad of ${st.total}`, size: 'lg' })),
        h('div', { class: 'slo-box' }, h('h2', {}, 'Burn rate'), ui.keyValue(Object.fromEntries(Object.entries(BURNS).map(([k, label]) => [label, times(st.burn?.[k])]))),
          h('small', { class: 'hint' }, '1× spends the budget exactly by the window’s end.'))),
      h('section', { class: 'slo-box' }, h('h2', {}, 'SLI'),
        rows.length ? ui.chart(rows, { x: 't', series: [{ key: 'sli', label: 'SLI' }, { key: 'objective', label: 'Objective', tone: 'neutral' }], unit: '%', height: 220, label: 'SLI over the window' })
          : ui.empty('No data yet')),
      h('section', { class: 'slo-box' }, h('h2', {}, 'Error budget burn-down'),
        rows.length ? ui.chart(rows, { x: 't', type: 'area', series: [{ key: 'left', label: 'Budget left' }], unit: '%', height: 220, gradient: true, label: 'Error budget left over the window' })
          : ui.empty('No data yet')),
      h('section', { class: 'slo-box' }, h('h2', {}, 'Alerts'), alerts(o)),
      h('section', { class: 'slo-box' }, h('h2', {}, 'How it counts'), how)));
}

function alerts(o) {
  if (!o.alerts) return h('p', { class: 'hint' }, 'No burn-rate alerts. Edit the SLO to have a scheduler source run them.');
  const list = o.status.alerts || [];
  return [h('p', { class: 'hint' }, `Run by the scheduler source ${o.alerts.source}, sent ${!o.alerts.send || o.alerts.send === 'route' ? 'through its routes' : 'to ' + o.alerts.send}, labeled slo=${o.id}.`),
    list.length ? h('ul', { class: 'slo-alerts' }, list.map(r => h('li', {}, ui.badge(r.state, STATE_TONE[r.state] || 'neutral'), h('b', {}, r.name),
      r.problem && h('small', { class: 'bad' }, r.problem),
      (r.alerts || []).filter(a => a.state !== 'resolved').map(a => h('code', {}, `${a.state} since ${new Date(a.since).toLocaleString()}: ${(+a.value).toFixed(1)}×`)))))
      : h('p', { class: 'hint' }, 'The scheduler hasn’t reported them yet.')];
}

// navigate opens another page of the app, as its links do.
function navigate(path) {
  history.pushState(null, '', path);
  dispatchEvent(new PopStateEvent('popstate'));
}

// editor makes a new SLO (o null) or changes one, in a dialog.
async function editor(o) {
  const x = structuredClone(o || { target: 99.9, window: '30d' });
  const [rules, insts, feeds] = await Promise.all([api('/recording').then(r => r.rules, () => []), api('/instances').catch(() => []), api('/feeds').catch(() => [])]);
  const kind0 = x.goodRule ? 'rules' : x.feed ? 'feed' : 'queries';
  const input = (v, attrs = {}) => h('input', { value: v ?? '', ...attrs });
  const area = (v, placeholder) => h('textarea', { rows: 3, spellcheck: false, placeholder }, v || '');
  const pick = (list, v, attrs = {}) => h('select', attrs, list.map(([k, label]) => h('option', { value: k, selected: k === (v ?? '') }, label)));
  const id = input(o?.id, { required: true, pattern: '[a-z0-9][a-z0-9\\-]{0,27}', maxlength: 28, disabled: !!o, placeholder: 'api-availability' });
  const name = input(x.name, { required: true, maxlength: 100 }), desc = input(x.description, { maxlength: 2000 });
  const target = input(x.target, { type: 'number', required: true, min: 0.001, max: 99.999, step: 'any' });
  const win = pick(Object.entries(WINDOWS).map(([k, v]) => [k, v[0].toUpperCase() + v.slice(1)]), x.window);
  const good = area(x.good, 'sum(count_over_time({app="api"} | status < 500 [5m]))'), total = area(x.total, 'sum(count_over_time({app="api"}[5m]))');
  const ruleList = [['', 'Pick a recording rule'], ...rules.map(r => [r.name, r.name])];
  const goodRule = pick(ruleList, x.goodRule), totalRule = pick(ruleList, x.totalRule);
  const feed = pick([['', 'Pick a feed'], ...feeds.filter(f => !f.id.startsWith('*/')).map(f => [f.id, f.label || f.id])], x.feed);
  const fieldName = input(x.field, { placeholder: 'up' }), op = pick(['==', '!=', '<', '<=', '>', '>='].map(v => [v, v]), x.op || '==');
  const value = input(x.value ?? 1, { type: 'number', step: 'any' });
  const parts = {
    queries: h('div', { class: 'ui-col' }, field('Good', good, 'A metric query (LogQL or TraceQL) of the good events in 5 minutes'), field('Total', total, 'The same, of all events')),
    rules: h('div', { class: 'ui-row' }, field('Good', goodRule), field('Total', totalRule)),
    feed: h('div', { class: 'ui-col' }, field('Feed', feed), h('div', { class: 'ui-row' }, field('Field', fieldName), field('Good when', op), field('Value', value)),
      h('small', { class: 'hint' }, 'Each reading counts: good when the condition holds. From the feed’s history or log lines.')),
  };
  let kind = kind0;
  const show = () => Object.entries(parts).forEach(([k, el]) => { el.hidden = k !== kind; });
  const kindPick = ui.segmented([['queries', 'Queries'], ['rules', 'Recording rules'], ['feed', 'A feed’s field']], kind, v => { kind = v; show(); }, { label: 'Good and total from' });
  show();
  const sources = insts.filter(i => i.module === 'scheduler').map(i => [i.name, i.name]);
  const notify = insts.filter(i => i.module === 'notify').map(i => ['server/' + i.name, i.name]);
  const al = x.alerts || {};
  const alertsOn = h('input', { type: 'checkbox', checked: !!x.alerts });
  const source = pick([['', sources.length ? 'Pick a scheduler source' : 'Add a scheduler source first'], ...sources], al.source);
  const send = pick([['route', 'Through its routes'], ...notify], al.send || 'route'), channels = input(al.channels, { placeholder: 'phone,mail' });
  const incident = h('input', { type: 'checkbox', checked: !!al.incident }), page = input(al.page, { placeholder: 'An escalation chain, like platform' });
  const alertBox = h('fieldset', {}, h('label', { class: 'check' }, alertsOn, 'Burn-rate alerts: 1 h and 5 min over 14.4×, 6 h and 30 min over 6×, 3 days and 6 h over 1×'),
    h('div', { class: 'ui-row' }, field('Run by', source), field('Send', send), field('Channels', channels, 'With a notify source')),
    h('label', { class: 'check' }, incident, 'Fast and medium burns open an incident'), field('Page', page, 'Optional: the escalation chain the incident pages'));
  const d = modal(o ? 'Edit SLO' : 'New SLO', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const body = { name: name.value, description: desc.value, target: +target.value, window: win.value };
      if (kind === 'queries') Object.assign(body, { good: good.value.trim(), total: total.value.trim() });
      if (kind === 'rules') Object.assign(body, { goodRule: goodRule.value, totalRule: totalRule.value });
      if (kind === 'feed') Object.assign(body, { feed: feed.value, field: fieldName.value.trim(), op: op.value, value: +value.value });
      if (alertsOn.checked) body.alerts = { source: source.value, send: send.value, channels: send.value === 'route' ? '' : channels.value.trim(), incident: incident.checked, page: page.value.trim() };
      const key = o?.id || id.value.trim();
      if (await attempt(() => api('/slos/' + encodeURIComponent(key), { method: 'PUT', body }), 'Saved') === undefined) return;
      d.close();
      navigate('/slo/' + key);
    },
  }, !o && field('ID', id, 'Lowercase letters, digits and dashes; it names its recording rules and alerts'), field('Name', name), field('Description', desc),
  h('div', { class: 'ui-row' }, field('Objective (% good)', target), field('Over', win)), kindPick, ...Object.values(parts), alertBox,
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
  d.classList.add('slo-editor');
}

// ---- the SLO widget

export class SLOWidget extends HTMLElement {
  static editor(options) {
    const o = { slo: options?.slo || '' };
    const box = h('span', {});
    const fill = list => box.replaceChildren(ui.select([['', 'Pick an SLO'], ...list.map(x => [x.id, x.name])], o.slo, v => (o.slo = v), { label: 'SLO' }));
    fill(o.slo ? [{ id: o.slo, name: o.slo }] : []);
    api('/slos').then(fill, () => {});
    return Object.defineProperty(ui.col(ui.field('SLO', box)), 'value', { get: () => (o.slo ? { slo: o.slo } : {}) });
  }

  connectedCallback() {
    this.load();
    this.timer ||= setInterval(() => this.isConnected && this.load(), 60_000); // recorded every 5 minutes
  }
  disconnectedCallback() {
    clearInterval(this.timer);
    this.timer = 0;
  }
  options() { this.load(); }
  async load() {
    const id = this.options?.slo;
    if (!id) return this.replaceChildren(ui.empty('Pick an SLO in the widget’s options', 'activity'));
    let o;
    try {
      o = await api('/slos/' + encodeURIComponent(id));
    } catch (e) {
      return this.replaceChildren(ui.empty(e.message, 'alert'));
    }
    const st = o.status, firing = (st.alerts || []).some(a => a.state === 'firing');
    this.replaceChildren(...[
      h('div', { class: 'slo-row' }, h('a', { href: '/slo/' + o.id }, o.name), firing && ui.badge('burning', 'bad')),
      h('div', { class: 'slo-row' }, ui.text(pct(st.sli), { size: 'lg', weight: 600 }), h('small', {}, `of ${o.target} % · ${times(st.burn?.['1h'])} in the last hour`)),
      budgetBar(st),
      (st.points || []).length > 1 && ui.sparkline(st.points.map(p => p.remaining * 100), { tone: tone(st.remaining), keep: 200 })].filter(Boolean));
  }
}

if (!customElements.get('w-slo')) customElements.define('w-slo', SLOWidget);
