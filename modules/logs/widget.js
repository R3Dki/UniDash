import { h, addStyle } from '/static/app.js';

addStyle(`
w-logs { display: flex; flex-direction: column; height: 100%; gap: 0.4rem; }
w-logs .bar { display: flex; gap: 0.4rem; }
w-logs input, w-logs select { padding: 0.2rem 0.5rem; font-size: 0.85rem; min-width: 0; }
w-logs input { flex: 1; }
w-logs select[hidden] { display: none; }
w-logs ol { flex: 1; overflow: auto; margin: 0; padding: 0; list-style: none; font: 0.78rem/1.35 ui-monospace, monospace; }
w-logs li { white-space: pre-wrap; overflow-wrap: anywhere; }
w-logs time { opacity: 0.5; margin-right: 0.5em; }
w-logs b { color: var(--accent); font-weight: 500; margin-right: 0.5em; }
w-logs .src { opacity: 0.7; }
w-logs .p0, w-logs .p1, w-logs .p2, w-logs .p3 { color: #ff8a7a; }
w-logs .p4 { color: #ffd27a; }
w-logs .p7 { opacity: 0.6; }
`);

const MAX = 500;

export default class extends HTMLElement {
  connectedCallback() {
    if (this.list) return;
    this.lines = [];
    this.seen = new Set(); // journal cursors, so a reconnect doesn't repeat lines
    this.filter = h('input', { type: 'search', placeholder: 'Filter', 'aria-label': 'Filter log lines', oninput: () => this.draw() });
    this.host = h('select', { 'aria-label': 'Only this machine', hidden: true, onchange: () => this.draw() });
    this.src = h('select', { 'aria-label': 'Only this service', onchange: () => this.draw() });
    this.list = h('ol', {});
    this.append(h('div', { class: 'bar' }, this.filter, this.host, this.src), this.list);
  }

  push(d, feed) {
    this.connectedCallback();
    const cursor = d.__CURSOR && feed + d.__CURSOR;
    if (cursor) {
      if (this.seen.has(cursor)) return;
      this.seen.add(cursor);
    }
    let msg = d && typeof d === 'object' ? d.MESSAGE ?? JSON.stringify(d) : d;
    if (Array.isArray(msg)) msg = new TextDecoder().decode(new Uint8Array(msg)); // journald sends non-UTF-8 text as bytes
    this.lines.push({
      cursor,
      host: this.feed.startsWith('*/') ? feed.split('/')[0] : '',
      time: d.__REALTIME_TIMESTAMP ? new Date(d.__REALTIME_TIMESTAMP / 1000) : new Date(),
      pri: d.PRIORITY ?? 6,
      src: d.SYSLOG_IDENTIFIER || d._SYSTEMD_UNIT || '',
      msg: String(msg),
    });
    if (this.lines.length > MAX) {
      for (const l of this.lines.splice(0, this.lines.length - MAX)) this.seen.delete(l.cursor);
    }
    if (!this.pending) {
      this.pending = true;
      requestAnimationFrame(() => { this.pending = false; this.draw(); });
    }
  }

  // options keeps a select's choices to the values seen, with "all" first, keeping the current choice.
  options(sel, all, values) {
    const want = [...new Set(values.filter(Boolean))].sort();
    const have = [...sel.options].slice(1).map(o => o.value);
    if (want.join('\n') === have.join('\n')) return;
    const v = sel.value;
    sel.replaceChildren(h('option', { value: '' }, all), ...want.map(x => h('option', { value: x, selected: x === v }, x)));
  }

  draw() {
    this.options(this.src, 'All services', this.lines.map(l => l.src));
    this.options(this.host, 'All machines', this.lines.map(l => l.host));
    this.host.hidden = !this.feed.startsWith('*/');
    const q = this.filter.value.toLowerCase(), host = this.host.value, src = this.src.value;
    const atBottom = this.list.scrollHeight - this.list.scrollTop - this.list.clientHeight < 40;
    this.list.replaceChildren(...this.lines
      .filter(l => (!host || l.host === host) && (!src || l.src === src) && (!q || `${l.host} ${l.src} ${l.msg}`.toLowerCase().includes(q)))
      .map(l => h('li', { class: 'p' + l.pri },
        h('time', {}, l.time.toLocaleTimeString()), l.host && h('b', {}, l.host), l.src && h('span', { class: 'src' }, l.src + ': '), l.msg)));
    if (atBottom) this.list.scrollTop = this.list.scrollHeight;
  }
}
