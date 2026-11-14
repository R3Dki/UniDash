// API tokens (a Settings section): programs like Grafana or a log shipper use the API as a user.
import { h, addStyle, api, attempt, buttons, field } from '/static/app.js';

addStyle(`
.tk-list { display: grid; gap: 0.4rem; }
.tk-row { display: grid; grid-template-columns: 1fr auto auto auto; gap: 0.6rem; align-items: center; padding: 0.4rem 0; border-bottom: 1px solid var(--line); }
.tk-row small { color: var(--muted); }
.tk-new { display: grid; grid-template-columns: 2fr 1fr 1fr 1fr auto; gap: 0.5rem; align-items: end; }
@media (max-width: 700px) { .tk-new { grid-template-columns: 1fr 1fr; } }
`);

const when = s => s ? new Date(s * 1000).toLocaleDateString() : 'never';

export async function tokensSection() {
  const [{ tokens }, users] = await Promise.all([api('/tokens'), api('/users')]);
  const list = h('div', { class: 'tk-list' });
  const shown = h('div');
  const draw = items => list.replaceChildren(...(items.length ? items.map(t => h('div', { class: 'tk-row' },
    h('span', {}, h('b', {}, t.name), ' ', h('small', {}, `as ${t.user}`)),
    h('small', {}, t.scope === 'read' ? 'Read only' : 'Full access'),
    h('small', {}, `Expires ${when(t.expires)}`),
    h('button', { type: 'button', 'aria-label': `Delete token ${t.name}`, onclick: async () => {
      if (!confirm(`Delete the token "${t.name}"? Programs using it stop working.`)) return;
      if (await attempt(() => api('/tokens/' + t.id, { method: 'DELETE' }), 'Token deleted') !== undefined) reload();
    } }, '✕'))) : [h('p', { class: 'hint' }, 'No tokens yet.')]));
  const reload = async () => draw((await api('/tokens')).tokens || []);
  draw(tokens || []);
  const name = h('input', { required: true, placeholder: 'Grafana', maxlength: 100 });
  const user = h('select', {}, users.map(u => h('option', { value: u.name }, u.name)));
  const scope = h('select', {}, h('option', { value: 'read' }, 'Read only'), h('option', { value: 'full' }, 'Full access'));
  const days = h('input', { type: 'number', min: 0, max: 3650, value: 365 });
  return h('section', {}, h('h3', {}, 'Tokens'),
    h('p', { class: 'hint' }, 'For programs that use UniDash\'s API as a user: Grafana reading logs (as a Loki data source), scripts, log shippers. A token sees and does only what its user may; a read-only one changes nothing. Programs send it as "Authorization: Bearer <token>", or as the password of basic auth.'),
    list,
    h('form', {
      class: 'tk-new',
      onsubmit: async e => {
        e.preventDefault();
        const r = await attempt(() => api('/tokens', { method: 'POST', body: { name: name.value, user: user.value, scope: scope.value, days: +days.value } }));
        if (!r) return;
        shown.replaceChildren(h('p', {}, 'Copy the token now: it\'s shown only once.'),
          h('textarea', { class: 'cmd', readOnly: true, rows: 1, value: r.token, onfocus: ev => ev.target.select() }));
        name.value = '';
        reload();
      },
    }, field('Name', name), field('Acts as', user), field('Scope', scope), field('Expires in (days)', days, '0 = never'),
    buttons(h('button', { class: 'primary' }, 'Create'))),
    shown);
}
