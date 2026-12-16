// The fleet page (/fleet, fleet.go): agents with their version, modules and local policy, roll-outs of a module or
// of the agent's own version in stages with each agent's state, and starting one. app.js imports this file when needed.
import * as ui from './ui.js';
import { h, addStyle } from './ui.js';
import { api, attempt, modal, buttons, cancel, field, provLocked } from '/static/app.js';

addStyle(`
.fl { display: grid; grid-template-columns: minmax(0, 1fr); gap: 12px; padding: 8px 24px 96px; }
.fl-card { display: grid; gap: 10px; min-width: 0; padding: 14px; background: var(--card); border: 1px solid var(--line); border-radius: var(--radius);
  backdrop-filter: blur(var(--blur)); -webkit-backdrop-filter: blur(var(--blur)); }
.fl-card > header { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: 8px; }
.fl-card h2 { font-size: 15px; }
.fl small, .fl .muted { color: var(--muted); font-size: 12px; }
.fl-roll { display: grid; gap: 6px; padding: 10px 0; border-top: 1px solid var(--line); }
.fl-roll:first-of-type { border-top: 0; }
.fl-tags { width: 12ch; }
@media (max-width: 700px) { .fl { padding: 4px 12px 96px; } }
`);

const STATE = { running: 'warn', paused: 'neutral', done: 'good', failed: 'bad', 'rolling back': 'warn', 'rolled back': 'neutral' };
const AGENT = { waiting: 'neutral', sent: 'warn', installed: 'good', removed: 'good', refused: 'bad', failed: 'bad', reverting: 'warn', 'rolled back': 'neutral', 'rollback failed': 'bad' };

const card = (title, tools, ...kids) => h('section', { class: 'fl-card' }, h('header', {}, h('h2', {}, title), tools && ui.row(tools)), ...kids);

// sync makes parent's children els, touching only those out of place, so unchanged ones (a button being clicked, an
// input being typed in) stay as they are.
const sync = (parent, els) => {
  els.forEach((el, i) => parent.children[i] !== el && parent.insertBefore(el, parent.children[i] || null));
  while (parent.children.length > els.length) parent.lastElementChild.remove();
};

export async function fleetPage(main) {
  const page = h('div', { class: 'fl' });
  main.replaceChildren(page);
  let data;
  const load = async () => {
    data = await api('/fleet');
    draw();
  };
  // part returns the element made for key from data last time if data is the same, else a new one.
  const parts = new Map();
  const part = (key, data, make) => {
    const json = JSON.stringify(data), old = parts.get(key);
    if (old?.json === json) return old.el;
    const el = make();
    parts.set(key, { json, el });
    return el;
  };
  const op = async (ro, what) => await attempt(() => api(`/fleet/rollouts/${ro.id}/${what}`, { method: 'POST' })) !== undefined && load();
  const policyText = p => !p ? '—' : !p.file ? 'no policy: every module runs' : p.error ? 'policy can\'t be read'
    : [p.enforce ? 'enforced' : 'off', p.trust?.length ? 'trusts ' + p.trust.join(', ') : 'trusts no publisher', 'updates ' + (p.updates || 'off')].join(' · ');
  const tags = a => {
    const el = h('input', { class: 'fl-tags', value: (a.tags || []).join(' '), disabled: provLocked(a), 'aria-label': `Tags of ${a.name}`, placeholder: 'web lab' });
    el.onchange = () => attempt(() => api(`/fleet/agents/${a.name}/tags`, { method: 'PUT', body: { tags: el.value.split(/[\s,]+/).filter(Boolean) } }), 'Saved').then(load);
    return el;
  };
  // an agent roll-out's binaries carry their signature only when it holds (selfupdate.go releaseSig)
  const sigBadge = ro => {
    const by = [...new Set(Object.values(ro.binaries || {}).map(b => b.sig?.publisher || ''))];
    return by.length === 1 && by[0] ? ui.badge('signed · ' + by[0], 'good') : ui.badge(by.some(Boolean) ? 'partly signed' : 'unsigned', 'warn');
  };
  const rollout = ro => h('div', { class: 'fl-roll' },
    ui.row(h('b', {}, ro.kind === 'agent' ? `Agent ${ro.version}` : ro.kind === 'uninstall' ? `Remove ${ro.module}` : `${ro.module} ${ro.version}`), h('small', {}, '→ ' + ro.target),
      ui.badge(ro.state, STATE[ro.state]), ro.kind === 'agent' && sigBadge(ro),
      ro.state === 'running' && ro.stage < 2 && h('small', {}, `first stage: ${ro.first} of ${ro.agents.length}`),
      h('small', {}, `started ${new Date(ro.started * 1000).toLocaleString()}${ro.by ? ' by ' + ro.by : ''}`),
      ro.state === 'running' && ui.button('Pause', () => op(ro, 'pause'), { small: true }),
      ro.state === 'paused' && ui.button('Resume', () => op(ro, 'resume'), { small: true }),
      ro.kind !== 'uninstall' && ['running', 'paused', 'done', 'failed'].includes(ro.state) && ui.button('Roll back', () => op(ro, 'rollback'),
        { small: true, kind: 'danger', confirm: ro.kind === 'agent' ? 'Roll back? Agents it reached go back to the binary they kept, and it stops going out.' : `Roll ${ro.module} back on these agents, to the copy they had before?` }),
      !['running', 'rolling back'].includes(ro.state) && ui.button('Remove', async () => await attempt(() => api('/fleet/rollouts/' + ro.id, { method: 'DELETE' })) !== undefined && load(), { small: true })),
    ro.note && h('p', { class: 'warn' }, ro.note),
    ui.table([{ key: 'agent', label: 'Agent' }, { key: 'state', label: 'State', type: 'badge', tones: AGENT }, { key: 'error', label: 'Why' }],
      ro.agents.map((n, i) => {
        const st = ro.status?.[n] || {};
        return { agent: n + (st.from ? ` (from ${st.from})` : '') + (ro.stage < 2 && i >= ro.first ? ' (next stage)' : ''), state: st.state || 'waiting', error: st.error || '' };
      })));
  const agentRow = a => {
    const i = a.info || {};
    const mods = Array.isArray(i.modules) ? i.modules.filter(m => m?.id && m.id !== 'agent') : [];
    return { name: a.name, online: a.online, version: i.version || '', arch: i.arch || '', tags: a.tags || [], provisioned: a.provisioned, editable: a.editable,
      modules: mods.map(m => `${m.id} ${m.version || ''}${m.status === 'blocked' || m.status === 'crashed' ? ' (' + m.status + ')' : ''}`).join(', ') || '—',
      policy: policyText(i.policy) };
  };
  const draw = () => {
    const { agents, rollouts, release, modules } = data;
    const rows = agents.map(agentRow); // only what's shown: uptimes and traffic don't redraw the table
    sync(page, [
      part('rollouts', { release, n: modules.length }, () => card('Roll-outs', [ui.button('Roll out a module', () => rolloutDialog('module'), { small: true, kind: 'primary', disabled: !modules.length }),
        ui.button(release.version ? `Roll out agent ${release.version}` : 'Roll out the agent', () => rolloutDialog('agent'), { small: true, disabled: !release.version }),
        ui.button('Remove a module from agents', () => rolloutDialog('uninstall'), { small: true })],
      h('p', { class: 'hint' }, 'A roll-out reaches the first stage\'s agents, then the rest once those come back healthy; any agent refusing or failing pauses it. Each agent checks what it gets against its own local policy: a module needs a publisher it trusts or root\'s approval, and the agent itself updates only if its policy says "updates": "signed" (and a release key it trusts signed the version) or "server". ',
        release.version ? `The server has agent ${release.version} for ${release.arches.join(', ')}, ` + (release.unsigned?.length
          ? `${release.signers?.length ? 'not signed for ' + release.unsigned.join(', ') : 'unsigned'}: agents whose policy says "updates": "signed" won't take it.`
          : `signed by ${release.signers.join(', ')}.`) : `No agent binaries on the server: ${release.error || 'install.sh puts them there'}.`),
      h('div', { class: 'fl-rolls' }))),
      part('agents', rows, () => card('Agents', null, ui.table([
        { key: 'name', label: 'Agent', format: (v, a) => [h('i', { class: 'dot' + (a.online ? ' on' : '') }), v] },
        { key: 'version', label: 'Version' }, { key: 'arch', label: 'Platform' },
        { key: 'modules', label: 'Modules', format: v => h('small', {}, v) },
        { key: 'policy', label: 'Local policy', format: v => h('small', {}, v) },
        { key: 'tags', label: 'Tags', format: (_, a) => tags(a) }],
      rows, { empty: 'No agents yet. Add one under Server settings → Agents.', sort: true }))),
      part('modules', modules, () => card('Modules on the server', null, h('p', { class: 'hint' }, 'What can be rolled out to agents: installed from a catalog under Server settings → Modules, or by root on the server.'),
        ui.table([{ key: 'id', label: 'Module' }, { key: 'version', label: 'Version' },
          { key: 'signature', label: 'Signature', format: (v, m) => ui.badge(v + (m.signer ? ' · ' + m.signer : ''), { valid: 'good', unsigned: 'warn', invalid: 'bad' }[v]) }],
        modules, { empty: 'None that run on agents.' })))]);
    sync(page.querySelector('.fl-rolls'), rollouts.length ? rollouts.map(ro => part('ro:' + ro.id, ro, () => rollout(ro)))
      : [part('none', null, () => h('p', { class: 'hint' }, 'No roll-outs yet.'))]);
  };
  function rolloutDialog(kind) {
    // to remove: whatever the agents run, also modules the server no longer has
    const running = [...new Set(data.agents.flatMap(a => Array.isArray(a.info?.modules) ? a.info.modules.map(m => m?.id) : []))].filter(id => id && id !== 'agent').sort();
    const mod = h('select', {}, kind === 'uninstall' ? running.map(id => h('option', { value: id }, id))
      : data.modules.map(m => h('option', { value: m.id }, `${m.name} ${m.version}`)));
    const allTags = [...new Set(data.agents.flatMap(a => a.tags || []))].sort();
    const who = h('select', { onchange: () => { tag.hidden = who.value !== 'tag'; picks.hidden = who.value !== 'pick'; } },
      h('option', { value: 'all' }, 'All agents'), allTags.length > 0 && h('option', { value: 'tag' }, 'Agents with a tag'), h('option', { value: 'pick' }, 'Chosen agents'));
    const tag = h('select', { hidden: true }, allTags.map(t => h('option', { value: t }, t)));
    const boxes = data.agents.map(a => h('label', { class: 'check' }, h('input', { type: 'checkbox', value: a.name }), a.name));
    const picks = h('div', { class: 'picks', hidden: true }, boxes);
    const first = h('input', { type: 'number', min: 0, step: 1, value: 1 });
    const unit = h('select', {}, h('option', { value: 'first' }, 'agents'), h('option', { value: 'percent' }, '% of them'));
    const d = modal(kind === 'agent' ? `Roll out agent ${data.release.version}` : kind === 'uninstall' ? 'Remove a module from agents' : 'Roll out a module', h('form', {
      onsubmit: async e => {
        e.preventDefault();
        const body = { kind, module: kind === 'agent' ? '' : mod.value, [unit.value]: +first.value };
        if (who.value === 'all') body.all = true;
        else if (who.value === 'tag') body.tag = tag.value;
        else body.agents = boxes.filter(b => b.firstChild.checked).map(b => b.firstChild.value);
        if (await attempt(() => api('/fleet/rollouts', { method: 'POST', body }), 'Roll-out started') === undefined) return;
        d.close();
        load();
      },
    }, kind === 'module' && field('Module', mod, 'The server\'s copy, at its version.'),
    kind === 'uninstall' && field('Module', mod, 'Each agent removes the copy the fleet installed and restarts without it; one root installed there stays (the agent refuses). It can\'t be rolled back.'),
    field('To', who), tag, picks,
    field('First stage', ui.row(first, unit), 'These go first; the rest follow once they come back healthy. 0 sends it to all at once.'),
    buttons(cancel(() => d), h('button', { class: 'primary' }, 'Start'))));
  }
  await load();
  const timer = setInterval(() => page.isConnected ? load().catch(() => {}) : clearInterval(timer), 5000);
}
