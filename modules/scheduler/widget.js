import { h, addStyle } from '/static/app.js';

addStyle(`
w-scheduler { display: block; height: 100%; overflow: auto; }
w-scheduler ul { list-style: none; margin: 0; padding: 0; display: grid; gap: 0.5rem; }
w-scheduler li { display: grid; gap: 0.1rem; }
w-scheduler code { font-size: 0.82rem; overflow-wrap: anywhere; }
w-scheduler small { opacity: 0.7; }
w-scheduler .met { color: #ffd27a; }
w-scheduler .bad { color: var(--bad, #ff8a7a); }
`);

const ago = t => t && new Date(t).toLocaleString();

export default class extends HTMLElement {
  push(d) {
    const rules = Array.isArray(d?.rules) ? d.rules : [];
    this.replaceChildren(rules.length ? h('ul', {}, rules.map(r => h('li', {},
      h('code', {}, r.rule),
      h('small', { class: r.state === 'met' ? 'met' : '' }, [
        r.state === 'met' ? 'Condition met' : r.state === 'watching' ? 'Watching' : r.next ? 'Next: ' + ago(r.next) : '',
        r.value !== undefined && `value ${typeof r.value === 'object' ? JSON.stringify(r.value) : r.value}`,
      ].filter(Boolean).join(' · ')),
      r.problem && h('small', { class: 'bad' }, r.problem),
      r.last && h('small', { class: r.result?.startsWith('failed') ? 'bad' : '' }, `${ago(r.last)}: ${r.result}`)))) : h('p', {}, 'No rules.'));
  }
}
