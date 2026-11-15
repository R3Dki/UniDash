// How long history is kept (a Settings section), and a chart of one feed's history.
import { h, addStyle, api, attempt, buttons, bytes, field, provLocked, provBadge } from '/static/app.js';

addStyle(`
.hs-row { display: grid; grid-template-columns: 1fr 1fr auto; gap: 0.5rem; align-items: end; }
.hs-rule { display: grid; grid-template-columns: 2fr 1fr 1fr 1fr auto auto; gap: 0.5rem; align-items: end; }
.hs-rule .check { margin-bottom: 0.5rem; white-space: nowrap; }
.hs-box { border: 0; padding: 0; margin: 0; min-width: 0; }
.hs-box:disabled { opacity: 0.55; } /* the server's apply until the organization has its own */
.hs-rec { display: grid; grid-template-columns: 1fr 3fr 1fr auto; gap: 0.5rem; align-items: end; }
.hs-rec .mono { font-family: var(--mono); }
@media (max-width: 700px) { .hs-rec { grid-template-columns: 1fr 1fr; } .hs-rec label:nth-child(2) { grid-column: 1 / -1; } }
.hs-chart { display: grid; gap: 0.4rem; }
.hs-chart .bar { display: flex; gap: 0.4rem; flex-wrap: wrap; }
.hs-chart .bar select { width: auto; flex: 1; }
.hs-chart svg { width: 100%; height: 180px; border: 1px solid var(--line); border-radius: 8px; }
.hs-chart .band { fill: var(--accent); opacity: 0.18; }
.hs-chart .line { fill: none; stroke: var(--accent); stroke-width: 1.5; vector-effect: non-scaling-stroke; }
.hs-chart text { fill: currentColor; font-size: 11px; opacity: 0.7; }
`);

const DAY = 86400;
const days = s => +(s / DAY).toFixed(2);
const num = (v, attrs) => h('input', { type: 'number', min: 0, step: 'any', value: v ?? '', ...attrs });

// historySection is the server's settings for its admins (server), and, with organizations on, the settings of
// the organization they're in (orgName), which its admins may make its own.
export async function historySection(server, orgName) {
  const hint = h('p', { class: 'hint' }, 'Every message of a module with a table is saved as a row of it. After a while the numbers are averaged into fewer points (keeping the lowest and highest), and later averaged again, until they are deleted. Other text is deleted when its time as received is up. Modules that write logs, like the journal, keep their lines in the log store instead, for their own time. The storage limits under Rules can push data out earlier.');
  const parts = [h('h3', {}, 'History'), hint];
  if (server) {
    if (orgName) parts.push(h('h4', {}, 'The server\'s settings'), h('p', { class: 'hint' }, 'For every organization without settings of its own.'));
    const form = historyForm(await api('/history/settings'), body => api('/history/settings', { method: 'PUT', body }));
    form.dataset.setting = 'history'; // a provisioning file may set it (app.js)
    parts.push(form, await objectStorePart());
  }
  if (orgName) {
    const o = await api('/org/history');
    const own = h('input', { type: 'checkbox', checked: o.own, onchange: () => { form.querySelector('.hs-box').disabled = !own.checked; } });
    const form = historyForm(o.settings, body => own.checked ? api('/org/history', { method: 'PUT', body }) : api('/org/history', { method: 'DELETE' }),
      h('label', { class: 'check' }, own, `Settings of its own for ${orgName}`));
    form.querySelector('.hs-box').disabled = !o.own;
    if (provLocked(o)) for (const i of form.elements) i.disabled = true; // the organization is from a provisioning file
    parts.push(h('h4', {}, `Settings for ${orgName}`, ' ', provBadge(o)),
      h('p', { class: 'hint' }, 'Until it has its own, the server\'s apply. Exceptions for a feed name this organization\'s own feeds. Its limits still cap how long log lines are kept.'), form);
  }
  return h('section', {}, ...parts);
}

// historyForm edits history settings (set), saving them with save(settings); lead goes above them.
function historyForm(set, save, lead) {
  const raw = num(days(set.raw), { required: true }), del = num(days(set.delete), { required: true });
  const logs = num(days(set.logs), { required: true });
  const stageBox = h('div'), ruleBox = h('div');
  const stageRow = st => {
    const row = h('div', { class: 'hs-row' },
      field('From this age (days)', num(days(st.after), { required: true, class: 'after' })),
      field('One point every (minutes)', num(+(st.every / 60).toFixed(2), { required: true, min: 0.02, class: 'every' })),
      h('button', { type: 'button', 'aria-label': 'Remove this stage', onclick: () => row.remove() }, '✕'));
    stageBox.append(row);
  };
  const ruleRow = (key, r = {}) => {
    const row = h('div', { class: 'hs-rule' },
      field('Module or feed', h('input', { value: key, required: true, placeholder: 'logs or desk/system', class: 'key' })),
      field('As received (days)', num(r.raw != null ? days(r.raw) : '', { placeholder: 'Default', class: 'raw' })),
      field('Delete after (days)', num(r.delete != null ? days(r.delete) : '', { placeholder: 'Default', class: 'del' })),
      field('Log lines (days)', num(r.logs != null ? days(r.logs) : '', { placeholder: 'Default', class: 'logs' })),
      h('label', { class: 'check' }, h('input', { type: 'checkbox', checked: !!r.off, class: 'off' }), "Don't save"),
      h('button', { type: 'button', 'aria-label': 'Remove this exception', onclick: () => row.remove() }, '✕'));
    ruleBox.append(row);
  };
  (set.stages || []).forEach(stageRow);
  Object.entries(set.rules || {}).sort().forEach(([k, r]) => ruleRow(k, r));
  const val = (row, cls) => row.querySelector('.' + cls).value;
  return h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const opt = v => v === '' ? undefined : Math.round(v * DAY);
      const body = {
        raw: Math.round(raw.value * DAY), delete: Math.round(del.value * DAY), logs: Math.round(logs.value * DAY),
        stages: [...stageBox.children].map(r => ({ after: Math.round(val(r, 'after') * DAY), every: Math.round(val(r, 'every') * 60) }))
          .sort((a, b) => a.after - b.after),
        rules: Object.fromEntries([...ruleBox.children].map(r => [val(r, 'key').trim(),
          { raw: opt(val(r, 'raw')), delete: opt(val(r, 'del')), logs: opt(val(r, 'logs')), off: r.querySelector('.off').checked }])),
      };
      await attempt(() => save(body), 'History settings saved');
    },
  }, lead || '', h('fieldset', { class: 'hs-box' },
    field('Keep as received for (days)', raw),
    h('fieldset', {}, h('legend', {}, 'Then compress'), stageBox,
      h('button', { type: 'button', onclick: () => stageRow({ after: 30 * DAY, every: 3600 }) }, 'Add a stage')),
    field('Delete after (days)', del, '0 keeps it forever.'),
    field('Keep log lines for (days)', logs, 'For modules that write logs. 0 keeps them until the log store is full.'),
    h('fieldset', {}, h('legend', {}, 'Exceptions'),
      h('p', { class: 'hint' }, 'For a module everywhere (logs), or one feed (desk/logs, server/weather). Empty boxes follow the settings above; a feed\'s exception wins over its module\'s.'),
      ruleBox, h('button', { type: 'button', onclick: () => ruleRow('') }, 'Add an exception'))),
    buttons(h('button', { class: 'primary' }, 'Save history settings')));
}

// Object storage: older log chunks in an S3-compatible bucket, read back through a cache on disk.
async function objectStorePart() {
  const o = await api('/logs/objectstore');
  const GB = 1 << 30;
  const text = (v, attrs) => h('input', { value: v ?? '', ...attrs });
  const on = h('input', { type: 'checkbox', checked: o.enabled }), pathStyle = h('input', { type: 'checkbox', checked: o.pathStyle });
  const endpoint = text(o.endpoint, { placeholder: 'https://s3.eu-west-1.amazonaws.com' }), region = text(o.region, { placeholder: 'us-east-1' });
  const bucket = text(o.bucket), prefix = text(o.prefix, { placeholder: 'unidash/' });
  const kept = o.hasKeys ? 'Saved; leave empty to keep it' : '';
  const access = text('', { placeholder: kept, autocomplete: 'off' }), secret = text('', { type: 'password', placeholder: kept, autocomplete: 'new-password' });
  const sse = h('select', {}, [['', 'None'], ['AES256', 'AES256: keys kept by the bucket'], ['aws:kms', 'aws:kms: the default KMS key']]
    .map(([v, t]) => h('option', { value: v, selected: v === (o.encryption || '') }, t)));
  const after = num(days(o.after), { min: 0.042, required: true }), cache = num(+(o.cache / GB).toFixed(3), { required: true });
  const body = () => ({ enabled: on.checked, endpoint: endpoint.value.trim(), region: region.value.trim(), bucket: bucket.value.trim(),
    prefix: prefix.value.trim(), pathStyle: pathStyle.checked, accessKey: access.value.trim(), secretKey: secret.value,
    encryption: sse.value, after: Math.round(after.value * DAY), cache: Math.round(cache.value * GB) });
  const st = o.status;
  return h('form', {
    'data-setting': 'objectStore', // a provisioning file may set it (app.js)
    onsubmit: async e => {
      e.preventDefault();
      await attempt(() => api('/logs/objectstore', { method: 'PUT', body: body() }), 'Object storage settings saved');
    },
  }, h('fieldset', {}, h('legend', {}, 'Object storage'),
    h('p', { class: 'hint' }, 'Moves older log chunks to an S3-compatible bucket: AWS S3, MinIO, Ceph, Cloudflare R2, Backblaze B2, or Google Cloud Storage through its S3 API. Their labels stay on this disk, and their lines are read back through a cache here. A chunk stays here until the bucket confirms it has it.'),
    st && h('p', { class: 'hint' }, `In the bucket: ${st.moved} chunks (${bytes(st.movedBytes)} of lines). Waiting to move: ${st.waiting}. To delete: ${st.deleting}. Cache: ${bytes(st.cacheBytes)}.${st.error ? ' Last error: ' + st.error : ''}`),
    h('label', { class: 'check' }, on, 'Move older chunks to the bucket'),
    field('Endpoint', endpoint, 'Like https://s3.eu-west-1.amazonaws.com, https://<account>.r2.cloudflarestorage.com or http://nas:9000.'),
    field('Region', region, 'Empty means us-east-1. R2 uses auto, Garage uses garage.'),
    field('Bucket', bucket),
    field('Prefix', prefix, 'Folders the keys start with, ending in /. Empty uses the whole bucket.'),
    h('label', { class: 'check' }, pathStyle, 'Path-style addresses (endpoint/bucket), as Garage, MinIO and Ceph usually want; always used for an IP address'),
    field('Access key', access),
    field('Secret key', secret, 'Never shown again. A new endpoint needs both keys again.'),
    field('Server-side encryption', sse),
    field('Move chunks older than (days)', after, 'At least an hour (0.042 days).'),
    field('Cache on this disk (GB)', cache, 'For chunks read back from the bucket; the least recently used go first. 0 means no cache.'),
    buttons(h('button', {
      type: 'button',
      onclick: () => attempt(() => api('/logs/objectstore/test', { method: 'POST', body: body() }), 'Connected: UniDash can write, read, list and delete in the bucket'),
    }, 'Test connection'), h('button', { class: 'primary' }, 'Save object storage'))));
}

const RANGES = [['1 hour', 3600], ['1 day', DAY], ['1 week', 7 * DAY], ['1 month', 30 * DAY], ['1 year', 365 * DAY]];

// chart shows one number of a feed over time: the average as a line, the lowest and highest as a band.
export function chart(feed) {
  const fieldSel = h('select', { 'aria-label': 'Value', onchange: () => draw() });
  const range = h('select', { 'aria-label': 'Time span', onchange: () => load() },
    RANGES.map(([t, s], i) => h('option', { value: s, selected: i === 1 }, t)));
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 600 180');
  svg.setAttribute('preserveAspectRatio', 'none');
  svg.setAttribute('role', 'img');
  const box = h('div', { class: 'hs-chart' }, h('h4', {}, 'History'), h('div', { class: 'bar' }, fieldSel, range), svg);
  let data = { fields: [], points: [] };
  const el = (tag, attrs, text) => {
    const e = document.createElementNS('http://www.w3.org/2000/svg', tag);
    for (const [k, v] of Object.entries(attrs)) e.setAttribute(k, v);
    if (text != null) e.textContent = text;
    return e;
  };
  const draw = () => {
    const f = fieldSel.value, to = data.to, from = data.from;
    const pts = data.points.filter(p => p.v[f]).map(p => ({ t: p.t, v: p.v[f] }));
    svg.replaceChildren();
    if (!pts.length) {
      svg.append(el('text', { x: 300, y: 95, 'text-anchor': 'middle' }, f ? 'No history for this value yet' : 'No numbers in this feed yet'));
      svg.setAttribute('aria-label', 'No history');
      return;
    }
    let lo = Math.min(...pts.map(p => p.v[1])), hi = Math.max(...pts.map(p => p.v[2]));
    if (lo === hi) { lo -= 1; hi += 1; }
    const x = t => 40 + (t - from) / (to - from) * 555, y = v => 165 - (v - lo) / (hi - lo) * 150;
    const band = pts.map(p => `${x(p.t)},${y(p.v[2])}`).concat(pts.slice().reverse().map(p => `${x(p.t)},${y(p.v[1])}`)).join(' ');
    svg.append(el('polygon', { class: 'band', points: band }),
      el('polyline', { class: 'line', points: pts.map(p => `${x(p.t)},${y(p.v[0])}`).join(' ') }),
      el('text', { x: 2, y: 14 }, +hi.toFixed(2)), el('text', { x: 2, y: 168 }, +lo.toFixed(2)),
      el('text', { x: 40, y: 178 }, new Date(from * 1000).toLocaleString()),
      el('text', { x: 595, y: 178, 'text-anchor': 'end' }, new Date(to * 1000).toLocaleString()));
    const last = pts[pts.length - 1].v;
    svg.setAttribute('aria-label', `${f} from ${+lo.toFixed(2)} to ${+hi.toFixed(2)}, last ${+last[0].toFixed(2)}`);
  };
  const load = async () => {
    const to = Math.floor(Date.now() / 1000), from = to - +range.value;
    const r = await attempt(() => api(`/history?feed=${encodeURIComponent(feed)}&from=${from}&to=${to}&points=300`));
    if (!r) return;
    data = { ...r, from, to };
    const keep = fieldSel.value;
    fieldSel.replaceChildren(...(r.fields || []).map(f => h('option', { value: f, selected: f === keep }, f)));
    draw();
  };
  load();
  return box;
}

// Recording rules (a Settings section): metric queries saved every so often as the feed
// server/recorded, so long charts and alerts read a few points instead of every line again.
export async function recordingSection() {
  const { rules } = await api('/recording');
  const box = h('div');
  const row = (r = { name: '', query: '', every: 60 }) => {
    const ro = provLocked(r); // from a provisioning file: sent back as it is
    const el = h('div', { class: 'hs-rec' },
      field('Name', h('input', { value: r.name, required: true, pattern: '[a-zA-Z_][a-zA-Z0-9_:\\-]{0,63}', class: 'name', placeholder: 'errors', disabled: ro })),
      field('Query', h('input', { value: r.query, required: true, class: 'query mono', placeholder: 'sum by (unit) (rate({module="logs"} | level="error" [5m]))', disabled: ro })),
      field('Every (seconds)', num(r.every, { required: true, min: 15, max: 86400, class: 'every', disabled: ro })),
      h('button', { type: 'button', 'aria-label': 'Remove this rule', onclick: () => el.remove(), disabled: ro }, '✕'), provBadge(r));
    box.append(el);
  };
  (rules || []).forEach(row);
  return h('section', {}, h('h3', {}, 'Recording rules'),
    h('p', { class: 'hint' }, 'Metric queries the server runs every so often, saving each series\' value in the feed server/recorded (labeled rule, with the series\' labels, and the value as the field value). Charts and alerts over weeks then read a few points: last_over_time({feed="server/recorded", rule="errors"} | unwrap value [5m]) by (unit). Recorded lines are kept like other log lines; give the recorded module a longer time under History → Exceptions to chart further back.'),
    h('form', {
      onsubmit: async e => {
        e.preventDefault();
        const val = (r, c) => r.querySelector('.' + c).value;
        const body = { rules: [...box.children].map(r => ({ name: val(r, 'name').trim(), query: val(r, 'query'), every: Math.round(+val(r, 'every')) })) };
        await attempt(() => api('/recording', { method: 'PUT', body }), 'Recording rules saved');
      },
    }, box, h('button', { type: 'button', onclick: () => row() }, 'Add a rule'),
    buttons(h('button', { class: 'primary' }, 'Save recording rules'))));
}
