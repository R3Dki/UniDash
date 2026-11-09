import { h, addStyle } from '/static/app.js';

addStyle(`
w-power { display: grid; gap: 0.6rem; align-content: start; }
w-power .state { margin: 0; font-size: 1.4rem; font-weight: 600; display: flex; align-items: center; gap: 0.5rem; }
w-power .state::before { content: ""; width: 0.7rem; height: 0.7rem; border-radius: 50%; background: #777; }
w-power .state.on::before { background: #5fd38d; }
w-power .state.off::before { background: #ff8a7a; }
w-power .buttons { display: flex; flex-wrap: wrap; gap: 0.4rem; }
`);

export default class extends HTMLElement {
  connectedCallback() {
    if (!this.firstChild) this.push({});
  }

  push(d) {
    const state = d.online === true ? 'on' : d.online === false ? 'off' : '';
    this.replaceChildren(...[
      h('p', { class: 'state ' + state }, { on: 'On', off: 'Off' }[state] || 'Unknown'),
      this.canControl && h('div', { class: 'buttons' }, (this.manifest.actions || []).filter(a => !a.hidden)
        .map(a => h('button', { onclick: () => this.act(a.name) }, a.label || a.name))),
    ].filter(Boolean));
  }
}
