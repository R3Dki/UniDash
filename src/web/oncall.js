// The on-call page (/oncall, oncall.go): who's paged now and how it's going, schedules with who's on call now and
// next and a calendar of the coming weeks, overrides, escalation chains, and contact routes (one's own; admins see
// everyone's). /oncall/p/<token> is a notification's link: the page it's about, acknowledged or resolved in one
// click. The w-oncall widget shows who's on call on a dashboard. app.js imports this file when needed.
import * as ui from './ui.js';
import { h, icon, addStyle } from './ui.js';
import { api, attempt, toast, modal, buttons, cancel, link } from '/static/app.js';

addStyle(`
.oc { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; padding: 8px 24px 96px; }
.oc-card { display: grid; gap: 10px; min-width: 0; padding: 14px; background: var(--card); border: 1px solid var(--line); border-radius: var(--radius);
  backdrop-filter: blur(var(--blur)); -webkit-backdrop-filter: blur(var(--blur)); }
.oc-card > header { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; }
.oc-card h2 { font-size: 15px; }
.oc-item { display: grid; gap: 4px; padding: 10px 0; border-top: 1px solid var(--line); }
.oc-item:first-of-type { border-top: 0; }
.oc-row { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 10px; }
.oc-row b { font-weight: 600; }
.oc-row .grow { flex: 1; min-width: 12ch; }
.oc small, .oc-muted { color: var(--muted); font-size: 12px; }
.oc-log { margin: 0; padding-left: 18px; font-size: 12px; color: var(--muted); }
.oc-log .bad { color: var(--bad); }
.oc-layer { display: grid; gap: 8px; padding: 10px; border: 1px solid var(--line); border-radius: var(--radius-control); }
.oc-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(12rem, 1fr)); gap: 8px; align-items: end; }
.oc-card > header select { width: auto; }
dialog.modal.oc-wide { width: min(46rem, calc(100% - 2rem)); }
.oc-link { max-width: 34rem; margin: 10vh auto; }
@media (max-width: 700px) { .oc { padding: 4px 12px 96px; } .oc-link { margin-top: 4vh; } }
w-oncall { display: grid; align-content: start; gap: 8px; height: 100%; overflow: auto; font-size: 13px; }
w-oncall .who { display: grid; gap: 1px; }
w-oncall .who b { font-size: 15px; }
`);

const when = t => new Date(t).toLocaleString([], { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
const STATE = { triggered: 'bad', acknowledged: 'warn', resolved: 'good' };
const SEV = { critical: 'bad', warning: 'warn', info: 'neutral' };
const card = (title, tools, ...kids) => h('section', { class: 'oc-card' }, h('header', {}, h('h2', {}, title), tools && ui.row(tools)), ...kids);
const words = list => list.length < 2 ? list.join('') : list.slice(0, -1).join(', ') + ' and ' + list.at(-1);
const people = s => s.split(/[\s,]+/).filter(Boolean);

// form opens a dialog whose Save runs save, which returns something (not undefined) once it worked.
function form(title, body, save, wide) {
  const d = modal(title, h('form', {
    onsubmit: async e => {
      e.preventDefault();
      if (await attempt(save) !== undefined) d.close();
    },
  }, body, buttons(cancel(() => d), h('button', { class: 'primary' }, 'Save'))));
  if (wide) d.classList.add('oc-wide');
  return d;
}

export async function onCallPage(main) {
  const m = location.pathname.match(/^\/oncall\/p\/([\w-]+)$/);
  if (m) return linkPage(main, m[1]);
  const body = h('div', { class: 'oc' });
  main.replaceChildren(h('header', { class: 'home-head' }, h('span', { class: 'logo' }, icon('bell')), h('h1', {}, 'On-call')), body);
  const draw = async () => {
    const v = await api('/oncall');
    body.replaceChildren(pagesCard(v, draw), schedulesCard(v, draw), chainsCard(v, draw), contactsCard(v, draw));
  };
  await draw();
  const timer = setInterval(() => document.contains(body) ? !document.querySelector('dialog[open]') && draw().catch(() => {}) : clearInterval(timer), 30_000);
}

// ---- pages

function pageItem(p, draw, full) {
  const act = how => attempt(() => api(`/oncall/pages/${p.id}/${how}`, { method: 'POST' })).then(r => r !== undefined && (toast(r), draw()));
  const reached = (p.people || []).map(u => {
    const evs = p.log.filter(e => e.user === u);
    return `${u}${evs.some(e => e.ok) ? '' : evs.length ? ' (not reached)' : ''}`;
  });
  return h('div', { class: 'oc-item' },
    h('div', { class: 'oc-row' }, ui.badge(p.state, STATE[p.state]), h('b', { class: 'grow' }, p.title),
      ui.badge(p.severity, SEV[p.severity]),
      p.state === 'triggered' && ui.button('Acknowledge', () => act('ack'), { small: true, kind: 'primary' }),
      p.state !== 'resolved' && ui.button('Resolve', () => act('resolve'), { small: true })),
    h('small', {}, [`${p.chain} · ${when(p.created)}`, reached.length && 'notified ' + words(reached),
      p.ackBy && 'acknowledged by ' + p.ackBy, p.doneBy && 'resolved by ' + p.doneBy, p.next && 'next step ' + when(p.next)].filter(Boolean).join(' · ')),
    p.text && h('small', {}, p.text),
    p.link && h('small', {}, h('a', { href: p.link, target: '_blank', rel: 'noopener' }, 'More about it')),
    h('details', { open: !!full }, h('summary', { class: 'oc-muted' }, 'What happened'),
      h('ol', { class: 'oc-log' }, p.log.map(e => h('li', { class: e.ok || !e.user ? null : 'bad' }, `${when(e.t)} ${e.user ? e.user + ' ' : ''}${e.text}`)))));
}

function pagesCard(v, draw) {
  const open = v.pages.filter(p => p.state !== 'resolved'), done = v.pages.filter(p => p.state === 'resolved');
  const page = v.canPage && v.chains.length > 0 && ui.button('Page', () => pageDialog(v, draw), { icon: 'bell', small: true });
  const keep = v.settings && ui.button('', () => {
    const days = h('input', { type: 'number', min: 1, max: 3650, value: v.settings.keepDays, required: true });
    form('On-call settings', ui.field('Keep resolved pages (days)', days, 'For every organization; older ones are forgotten.'), async () => {
      await api('/oncall/settings', { method: 'PUT', body: { keepDays: +days.value } });
      draw();
      return true;
    });
  }, { icon: 'sliders', small: true, title: 'On-call settings' });
  return card('Paged now', [page, keep], open.length ? open.map(p => pageItem(p, draw)) : ui.empty('Nobody is being paged', 'check-circle'),
    done.length > 0 && h('details', {}, h('summary', { class: 'oc-muted' }, `Resolved in the last week (${done.length})`), done.map(p => pageItem(p, draw))));
}

function pageDialog(v, draw) {
  const chain = ui.select(v.chains.map(c => c.name), v.chains[0].name);
  const title = h('input', { required: true, maxlength: 1024 }), text = h('textarea', { rows: 3, maxlength: 4096 });
  const sev = ui.select([['critical', 'Critical'], ['warning', 'Warning'], ['info', 'Info']], 'critical');
  form('Page an escalation chain', ui.col(ui.field('Chain', chain), ui.field('Title', title), ui.field('Text', text), ui.field('Severity', sev)), async () => {
    await api(`/oncall/chains/${chain.value}/page`, { method: 'POST', body: { title: title.value, text: text.value, severity: sev.value } });
    draw();
    return true;
  });
}

// linkPage is a notification's link: what it's about, and a button to acknowledge or resolve it.
async function linkPage(main, token) {
  const { page: p, for: to } = await api('/oncall/link/' + token);
  const act = how => attempt(() => api(`/oncall/${how}/${token}`, { method: 'POST' })).then(r => r !== undefined && (toast(r), linkPage(main, token)));
  main.replaceChildren(h('div', { class: 'oc oc-link' }, card(p.title, null,
    h('div', { class: 'oc-row' }, ui.badge(p.state, STATE[p.state]), ui.badge(p.severity, SEV[p.severity]), h('small', {}, `${p.chain} · ${when(p.created)}${to ? ' · sent to ' + to : ''}`)),
    p.text && h('p', {}, p.text),
    p.link && h('a', { href: p.link, target: '_blank', rel: 'noopener' }, 'More about it'),
    p.state === 'resolved' ? h('p', {}, `Resolved${p.doneBy ? ' by ' + p.doneBy : ''}.`)
      : ui.row(p.state === 'triggered' && ui.button('Acknowledge', () => act('ack'), { kind: 'primary', icon: 'check' }), ui.button('Resolve', () => act('resolve'))),
    p.ackBy && p.state === 'acknowledged' && h('p', { class: 'oc-muted' }, `Acknowledged by ${p.ackBy}: escalation stopped.`),
    h('a', { href: '/oncall', onclick: link }, 'All of on-call'))));
}

// ---- schedules

// removedAlert flags a schedule or chain that people were taken out of, as they were deleted or left.
const removedAlert = (list, what) => ui.alert(`${words(list)} ${list.length === 1 ? 'was' : 'were'} removed from it, so it goes on without ${list.length === 1 ? 'them' : 'those people'}. ` +
  (what === 'schedule' ? 'Check its layers and overrides' : 'Check its steps') + ', then save it to clear this.', { tone: 'warn' });

function schedulesCard(v, draw) {
  const range = h('select', { 'aria-label': 'Calendar' }, [[7, 'Next week'], [14, 'Next 2 weeks'], [28, 'Next 4 weeks'], [56, 'Next 8 weeks']].map(([d, t]) => h('option', { value: d, selected: d === 14 }, t)));
  const cal = h('div');
  const showCal = async () => {
    const from = new Date(), to = new Date(from.getTime() + range.value * 864e5);
    const rows = await Promise.all(v.schedules.map(async sc => {
      const list = sc.problem ? [] : await api(`/oncall/schedules/${sc.name}/shifts?from=${from.toISOString()}&to=${to.toISOString()}`).catch(() => []);
      return { label: sc.name, points: list.map(s => ({ t: s.from, state: s.user || null })), end: to };
    }));
    cal.replaceChildren(rows.length ? ui.stateTimeline(rows, { start: from, end: to, label: 'Who is on call' }) : '');
  };
  range.addEventListener('change', showCal);
  if (v.schedules.length) showCal();
  return card('Schedules', [v.schedules.length > 0 && range, v.canEdit && ui.button('New schedule', () => scheduleDialog(v, draw), { icon: 'plus', small: true })],
    v.schedules.length ? v.schedules.map(sc => scheduleItem(sc, v, draw)) : ui.empty('No schedules yet', 'calendar'), cal);
}

function scheduleItem(sc, v, draw) {
  const mine = sc.layers.some(l => l.people.includes(v.me));
  const ov = sc.overrides || [];
  const del = o => attempt(() => api(`/oncall/schedules/${sc.name}/overrides/${o.id}`, { method: 'DELETE' }), 'Override removed').then(r => r !== undefined && draw());
  return h('div', { class: 'oc-item' },
    h('div', { class: 'oc-row' }, h('b', { class: 'grow' }, sc.name, sc.zone && h('small', {}, ' ' + sc.zone)),
      sc.provisioned && ui.badge('provisioned', 'neutral'),
      (v.canEdit || mine) && ui.button('Override', () => overrideDialog(sc, v, draw), { small: true }),
      v.canEdit && ui.menu('', [{ label: 'Edit', icon: 'pencil', onclick: () => scheduleDialog(v, draw, sc) },
        { label: 'Delete', icon: 'trash', danger: true, onclick: () => confirm(`Delete schedule ${sc.name}?`) &&
          attempt(() => api('/oncall/schedules/' + sc.name, { method: 'DELETE' }), 'Deleted').then(r => r !== undefined && draw()) }], { small: true, title: 'Actions' })),
    sc.removed?.length > 0 && removedAlert(sc.removed, 'schedule'),
    sc.problem ? h('small', { class: 'bad' }, sc.problem) : h('div', { class: 'oc-row' },
      h('span', {}, 'Now: ', h('b', {}, sc.now?.user || 'nobody'), sc.now && h('small', {}, ` ${sc.next ? 'until ' + when(sc.now.to) : 'for 8 weeks or more'}${sc.now.layer ? ' · ' + sc.now.layer : ''}`)),
      sc.next && h('span', {}, 'Next: ', h('b', {}, sc.next.user || 'nobody'), h('small', {}, ` from ${when(sc.next.from)}`))),
    h('small', {}, sc.layers.map(l => `${l.name || 'Layer'}: ${l.people.join(' → ') || 'nobody'}, ${l.days === 1 ? 'daily' : l.days === 7 ? 'weekly' : `every ${l.days} days`} from ${l.start.replace('T', ' ')}` +
      (l.only?.length ? ', only ' + l.only.map(w => `${w.days?.join(' ') || 'every day'} ${w.from}–${w.to}`).join('; ') : '')).join(' · ')),
    ov.length > 0 && h('ul', { class: 'oc-log' }, ov.map(o => h('li', {}, `${o.user} covers ${o.from.replace('T', ' ')} – ${o.to.replace('T', ' ')}${o.by ? ' (added by ' + o.by + ')' : ''} `,
      (v.canEdit || mine) && ui.button('', () => del(o), { icon: 'x', small: true, title: 'Remove this override' })))));
}

function overrideDialog(sc, v, draw) {
  const user = ui.select(v.people.map(p => p.name), v.me);
  const from = h('input', { type: 'datetime-local', required: true }), to = h('input', { type: 'datetime-local', required: true });
  form(`Override on ${sc.name}`, ui.col(ui.field('Who covers', user), ui.row(ui.field('From', from), ui.field('To', to)),
    h('p', { class: 'hint' }, `Times in ${sc.zone || 'the server’s time zone'}. An override beats every layer.`)), async () => {
    await api(`/oncall/schedules/${sc.name}/overrides`, { method: 'POST', body: { user: user.value, from: from.value, to: to.value } });
    draw();
    return true;
  });
}

function scheduleDialog(v, draw, sc) {
  const s = structuredClone(sc || { layers: [{ people: [v.me], start: new Date().toISOString().slice(0, 10) + 'T09:00', days: 7 }] });
  const name = h('input', { required: true, pattern: '[a-z0-9][a-z0-9-]*', value: sc?.name || '', disabled: !!sc, placeholder: 'platform' });
  const zones = Intl.supportedValuesOf?.('timeZone') || [];
  const zone = ui.input(s.zone || '', x => (s.zone = x.trim()), { placeholder: Intl.DateTimeFormat().resolvedOptions().timeZone + ' (empty: the server’s)', suggestions: zones, live: true });
  const layers = h('div', { class: 'ui-col' });
  const drawLayers = () => layers.replaceChildren(...s.layers.map((l, i) => h('div', { class: 'oc-layer' },
    h('div', { class: 'oc-row' }, h('b', { class: 'grow' }, `Layer ${i + 1}`, i === s.layers.length - 1 && s.layers.length > 1 ? ' (wins over the ones above)' : ''),
      s.layers.length > 1 && ui.button('', () => { s.layers.splice(i, 1); drawLayers(); }, { icon: 'trash', small: true, title: 'Remove this layer' })),
    h('div', { class: 'oc-grid' },
      ui.field('Name', ui.input(l.name || '', x => (l.name = x), { placeholder: 'Primary', live: true })),
      ui.field('People, in turn', ui.input(l.people.join(', '), x => (l.people = people(x)), { live: true, placeholder: 'amy, tony' })),
      ui.field('First hand-over', h('input', { type: 'datetime-local', value: l.start, required: true, oninput: e => (l.start = e.target.value) })),
      ui.field('Each turn, in days', ui.input(l.days, x => (l.days = x || 1), { type: 'number', min: 1, max: 365 }), '1 daily, 7 weekly')),
    h('small', {}, 'On call only at these times (none: always):'),
    (l.only || []).map((w, j) => ui.row(ui.weekdays(w.days || [], x => (w.days = x)),
      h('input', { type: 'time', value: w.from, required: true, oninput: e => (w.from = e.target.value), 'aria-label': 'From' }),
      h('input', { type: 'time', value: w.to, required: true, oninput: e => (w.to = e.target.value), 'aria-label': 'To' }),
      ui.button('', () => { l.only.splice(j, 1); drawLayers(); }, { icon: 'x', small: true, title: 'Remove these hours' }))),
    ui.row(ui.button('Add hours', () => { (l.only ||= []).push({ days: ['mon', 'tue', 'wed', 'thu', 'fri'], from: '09:00', to: '17:00' }); drawLayers(); }, { small: true, icon: 'plus' })))));
  drawLayers();
  form(sc ? `Schedule ${sc.name}` : 'New schedule', ui.col(ui.row(ui.field('Name', name), ui.field('Time zone', zone)),
    h('p', { class: 'hint' }, `People: ${v.people.map(p => p.name).join(', ')}. Hand-overs keep their time of day across daylight saving time.`),
    layers, ui.row(ui.button('Add a layer', () => { s.layers.push({ people: [], start: s.layers[0].start, days: 7 }); drawLayers(); }, { small: true, icon: 'plus' }))), async () => {
    for (const l of s.layers) for (const w of l.only || []) if (!w.days?.length) delete w.days;
    const body = { zone: s.zone || undefined, layers: s.layers.map(l => ({ name: l.name || undefined, people: l.people, start: l.start, days: l.days, only: l.only?.length ? l.only : undefined })), overrides: s.overrides };
    await api('/oncall/schedules/' + (sc?.name || name.value), { method: 'PUT', body });
    draw();
    return true;
  }, true);
}

// ---- escalation chains

const stepText = x => [x.schedule && `who's on call on ${x.schedule}`, x.users?.length && words(x.users), x.group && `everyone in ${x.group}`].filter(Boolean).join(', ');

function chainsCard(v, draw) {
  return card('Escalation chains', v.canEdit && v.schedules.length + v.people.length > 0 && ui.button('New chain', () => chainDialog(v, draw), { icon: 'plus', small: true }),
    v.chains.length ? v.chains.map(c => h('div', { class: 'oc-item' },
      h('div', { class: 'oc-row' }, h('b', { class: 'grow' }, c.name), c.provisioned && ui.badge('provisioned', 'neutral'),
        v.canEdit && ui.menu('', [{ label: 'Edit', icon: 'pencil', onclick: () => chainDialog(v, draw, c) },
          { label: 'Delete', icon: 'trash', danger: true, onclick: () => confirm(`Delete escalation chain ${c.name}? Its open pages stop escalating.`) &&
            attempt(() => api('/oncall/chains/' + c.name, { method: 'DELETE' }), 'Deleted').then(r => r !== undefined && draw()) }], { small: true, title: 'Actions' })),
      c.removed?.length > 0 && removedAlert(c.removed, 'chain'),
      h('ol', { class: 'oc-log' }, c.steps.map(x => h('li', {}, `${stepText(x)}, then ${x.wait || '5m'}`))),
      c.repeat > 0 && h('small', {}, `Starts over ${c.repeat === 1 ? 'once' : c.repeat + ' times'} when nobody acknowledges.`)))
      : ui.empty('No escalation chains yet. A scheduler route with "chain" pages one.', 'bell'));
}

function chainDialog(v, draw, c) {
  const s = structuredClone(c || { steps: [{ schedule: v.schedules[0]?.name || '', wait: '10m' }], repeat: 0 });
  const name = h('input', { required: true, pattern: '[a-z0-9][a-z0-9-]*', value: c?.name || '', disabled: !!c, placeholder: 'platform' });
  const steps = h('div', { class: 'ui-col' });
  const drawSteps = () => steps.replaceChildren(...s.steps.map((x, i) => h('div', { class: 'oc-layer' },
    h('div', { class: 'oc-row' }, h('b', { class: 'grow' }, `Step ${i + 1}`),
      s.steps.length > 1 && ui.button('', () => { s.steps.splice(i, 1); drawSteps(); }, { icon: 'trash', small: true, title: 'Remove this step' })),
    h('div', { class: 'oc-grid' },
      ui.field('Who’s on call on', ui.select([['', 'No schedule'], ...v.schedules.map(sc => sc.name)], x.schedule || '', y => (x.schedule = y))),
      ui.field('People', ui.input((x.users || []).join(', '), y => (x.users = people(y)), { live: true, placeholder: 'tony' })),
      ui.field('Everyone in', ui.select([['', 'No group'], ...v.groups], x.group || '', y => (x.group = y))),
      ui.field('Then wait', ui.input(x.wait || '', y => (x.wait = y.trim()), { live: true, placeholder: '5m' }))))));
  drawSteps();
  const repeat = h('input', { type: 'number', min: 0, max: 10, value: s.repeat || 0 });
  form(c ? `Chain ${c.name}` : 'New escalation chain', ui.col(ui.field('Name', name),
    h('p', { class: 'hint' }, 'Each step notifies its people through their contact routes, then waits before the next one, until someone acknowledges.'),
    steps, ui.row(ui.button('Add a step', () => { s.steps.push({ wait: '10m' }); drawSteps(); }, { small: true, icon: 'plus' })),
    ui.field('Start over when nobody acknowledged', repeat, 'Times, 0 to 10')), async () => {
    const body = { steps: s.steps.map(x => ({ schedule: x.schedule || undefined, users: x.users?.length ? x.users : undefined, group: x.group || undefined, wait: x.wait || undefined })), repeat: +repeat.value || undefined };
    await api('/oncall/chains/' + (c?.name || name.value), { method: 'PUT', body });
    draw();
    return true;
  }, true);
}

// ---- contact routes

const TO_HINT = 'Your address on the channel: an email address, a Telegram chat id, an ntfy topic, a Pushover user key or a Matrix room; ' +
  'or a channel URL of your own (like ntfy://ntfy.sh/your-topic) where the source allows it. Empty: the channel as it is.';

function contactsCard(v, draw) {
  const me = v.people.find(p => p.name === v.me);
  return card('Contact routes', ui.button('Your contact routes', () => contactsDialog(v, v.me, draw), { small: true, icon: 'pencil' }),
    me && !me.reachable && ui.alert('Nobody can page you yet: add a contact route.', { tone: 'warn' }),
    v.canEdit && ui.list(v.people.map(p => ({ label: p.name, tone: p.reachable ? 'good' : 'warn', sub: p.reachable ? 'has contact routes' : 'can’t be paged: no contact routes',
      onclick: () => contactsDialog(v, p.name, draw) }))));
}

async function contactsDialog(v, user, draw) {
  const list = await attempt(() => api('/oncall/contacts/' + user));
  if (!list) return;
  const rows = h('div', { class: 'ui-col' });
  const drawRows = () => rows.replaceChildren(...list.map((c, i) => {
    const src = v.sources.find(x => x.name === c.source);
    return h('div', { class: 'oc-grid' },
      ui.field('Notify source', ui.select(v.sources.map(x => x.name), c.source, x => { c.source = x; drawRows(); }, { placeholder: 'Pick one' })),
      ui.field('Channel', src?.channels.length ? ui.select([['', 'Its default'], ...src.channels], c.channel || '', x => (c.channel = x))
        : ui.input(c.channel || '', x => (c.channel = x.trim()), { live: true, placeholder: 'its default' })),
      ui.field('Address', ui.input(c.to || '', x => (c.to = x.trim()), { live: true, placeholder: 'you@example.com' })),
      ui.button('', () => { list.splice(i, 1); drawRows(); }, { icon: 'trash', small: true, title: 'Remove this route' }));
  }));
  drawRows();
  const save = () => api('/oncall/contacts/' + user, { method: 'PUT', body: list.map(c => ({ source: c.source, channel: c.channel || undefined, to: c.to || undefined })) });
  const test = ui.button('Save and send a test', async () => {
    if (await attempt(save) === undefined) return;
    const evs = await attempt(() => api(`/oncall/contacts/${user}/test`, { method: 'POST' }));
    if (evs) toast(evs.map(e => e.text).join('\n'), !evs.every(e => e.ok));
    draw();
  }, { small: true });
  form(user === v.me ? 'Your contact routes' : `Contact routes of ${user}`, ui.col(
    h('p', { class: 'hint' }, 'How a page reaches ' + (user === v.me ? 'you' : user) + ': each route is a notify source’s channel. ' + TO_HINT),
    v.sources.length ? rows : ui.alert('Add a notify source first (Server settings → Server sources).', { tone: 'warn' }),
    ui.row(v.sources.length > 0 && ui.button('Add a route', () => { list.push({ source: v.sources[0].name }); drawRows(); }, { small: true, icon: 'plus' }), list.length > 0 && test)), async () => {
    await save();
    draw();
    return true;
  }, true);
}

// ---- the widget: who's on call now and next on each schedule (or the one its options pick), and open pages

export class OnCallWidget extends HTMLElement {
  static editor(options) {
    const o = { ...options };
    const pick = list => ui.select([['', 'Every schedule'], ...list], o.schedule || '', x => (o.schedule = x || undefined), { label: 'Schedule' });
    const box = h('span', {}, pick(o.schedule ? [o.schedule] : []));
    api('/oncall').then(v => box.replaceChildren(pick(v.schedules.map(s => s.name))), () => {});
    const el = ui.col(ui.field('Show', box));
    return Object.defineProperty(el, 'value', { get: () => ({ ...o.schedule && { schedule: o.schedule } }) });
  }

  connectedCallback() {
    this.load();
    this.timer ||= setInterval(() => this.isConnected ? this.load() : (clearInterval(this.timer), this.timer = null), 60_000);
  }
  async load() {
    try {
      this.v = await api('/oncall');
    } catch (e) {
      return this.replaceChildren(ui.empty(e.status === 401 ? 'Log in to see who’s on call' : e.message));
    }
    this.show();
  }
  options() { this.show(); } // app.js calls it when the options change (and sets this.options)
  show() {
    const v = this.v;
    if (!v) return;
    const want = this.options?.schedule, list = v.schedules.filter(s => !want || s.name === want), open = v.pages.filter(p => p.state !== 'resolved');
    this.replaceChildren(...[...list.map(s => h('div', { class: 'who' }, h('small', {}, s.name), h('b', {}, s.now?.user || 'nobody'),
      h('small', {}, s.now ? (s.next ? `until ${when(s.now.to)}, then ${s.next.user || 'nobody'}` : 'for 8 weeks or more') : s.problem || ''))),
    !list.length && ui.empty('No schedules', 'calendar'),
    open.length > 0 && h('a', { href: '/oncall', onclick: link }, ui.badge(`${open.length} paged now`, open.some(p => p.state === 'triggered') ? 'bad' : 'warn'))].filter(Boolean));
  }
}

if (!customElements.get('w-oncall')) customElements.define('w-oncall', OnCallWidget);
