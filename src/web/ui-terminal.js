// ui-terminal.js: a terminal in the page, typing into a module's terminal action on its feed (terminal.go): its
// screen from term-screen.js, drawn as rows of text. ui.js passes it on, and this file imports ui.js back, so it only
// uses those imports inside functions, never while it loads.
import { h, addStyle, expand, toast } from './ui.js';
import { Screen, key } from './term-screen.js';

let styled = false;
const ANSI = ['#000000', '#cd3131', '#0dbc79', '#e5e510', '#2472c8', '#bc3fbc', '#11a8cd', '#e5e5e5',
  '#666666', '#f14c4c', '#23d18b', '#f5f543', '#3b8eea', '#d670d6', '#29b8db', '#ffffff'];
const color = c => typeof c === 'string' ? c : c < 16 ? ANSI[c] : c >= 232 ? `rgb(${(c - 232) * 10 + 8},${(c - 232) * 10 + 8},${(c - 232) * 10 + 8})`
  : `rgb(${[36, 6, 1].map(d => { const v = Math.floor((c - 16) / d) % 6; return v ? v * 40 + 55 : 0; }).join(',')})`;
const esc = s => s.replace(/[&<>]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;' })[c]);

// terminal opens a terminal on a feed's terminal action (args as ARG_<KEY>), for a viewer who may press it. It's an
// element that fills its box; it connects once it's laid out, follows its box's size, and ends when it's taken out
// of the page or close() is called. onexit(why) says it ended.
export function terminal(feed, action, args = {}, { onexit } = {}) {
  if (!styled) {
    styled = true;
    addStyle(`.ui-term { position: relative; height: 100%; min-height: 120px; background: #101010; color: #e5e5e5; border-radius: var(--radius-control);
        overflow: hidden; padding: 6px 8px; box-sizing: border-box; font: 13px/1.25 var(--mono); cursor: text; }
      .ui-term:focus-within { outline: 2px solid var(--accent); outline-offset: -2px; }
      .ui-term .rows { white-space: pre; user-select: text; -webkit-user-select: text; }
      .ui-term .rows > div { height: 1.25em; }
      .ui-term .cur { outline: 1px solid #e5e5e5; }
      .ui-term:focus-within .cur { background: #e5e5e5; color: #101010; outline: 0; }
      .ui-term textarea { position: absolute; left: 0; top: 0; width: 1px; height: 1px; opacity: 0; resize: none; border: 0; padding: 0; }
      .ui-term .note { position: absolute; right: 8px; bottom: 6px; font: 12px var(--font); color: #aaa; }`);
  }
  const rows = h('div', { class: 'rows', 'aria-live': 'off' });
  const ta = h('textarea', { 'aria-label': 'Terminal input', autocapitalize: 'off', autocomplete: 'off', spellcheck: false });
  const note = h('div', { class: 'note' }, 'Connecting…');
  const el = h('div', { class: 'ui-term', role: 'group', 'aria-label': `Terminal: ${action}` }, rows, ta, note);
  const base = `/api/feeds/${feed.split('/').map(encodeURIComponent).join('/')}/terminal/${encodeURIComponent(action)}`;
  const decoder = new TextDecoder();
  let id = '', ended = false, abort = new AbortController(), pending = '', sending = false, size = null, frame = 0, drawn = [];
  const screen = new Screen(80, 24, a => type(a));

  // what's typed goes in order, together while one request is on its way
  const type = async (s, resize) => {
    pending += s;
    if (resize) size = resize;
    if (sending || !id || ended) return;
    sending = true;
    while ((pending || size) && !ended) {
      const body = { in: pending, ...size && { cols: size[0], rows: size[1] } };
      pending = '';
      size = null;
      const r = await fetch(`${base}/${id}`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) }).catch(e => ({ ok: false, statusText: e.message }));
      if (!r.ok && r.status !== 404) toast(`Terminal: ${r.statusText || r.status}`, { tone: 'bad' });
    }
    sending = false;
  };

  const draw = () => {
    frame = 0;
    if (!screen.dirty) return;
    screen.dirty = false;
    const out = [];
    screen.lines.forEach((l, y) => {
      let s = '', run = '', st = null;
      const flush = () => {
        if (!run) return;
        if (!st || st === true) s += esc(run);
        else {
          let fg = st.fg, bg = st.bg;
          if (st.inverse) [fg, bg] = [bg ?? 0, fg ?? 7];
          if (st.bold && typeof fg === 'number' && fg < 8) fg += 8;
          const css = [fg !== undefined && `color:${color(fg)}`, bg !== undefined && `background:${color(bg)}`, st.bold && 'font-weight:bold',
            st.dim && 'opacity:.6', st.italic && 'font-style:italic', st.under && 'text-decoration:underline'].filter(Boolean).join(';');
          s += css ? `<span style="${css}">${esc(run)}</span>` : esc(run);
        }
        run = '';
      };
      l.forEach(([ch, cs], x) => {
        const cursor = screen.cursor && y === screen.y && x === screen.x;
        const k = cursor ? 'cur' : Object.keys(cs).length ? cs : true;
        if (k !== st) {
          flush();
          st = k;
        }
        if (cursor) {
          s += `<span class="cur">${esc(ch)}</span>`;
          st = null;
        } else run += ch;
      });
      flush();
      out.push(s);
    });
    out.forEach((s, i) => {
      if (drawn[i] === s) return;
      drawn[i] = s;
      (rows.children[i] || rows.appendChild(h('div'))).innerHTML = s;
    });
    while (rows.children.length > out.length) rows.lastChild.remove();
    drawn.length = out.length;
  };
  const show = () => { frame ||= requestAnimationFrame(draw); };

  const end = why => {
    if (ended) return;
    ended = true;
    abort.abort();
    ro.disconnect();
    note.textContent = `Closed: ${why}`;
    el.classList.add('ended');
    onexit?.(why);
  };
  el.close = () => end('closed');

  // its size in characters, from a character's size in its font
  const measure = () => {
    const probe = rows.appendChild(h('span', {}, 'W'.repeat(10)));
    const cw = probe.getBoundingClientRect().width / 10, lh = parseFloat(getComputedStyle(el).fontSize) * 1.25;
    probe.remove();
    const cs = getComputedStyle(el);
    const w = el.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight), hh = el.clientHeight - parseFloat(cs.paddingTop) - parseFloat(cs.paddingBottom);
    return cw > 0 && w > 0 ? [Math.max(10, Math.floor(w / cw)), Math.max(3, Math.floor(hh / lh))] : null;
  };
  const ro = new ResizeObserver(() => {
    if (!el.isConnected) return id && end('closed');
    const dims = measure();
    if (!dims) return;
    if (dims[0] !== screen.cols || dims[1] !== screen.rows) {
      screen.resize(...dims);
      show();
      if (id) type('', dims);
    }
    if (!id && !abort.signal.aborted && !el.dataset.started) {
      el.dataset.started = '1';
      open(dims);
    }
  });
  ro.observe(el);

  const open = async ([cols, rows]) => {
    try {
      const r = await fetch(base, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ args, cols, rows }), signal: abort.signal });
      if (!r.ok) return end((await r.text()).trim() || r.statusText);
      note.textContent = '';
      ta.focus();
      const reader = r.body.getReader(), lines = new TextDecoder();
      let buf = '';
      for (;;) {
        const { value, done } = await reader.read();
        if (done) break;
        buf += lines.decode(value, { stream: true });
        let nl;
        while ((nl = buf.indexOf('\n')) >= 0) {
          const m = JSON.parse(buf.slice(0, nl) || '{}');
          buf = buf.slice(nl + 1);
          if (m.id) {
            id = m.id;
            type('');
          }
          if (m.o) {
            screen.write(decoder.decode(Uint8Array.from(atob(m.o), c => c.charCodeAt(0)), { stream: true }));
            show();
          }
          if (m.exit !== undefined) return end(m.exit);
        }
      }
      end('the connection ended');
    } catch (e) {
      end(abort.signal.aborted ? 'closed' : e.message);
    }
  };

  ta.addEventListener('keydown', e => {
    if (ended || e.isComposing) return;
    const s = key(e, screen.appCursor);
    if (!s) return;
    e.preventDefault();
    type(s);
  });
  ta.addEventListener('input', e => {
    if (e.isComposing || ended) return;
    if (ta.value) type(ta.value.replace(/\n/g, '\r'));
    ta.value = '';
  });
  ta.addEventListener('paste', e => {
    e.preventDefault();
    const t = e.clipboardData.getData('text').replace(/\r?\n/g, '\r');
    if (!ended && t) type(screen.paste ? `\x1b[200~${t}\x1b[201~` : t);
  });
  el.addEventListener('mouseup', () => { if (!getSelection().toString()) ta.focus(); }); // a click types into it; a selection is for copying
  return el;
}

// terminalDialog opens a terminal over the page, as a dashboard's button for a terminal action does; closing the
// dialog closes the terminal.
export function terminalDialog(feed, action, args, title) {
  const t = terminal(feed, action, args);
  t.style.height = 'min(70vh, 640px)';
  const d = expand(title || action, t);
  d.classList.add('ui-term-dialog');
  d.style.width = 'min(96vw, 1100px)';
  d.addEventListener('cancel', e => e.preventDefault()); // Escape is for the terminal (vi): the close button closes it
  d.addEventListener('close', () => t.close());
  return d;
}
