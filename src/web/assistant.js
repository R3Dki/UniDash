// assistant.js: the assistant's chat (assistant.go), as a panel on every page (the menu, or Ctrl+/) and as a dashboard
// widget (<w-assistant>, a kind of the query panel, scoped to its dashboard), and its section of Server settings.
// The server runs the model and its tools as the viewer; this shows the answer as it's written, each tool used (with
// query results as small charts and tables), and proposals with Approve and Reject. Each conversation is kept in the
// tab's sessionStorage, so it lasts while the tab does. The model's text is shown as text, never as HTML.
import * as ui from './ui.js';
import { h, api, attempt, addStyle, buttons, field } from './app.js';

addStyle(`
.as-panel { position: fixed; z-index: 19; top: 12px; left: 12px; bottom: 12px; display: flex; flex-direction: column; width: 420px; max-width: calc(100% - 24px);
  background: var(--panel); color: var(--text); border: 1px solid var(--line); border-radius: var(--radius); box-shadow: var(--shadow); overflow: hidden; }
body:has(.as-panel) #pill { left: 452px; } /* the menu button moves aside */
@media (max-width: 600px) { body:has(.as-panel) #pill { display: none; } }
.as-panel > header { display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 14px 16px; border-bottom: 1px solid var(--line); }
.as-panel > header h2 { font-size: 16px; } .as-panel > header small { display: block; color: var(--muted); font-size: 12px; }
.as-chat { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.as-log { flex: 1; min-height: 0; overflow: auto; display: flex; flex-direction: column; gap: 10px; padding: 14px 16px; font-size: 14px; line-height: 1.45; }
.as-log > .as-empty { margin: auto 0; color: var(--muted); }
.as-you { align-self: flex-end; max-width: 85%; padding: 8px 12px; border-radius: 12px; background: var(--accent-soft); white-space: pre-wrap; overflow-wrap: anywhere; }
.as-answer { white-space: pre-wrap; overflow-wrap: anywhere; }
.as-answer:empty::before { content: '…'; color: var(--muted); }
.as-error { display: flex; gap: 6px; align-items: baseline; color: var(--bad); }
.as-tool { font-size: 12px; color: var(--muted); }
.as-tool summary { cursor: pointer; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.as-tool.bad summary { color: var(--bad); }
.as-tool pre, .as-diff { margin: 6px 0 0; padding: 8px; max-height: 240px; overflow: auto; background: var(--field); border-radius: 8px; font: 11px/1.4 var(--mono); white-space: pre-wrap; }
.as-tool .ui-chart, .as-tool .ui-table-wrap { margin-top: 6px; max-height: 220px; overflow: auto; color: var(--text); }
.as-proposal { display: flex; flex-direction: column; gap: 8px; padding: 10px 12px; border: 1px solid var(--accent); border-radius: 12px; }
.as-proposal code { font: 600 12px var(--mono); white-space: pre-wrap; overflow-wrap: anywhere; }
.as-proposal .as-says { margin: 0; font-size: 12px; color: var(--muted); }
.as-proposal .buttons { justify-content: flex-end; margin: 0; }
.as-diff .add { color: var(--good); } .as-diff .del { color: var(--bad); } .as-diff .hunk { color: var(--muted); }
.as-form { display: flex; gap: 8px; align-items: flex-end; padding: 10px 16px 14px; border-top: 1px solid var(--line); }
.as-form textarea { flex: 1; min-height: 40px; max-height: 160px; resize: vertical; }
w-assistant { display: flex; flex-direction: column; height: 100%; }
w-assistant .as-log { padding: 4px 2px; } w-assistant .as-form { padding: 8px 0 0; }
`);

const STATES = { approved: ['Done', 'good'], failed: ['Failed', 'bad'], rejected: ['Rejected', 'neutral'], stale: ['Not run: it changed meanwhile', 'warn'] };

// load and save keep a conversation ({ id, items }) in the tab's sessionStorage; it may be full or off.
const load = key => {
  try { return JSON.parse(sessionStorage.getItem(key)) || { items: [] }; } catch { return { items: [] }; }
};
function save(key, st) {
  const keep = st.items.slice(-200).map(({ el, ...it }) => it);
  for (const items of [keep, keep.map(({ view, ...it }) => it), keep.slice(-20).map(({ view, ...it }) => it)]) {
    try { return sessionStorage.setItem(key, JSON.stringify({ id: st.id, items })); } catch { /* too big: keep less */ }
  }
}

// events reads server-sent events from a fetch's body: [event, data] pairs.
async function* events(body) {
  const reader = body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = '';
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buf += value;
    for (let i; (i = buf.indexOf('\n\n')) >= 0; buf = buf.slice(i + 2)) {
      let ev = 'message', data = '';
      for (const line of buf.slice(0, i).split('\n')) {
        if (line.startsWith('event: ')) ev = line.slice(7);
        else if (line.startsWith('data: ')) data += line.slice(6);
      }
      if (data) yield [ev, JSON.parse(data)];
    }
  }
}

// view draws a tool's small result: a chart of { t (ms), series… } rows, or a table of { cols, rows }.
function view(v) {
  if (v?.chart?.length) return ui.chart(v.chart.map(r => ({ ...r, t: new Date(r.t) })), { x: 't', height: 120, label: 'Result' });
  if (v?.table) return ui.table(v.table.cols, v.table.rows);
}

const mainArg = i => i && (i.query || i.slug || i.dashboard || i.feed || i.source || i.path || '');

// chat is a chat box: its transcript and a question field. key names where its conversation is kept; context() says
// what the viewer is looking at, sent with each question.
export function chat(key, context) {
  let st = load(key), busy = false;
  const log = h('div', { class: 'as-log', role: 'log', 'aria-label': 'Conversation' });
  const input = h('textarea', { rows: 2, maxLength: 8000, placeholder: 'Ask about your dashboards, logs, traces, alerts…', 'aria-label': 'Ask the assistant',
    onkeydown: e => e.key === 'Enter' && !e.shiftKey && !e.isComposing && (e.preventDefault(), form.requestSubmit()) });
  const ask = h('button', { class: 'primary' }, 'Ask');
  const form = h('form', { class: 'as-form', onsubmit: e => { e.preventDefault(); send(); } }, input, ask);
  const el = h('div', { class: 'as-chat' }, log, form);
  const empty = () => !st.items.length && log.replaceChildren(h('p', { class: 'as-empty' },
    'Ask about what you see here. The assistant reads with your permissions; anything it would change waits for you to approve it.'));

  const render = it => {
    const fresh = itemEl(it);
    if (it.el?.isConnected) it.el.replaceWith(fresh);
    else log.append(fresh);
    it.el = fresh;
    log.scrollTop = log.scrollHeight;
  };
  const push = it => {
    if (!st.items.length) log.replaceChildren();
    st.items.push(it);
    render(it);
    return it;
  };

  function itemEl(it) {
    switch (it.kind) {
      case 'you': return h('div', { class: 'as-you' }, it.text);
      case 'answer': return h('div', { class: 'as-answer' }, it.text);
      case 'error': return h('div', { class: 'as-error' }, ui.icon('alert', 14), h('span', {}, it.text));
      case 'tool': return h('div', { class: 'as-tool' + (it.ok === false ? ' bad' : '') },
        h('details', {}, h('summary', {}, it.ok == null ? '… ' : it.ok ? '✓ ' : '✕ ', it.name, ' ', String(mainArg(it.input)).slice(0, 120), it.error && ` — ${it.error}`),
          it.error && h('p', { class: 'hint' }, it.error), // the summary's ellipsis may cut it off
          h('pre', {}, JSON.stringify(it.input, null, 2))),
        view(it.view));
      case 'proposal': {
        const [word, tone] = STATES[it.state] || [];
        const decide = approve => async () => {
          try {
            const r = await api('/assistant/proposals/' + it.id, { method: 'POST', body: { conversation: it.conversation || st.id, approve } });
            Object.assign(it, { state: r.state, answer: r.answer });
          } catch (e) {
            Object.assign(it, { state: e.status === 409 ? 'stale' : 'failed', answer: e.message });
          }
          render(it);
          save(key, st);
        };
        // What runs leads; the model's own words come second, as they may come from what it read.
        return h('div', { class: 'as-proposal', role: 'group', 'aria-label': 'Proposal' },
          h('code', {}, it.summary), h('p', { class: 'as-says' }, 'The assistant says: ', it.title),
          it.diff && h('pre', { class: 'as-diff' }, it.diff.split('\n').map(l => h('span', { class: { '+': 'add', '-': 'del', '@': 'hunk' }[l[0]] }, l + '\n'))),
          it.state ? h('div', {}, ui.badge(word || it.state, tone), it.answer && it.state !== 'approved' && h('p', { class: 'hint' }, it.answer))
            : buttons(ui.button('Reject', decide(false), { small: true }), ui.button('Approve', decide(true), { kind: 'primary', small: true })));
      }
    }
    return h('div');
  }

  async function send() {
    const text = input.value.trim();
    if (!text || busy) return;
    busy = ask.disabled = true;
    input.value = '';
    push({ kind: 'you', text });
    let answer = null, tools = {};
    try {
      const r = await fetch('/api/assistant/chat', { method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ conversation: st.id, message: text, context: context() }) });
      if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
      for await (const [ev, d] of events(r.body)) {
        if (ev === 'conversation') st.id = d.id;
        else if (ev === 'text') {
          answer ||= push({ kind: 'answer', text: '' });
          answer.text += d.text;
          answer.el.textContent = answer.text; // in place: one node, many small pieces
          log.scrollTop = log.scrollHeight;
        } else if (ev === 'tool') {
          answer = null; // text after the tools is a new paragraph, below them
          tools[d.id] = push({ kind: 'tool', name: d.name, input: d.input });
        } else if (ev === 'result') render(Object.assign(tools[d.id] || {}, d));
        else if (ev === 'proposal') push({ kind: 'proposal', ...d });
        else if (ev === 'error') push({ kind: 'error', text: d.message });
      }
    } catch (e) {
      push({ kind: 'error', text: e.message });
    }
    busy = ask.disabled = false;
    save(key, st);
  }

  el.clear = () => { // a new conversation; the server forgets the old one
    if (st.id) api('/assistant/conversations/' + st.id, { method: 'DELETE' }).catch(() => {});
    st = { items: [] };
    save(key, st);
    empty();
  };
  el.focus = () => input.focus();
  if (st.items.length) st.items.forEach(render);
  else empty();
  api('/assistant').then(s => {
    if (s.on) return;
    form.hidden = true;
    log.replaceChildren(h('p', { class: 'as-empty' }, s.why));
  }, () => {});
  return el;
}

// picked is the widget the viewer last clicked or focused, which the panel's questions are about.
let picked = null;
addEventListener('focusin', e => {
  const c = e.target.closest?.('.card');
  if (c?.w) picked = { path: location.pathname, widget: c.w.id, widgetTitle: c.head?.textContent };
});

let panel = null;
const closePanel = () => {
  ui.leave(panel);
  panel = null;
};
addEventListener('keydown', e => {
  if (e.key === 'Escape' && panel?.contains(document.activeElement) && !document.querySelector('dialog[open]')) closePanel();
});

// toggle opens or closes the assistant's panel. page() is what app.js knows of the page: path, dashboard, range, vars.
export function toggle(page) {
  if (panel) return closePanel();
  const c = chat('unidash-assistant', () => ({ ...page(), ...picked?.path === location.pathname ? { widget: picked.widget, widgetTitle: picked.widgetTitle } : {} }));
  panel = h('aside', { class: 'as-panel', 'aria-label': 'Assistant' },
    h('header', {}, h('div', {}, h('h2', {}, 'Assistant'), h('small', {}, 'Ctrl+/ opens and closes it')),
      h('div', {}, ui.button('', () => c.clear(), { icon: 'trash', title: 'New conversation', small: true }),
        ui.button('', closePanel, { icon: 'x', title: 'Close', small: true }))),
    c);
  document.body.append(panel);
  c.focus();
}

// The dashboard widget: a chat about its dashboard, one conversation per dashboard in each tab.
class AssistantWidget extends HTMLElement {
  connectedCallback() {
    if (this.chat) return;
    const iso = ms => ms && new Date(ms).toISOString();
    this.chat = chat('unidash-assistant:' + this.dashboard, () => ({ page: location.pathname, dashboard: this.dashboard,
      scope: 'a chat widget on this dashboard: questions are about it', from: iso(this.range?.from), to: iso(this.range?.to), vars: this.vars }));
    this.append(this.chat);
  }
}
if (!customElements.get('w-assistant')) customElements.define('w-assistant', AssistantWidget);

// assistantSection is Server settings → Assistant.
export async function assistantSection() {
  const s = await api('/assistant/settings');
  const provider = h('select', {}, [['', 'Off'], ['anthropic', 'Anthropic (Claude)'], ['openai', 'OpenAI-compatible: OpenAI, Ollama, LM Studio, vLLM, OpenRouter']]
    .map(([v, t]) => h('option', { value: v, selected: v === (s.provider || '') }, t)));
  const insecure = h('p', { class: 'warn' }, 'Over http:// the key and every conversation cross the network unencrypted: the server takes it only for this machine or a private network.');
  const plain = () => (insecure.hidden = !/^http:/i.test(url.value.trim()));
  const url = h('input', { value: s.url || '', placeholder: 'Default: the provider’s own', oninput: plain });
  plain();
  const model = h('input', { value: s.model || '', placeholder: 'Default with Anthropic: claude-opus-5-5' });
  const key = h('input', { type: 'password', autocomplete: 'off', placeholder: s.hasKey ? 'Saved: empty keeps it' : 'None' });
  const list = a => (a || []).join(', ');
  const users = h('input', { value: list(s.users) }), groups = h('input', { value: list(s.groups) }), orgs = h('input', { value: list(s.orgs) });
  const tokens = v => h('input', { type: 'number', min: 0, step: 1, value: v || '', placeholder: 'No limit' });
  const perQuestion = tokens(s.requestTokens), perUser = tokens(s.userDayTokens), perOrg = tokens(s.orgDayTokens);
  const keepDays = h('input', { type: 'number', min: 0, step: 1, value: s.keepDays || '', placeholder: '30' });
  const keepPerUser = h('input', { type: 'number', min: 0, step: 1, value: s.keepPerUser || '', placeholder: '100' });
  const split = el => el.value.split(',').map(x => x.trim()).filter(Boolean);
  return h('section', {}, h('h3', {}, 'Assistant'),
    h('p', { class: 'hint' }, 'A chat on every page and as a dashboard widget, answered by a language model. It reads with the viewer’s own permissions, and anything it would change is shown to them first and runs only when they approve it. What it reads is sent to the provider.'),
    h('form', {
      'data-setting': 'assistant',
      onsubmit: e => {
        e.preventDefault();
        const body = { provider: provider.value, url: url.value.trim(), model: model.value.trim(), key: key.value.trim(), users: split(users), groups: split(groups),
          orgs: split(orgs).map(Number).filter(n => n > 0), requestTokens: +perQuestion.value || 0, userDayTokens: +perUser.value || 0, orgDayTokens: +perOrg.value || 0,
          keepDays: +keepDays.value || 0, keepPerUser: +keepPerUser.value || 0 };
        attempt(() => api('/assistant/settings', { method: 'PUT', body }), 'Assistant settings saved').then(r => r !== undefined && (key.value = ''));
      },
    },
    field('Provider', provider),
    field('Address', url, 'Leave empty for Anthropic’s or OpenAI’s own. Ollama: http://localhost:11434/v1 · LM Studio: http://localhost:1234/v1 · vLLM: http://host:8000/v1 · OpenRouter: https://openrouter.ai/api/v1'), insecure,
    field('Model', model, 'The model’s name at that provider. It needs to support tool calling.'),
    field('API key', key, 'Kept on the server and never sent to browsers. Changing the provider or the address forgets it, unless you give it again.'),
    h('fieldset', {}, h('legend', {}, 'Who may use it'), h('p', { class: 'hint' }, 'Everyone logged in, while all three are empty.'),
      field('Users', users, 'Names, separated by commas'), field('Groups', groups, 'Their members'), field('Organizations', orgs, 'Ids, like 1, 3: their members')),
    h('fieldset', {}, h('legend', {}, 'Token limits'), h('p', { class: 'hint' }, 'Input and output tokens together, counted across a cluster. An organization’s or a user’s own limit (Organizations, Users → Limits) takes the place of the daily ones here.'),
      field('Per question', perQuestion, 'All the steps of one answer'), field('Per user a day', perUser), field('Per organization a day', perOrg)),
    h('fieldset', {}, h('legend', {}, 'Conversations'), h('p', { class: 'hint' }, 'Kept on the server, so they go on after a restart and on any instance of a cluster. Each user deletes theirs with the bin in the chat.'),
      field('Keep for (days)', keepDays, 'After the last question'), field('Keep per user', keepPerUser, 'The newest; older ones go')),
    buttons(h('button', { class: 'primary' }, 'Save'))));
}
