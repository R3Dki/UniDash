// Server settings → Modules (catalog.go): git catalogs of modules, their modules with signatures, and installing one
// on the server, from where the fleet page (fleet.js) rolls it out to agents. app.js imports this file when needed.
import * as ui from './ui.js';
import { h, addStyle } from './ui.js';
import { api, attempt, buttons, field, provBadge, provLocked, toast } from '/static/app.js';

addStyle(`
.cat-head { display: flex; flex-wrap: wrap; align-items: center; gap: 6px 10px; }
.cat-head .grow { flex: 1; min-width: 14ch; overflow-wrap: anywhere; }
.cat-head small, .cat-mod small { color: var(--muted); }
.cat-mod { display: grid; grid-template-columns: minmax(0, 1fr) auto; gap: 4px 10px; align-items: center; padding: 8px 0; border-top: 1px solid var(--line); }
.cat-mod p { margin: 0; }
.cat-new { display: grid; grid-template-columns: 1fr 2fr 1fr; gap: 0.5rem; align-items: start; }
@media (max-width: 700px) { .cat-new { grid-template-columns: 1fr; } }
`);

const SIG = { valid: 'good', unsigned: 'warn', 'wrong key': 'bad', invalid: 'bad' };
// signatures that don't hold: installing such a module takes an explicit "anyway"
const BROKEN = { 'wrong key': 'it\'s signed with another key than the catalog\'s', invalid: 'its files changed since it was signed' };
const short = k => k ? k.slice(0, 12) + '…' : '';

export async function catalogSection(fill) {
  const { git, catalogs } = await api('/catalogs');
  const prov = (await api('/provisioning').catch(() => ({}))).settings?.catalogs;
  const locked = provLocked(prov);
  const save = async list => await attempt(() => api('/catalogs', { method: 'PUT', body: list }), 'Saved') !== undefined && fill();
  const plain = c => ({ name: c.name, url: c.url, branch: c.branch, key: c.key });
  const search = h('input', { type: 'search', placeholder: 'Search modules', 'aria-label': 'Search modules', oninput: () => draw() });
  const box = h('div');
  const install = async (c, m) => {
    const what = m.installed ? `Update ${m.name} from ${m.installed} to ${m.version}` : `Install ${m.name} ${m.version}`;
    const runsHere = !m.runs?.length || m.runs.includes('server');
    const anyway = !!BROKEN[m.signature];
    const warn = anyway ? `Its signature doesn't hold: ${m.sigError || BROKEN[m.signature]}, so its files may not be what the publisher made. Install it anyway only if you know why; the audit log records that you did.\n\n`
      : m.signature === 'unsigned' ? 'It\'s unsigned: nobody vouches for its files.\n\n' : '';
    const can = `It can: ${(m.capabilities || []).join(', ')}.${m.widget ? ' Its widget.js (high risk) runs in the browser of everyone who views it, with their permissions, whatever it says it can do.' : ''}${m.elementsJS ? ' Its elements.js (high risk) does too.' : ''}\n\n`;
    if (!confirm(`${warn}${can}${what} on the server${anyway ? ' anyway' : ''}?${runsHere ? ' Its sources restart with it.' : ''} Agents get it only through a roll-out on the fleet page, and only if their own policy allows it.`)) return;
    const r = await attempt(() => api(`/catalogs/${c.name}/modules/${m.id}/install${anyway ? '?anyway=1' : ''}`, { method: 'POST' }), 'Installed');
    if (r?.restarting) {
      toast(`The server restarts to load it: ${r.why}`);
      setTimeout(() => location.reload(), 5000);
    } else if (r) {
      if (r.why) toast(`Installed, but it isn't loaded until the server restarts: ${r.why}`, true);
      fill();
    }
  };
  // uninstall asks the server, and if it says what still uses the module (409), whether to remove those too
  const uninstall = async m => {
    if (!confirm(`Uninstall ${m.name} ${m.installed} from the server? A copy root installed on this machine stays.`)) return;
    let r;
    try {
      r = await api(`/modules/${m.id}`, { method: 'DELETE' });
    } catch (e) {
      if (e.status !== 409 || !/remove=1/.test(e.message)) return toast(e.message, true);
      if (!confirm(`${e.message.replace(/ Uninstall it with remove=1.*/, '')}.\n\nRemove those sources too, and uninstall ${m.name} from those agents?`)) return;
      r = await attempt(() => api(`/modules/${m.id}?remove=1`, { method: 'DELETE' }));
      if (!r) return;
    }
    toast(r.rollout ? 'Uninstalled; a roll-out on the fleet page takes it off the agents' : r.rootCopy ? 'Uninstalled; root\'s copy runs again' : 'Uninstalled');
    if (r.restarting) {
      toast(`The server restarts: ${r.why}`);
      setTimeout(() => location.reload(), 5000);
    } else fill();
  };
  const draw = () => {
    const q = search.value.trim().toLowerCase();
    box.replaceChildren(...catalogs.map(c => {
      const mods = c.modules.filter(m => !q || [m.id, m.name, m.description].some(s => s?.toLowerCase().includes(q)));
      return h('section', { class: 'sec' },
        h('div', { class: 'cat-head' },
          h('span', { class: 'grow' }, h('b', {}, c.name), ' ', h('small', {}, c.url, c.branch ? ` (${c.branch})` : '')),
          ui.button('Pull now', async () => await attempt(() => api(`/catalogs/${c.name}/pull`, { method: 'POST' }), 'Pulled') !== undefined && fill(), { small: true, disabled: !git }),
          ui.button('Remove', () => confirm(`Remove the catalog ${c.name}? Modules installed from it stay.`) && save(catalogs.filter(x => x !== c).map(plain)), { small: true, disabled: locked })),
        h('p', { class: 'hint' }, [c.publisher && `Publisher ${c.publisher}`, c.catalogKey && `key ${short(c.catalogKey)}`,
          c.key ? `pinned to ${short(c.key)}` : c.catalogKey && 'not pinned: signatures are checked against its own catalog.json',
          c.pulled ? `pulled ${new Date(c.pulled * 1000).toLocaleString()}` : 'not pulled yet', c.commit && c.commit.slice(0, 8)].filter(Boolean).join(' · ')),
        c.error && h('p', { class: 'warn' }, c.error),
        mods.map(m => h('div', { class: 'cat-mod' },
          h('div', {}, h('p', {}, h('b', {}, m.name), ' ', h('small', {}, m.id, ' ', m.version),
            ui.badge(m.signature + (m.signer ? ` · ${m.signer}` : ''), SIG[m.signature]),
            m.trusted && ui.badge('trusted here', 'good'),
            m.installed && ui.badge(m.update ? `${m.installed} installed: update` : `${m.installed} installed`, m.update ? 'warn' : 'neutral')),
          m.description && h('small', {}, m.description),
          m.sigError && h('p', { class: 'warn' }, m.sigError),
          m.blocked && h('p', { class: 'warn' }, "Won't run on this server: " + m.blocked),
          m.sync && h('p', { class: 'warn' }, 'Installed on another instance, not yet on this one: ' + m.sync)),
          ui.row(ui.button((m.installed ? (m.update ? 'Update' : 'Reinstall') : 'Install') + (BROKEN[m.signature] ? ' anyway…' : ''), () => install(c, m),
            { small: true, kind: BROKEN[m.signature] ? 'danger' : m.update || !m.installed ? 'primary' : undefined }),
          m.removable && ui.button('Uninstall…', () => uninstall(m), { small: true, kind: 'danger' })))),
        !mods.length && h('p', { class: 'hint' }, c.modules.length ? 'No module matches.' : 'No modules yet.'));
    }));
  };
  draw();
  const name = h('input', { required: true, pattern: '[a-z0-9][a-z0-9\\-]*', maxlength: 64, placeholder: 'community' });
  const url = h('input', { required: true, placeholder: 'https://git.example.com/me/UniDash-Modules.git' });
  const branch = h('input', { placeholder: 'main' });
  const key = h('input', { placeholder: 'The publisher\'s public key, to pin it (optional)' });
  return h('section', {}, h('h3', {}, 'Modules'), provBadge(prov),
    h('p', { class: 'hint' }, 'Catalogs are git repositories of modules. The server fetches them every hour. Installing puts a module on this server; whether it runs here is still this machine\'s local policy\'s call, and agents get it through a roll-out on the ', h('a', { href: '/fleet' }, 'fleet page'), '. A signature says who published a module; machines trust publishers in their own policy.'),
    !git && h('p', { class: 'warn' }, 'git isn\'t installed on the server, so catalogs can\'t be fetched. Install git (for example apt install git) and pull again.'),
    catalogs.some(c => c.modules.length) && search, box,
    h('form', {
      class: 'cat-new',
      onsubmit: e => {
        e.preventDefault();
        save([...catalogs.map(plain), { name: name.value, url: url.value.trim(), branch: branch.value.trim(), key: key.value.trim() }]);
      },
    }, field('Name', name), field('Git URL', url), field('Branch', branch, 'Empty: the default branch'),
    h('div', { style: 'grid-column: 1 / -1' }, field('Publisher key', key, 'From the publisher\'s catalog.json. Pinned, modules signed by another key show as the wrong key.')),
    buttons(h('button', { class: 'primary', disabled: locked }, 'Add catalog'))));
}
