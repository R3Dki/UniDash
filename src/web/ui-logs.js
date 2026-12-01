// ui-logs.js: the log viewer. ui.js passes it on, and this file imports ui.js back, so it only uses those imports
// inside functions, never while it loads.
import { h, button, input, icon, download, expand, moreButton, _ } from './ui.js';

const LEVELS = ['error', 'warn', 'info', 'debug'];
const NAMES = { error: 'Error', warn: 'Warning', info: 'Info', debug: 'Debug' };
const TAG = { error: 'ERROR', warn: 'WARN ', info: 'INFO ', debug: 'DEBUG' };
const WORD = {};
for (const [lv, words] of Object.entries({ error: 'e err error fatal f crit critical panic emerg alert severe', warn: 'w warn warning',
  info: 'i info notice n', debug: 'd debug dbg trace t verbose v' })) for (const w of words.split(' ')) WORD[w] = lv;

// LEVEL finds a line's level: level=…, [E], glog's E1113, a word in capitals, or error: and [warn] in lower case.
const LEVEL = new RegExp([
  /\b(?:[Ll]evel|LEVEL|[Ll]vl|[Ss]everity)["']?\s*[=:]\s*["']?([A-Za-z]+)/, /\[([EWIDF])\]/, /^([EWIDF])\d{4}\s/,
  /\b(FATAL|CRIT(?:ICAL)?|PANIC|EMERG|ERROR|ERR|WARN(?:ING)?|INFO|NOTICE|DEBUG|TRACE)\b/,
  /(?:^|[\s[(<])([Ff]atal|[Ee]rror|[Ee]rr|[Ww]arn(?:ing)?|[Ii]nfo|[Dd]ebug|[Tt]race)(?=[\]):>])/,
].map(r => r.source).join('|'));
const detect = s => {
  const m = LEVEL.exec(s);
  return m ? WORD[(m[1] || m[2] || m[3] || m[4] || m[5]).toLowerCase()] : undefined;
};
// TOKENS are what gets a color inside a line: times, addresses, IPs, quoted strings, keys of key=value, paths, numbers.
const TOKENS = new RegExp([
  '(?<t>' + /\b\d{4}-\d\d-\d\d[T ]\d\d:\d\d(?::\d\d(?:[.,]\d+)?)?(?:Z|[+-]\d\d:?\d\d)?|\b\d\d:\d\d:\d\d(?:[.,]\d+)?/.source
    + /|\b(?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec) [ \d]\d \d\d:\d\d:\d\d/.source + ')',
  /(?<u>\b[a-z][\w+.-]*:\/\/[^\s"'<>]+)/,
  /(?<ip>\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b)/,
  /(?<s>"(?:[^"\\]|\\.)*"|(?<!\w)'(?:[^'\\]|\\.)*'(?!\w))/,
  /(?<k>\b[\w.-]+(?==))/,
  /(?<p>(?<![\w:/.~-])(?:~|\.{1,2})?\/[\w.@~+-]+(?:\/[\w.@~+-]*)*)/,
  /(?<n>\b0x[\da-fA-F]+\b|(?<![\w.])-?\d+(?:\.\d+)?(?:ms|µs|us|ns|s|m|h|%|[kKMGT]i?B|B)?(?!\w))/,
].map(r => r.source ?? r).join('|'), 'g');
let ink;
const esc = s => s.replace(/[&<>"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' })[c]);

async function copyText(s) {
  if (navigator.clipboard && isSecureContext) return navigator.clipboard.writeText(s);
  const t = h('textarea', { value: s, style: 'position: fixed; opacity: 0' }); // plain http has no clipboard API
  document.body.append(t);
  t.select();
  document.execCommand('copy');
  t.remove();
}

// store is the lines a log viewer shows, shared by its larger view: they get each change through update().
function store(o) {
  const keep = o.keep ?? 5000, S = { lines: [], seq: 0, counts: {}, views: new Set() };
  const when = v => {
    if (v == null || v === '' || o.time === false) return '';
    if (typeof o.time === 'function') return String(o.time(v));
    if (typeof v === 'string' && !/^\d+$/.test(v)) return v; // already written out
    const d = v instanceof Date ? v : new Date(+v < 1e11 ? +v * 1000 : +v); // seconds or milliseconds
    if (isNaN(d)) return String(v);
    if (o.time === 'iso') return d.toISOString();
    const t = { hour: '2-digit', minute: '2-digit', second: '2-digit', hourCycle: 'h23' };
    return o.time === 'datetime' ? d.toLocaleString([], { month: 'short', day: 'numeric', ...t }) : d.toLocaleTimeString([], t);
  };
  // entries turns a string or { time, level, source, text } into a line each (text may hold several), with its level.
  let prev = 'info';
  const entries = x => {
    const obj = x !== null && typeof x === 'object' && !(x instanceof Date), given = obj && WORD[String(x.level ?? '').toLowerCase()];
    const parts = String((obj ? x.text ?? x.message ?? x.msg : x) ?? '').split(/\r?\n/);
    return parts.map((raw, i) => {
      const text = raw.replace(/\t/g, '    ');
      // a line without a level of its own that starts with a space (a stack trace) takes the one before it
      const level = prev = given || detect(text) || (i || /^\s/.test(text) ? prev : 'info');
      const t = !i && obj ? when(x.time ?? x.ts) : '', tag = !i && given ? TAG[given] : '';
      const src = !i && obj && x.source != null ? String(x.source) : '';
      return { n: ++S.seq, level, t, tag, src, text, line: [t, tag, src, text].filter(Boolean).join(' ') };
    });
  };
  S.add = list => {
    if (list.length > keep) {
      S.seq += list.length - keep; // the numbers still count the lines left out
      list = list.slice(-keep);
    }
    const added = list.flatMap(entries);
    for (const e of added) {
      S.lines.push(e);
      S.counts[e.level] = (S.counts[e.level] || 0) + 1;
    }
    const gone = S.lines.length > keep ? S.lines.splice(0, S.lines.length - keep) : [];
    for (const e of gone) S.counts[e.level]--;
    S.views.forEach(v => v.update(added, gone));
  };
  S.clear = () => {
    S.lines = [];
    S.counts = {};
    prev = 'info';
    S.views.forEach(v => v.update(null, []));
  };
  return S;
}

// view is one look at a store's lines, with its own filters, search and scrolling. Only the lines in sight are on the
// page, so thousands stay smooth: rows are one line tall, or wrapped at a whole character (they're monospace), which
// gives each row's height without measuring it.
function view(S, o, height, more) {
  const hidden = new Set(), numbers = !!o.numbers, OVER = 12, filters = o.filters !== false;
  let wrap = !!o.wrap, held = false, follow = true, fresh = 0, query = '', re = null, only = false, curE = null;
  if (o.mark) re = new RegExp(String(o.mark).replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'gi'); // what its lines were searched for
  let list = [], hits = [], tops = [0], dirty = true, shift = 0, anchor = null;
  let lh = 18, cw = 7.2, cols = 80, width = 0, drawn = '', version = 0, queued = 0, pinned = 0; // pinned: where following put it

  const win = h('div', { class: 'win' }), sizer = h('div', { class: numbers ? 'sizer numbered' : 'sizer' }, win);
  // not announced as lines arrive: scrolling rewrites the rows in sight, and that would be read out too
  const scroll = _.tall(h('div', { class: 'scroll', tabIndex: 0, role: 'log', 'aria-live': 'off', 'aria-label': o.label ?? 'Log' }, sizer), height, 240);
  const news = h('b'), pill = h('button', { type: 'button', class: 'pill', hidden: true, onclick: () => toEnd() },
    icon('arrow-down', 14), 'Jump to latest', news);
  const el = h('div', { class: 'ui-logs' + (wrap ? ' wrap' : '') });

  const matches = e => (e.lc ??= e.line.toLowerCase()).includes(query);
  const passes = e => !hidden.has(e.level) && (!only || !query || matches(e));
  const rowsOf = e => wrap ? Math.max(1, Math.ceil(e.line.length / cols)) : 1;
  const index = n => { // where the line numbered n is (or would be) in list
    let lo = 0, hi = list.length;
    while (lo < hi) {
      const m = (lo + hi) >> 1;
      if (list[m].n < n) lo = m + 1;
      else hi = m;
    }
    return lo;
  };
  const rowAt = y => { // the row at y pixels down
    let lo = 0, hi = list.length;
    while (lo < hi) {
      const m = (lo + hi) >> 1;
      if (tops[m + 1] <= y) lo = m + 1;
      else hi = m;
    }
    return Math.min(lo, Math.max(0, list.length - 1));
  };
  const request = () => (queued ||= requestAnimationFrame(render));
  const change = () => {
    if (!follow && list.length) anchor ??= list[rowAt(scroll.scrollTop)]; // keep the line at the top in place
    dirty = true;
    request();
  };

  const measure = () => {
    const cs = getComputedStyle(scroll); // measured as text, not on the page: a dialog opens scaled
    if (cs.fontSize) {
      ink ||= document.createElement('canvas').getContext('2d');
      ink.font = `${cs.fontSize} ${cs.fontFamily}`;
      [cw, lh] = [ink.measureText('0'.repeat(100)).width / 100, parseFloat(cs.lineHeight) || lh];
    }
    const nw = numbers ? String(S.seq).length * cw + 12 : 0;
    cols = Math.max(8, Math.floor((scroll.clientWidth - 20 - nw) / cw));
    sizer.style.setProperty('--nw', String(S.seq).length + 'ch');
    return nw;
  };
  const build = () => {
    const nw = measure();
    list = S.lines.filter(passes);
    hits = [];
    tops = new Array(list.length + 1);
    tops[0] = 0;
    let long = 0;
    for (let i = 0; i < list.length; i++) {
      const e = list[i];
      if (query && matches(e)) hits.push(i);
      long = Math.max(long, e.line.length);
      tops[i + 1] = tops[i] + rowsOf(e) * lh;
    }
    sizer.style.height = tops[list.length] + 'px';
    sizer.style.minWidth = wrap ? '' : Math.ceil(long * cw + nw + 24) + 'px';
    dirty = false;
    version++;
  };

  // seg is text with the search's matches marked, in a span of class cls; line is a whole row.
  const seg = (s, cls) => {
    let out = '', i = 0;
    if (re) for (const m of s.matchAll(re)) {
      out += esc(s.slice(i, m.index)) + '<mark>' + esc(m[0]) + '</mark>';
      i = m.index + m[0].length;
    }
    out += esc(s.slice(i));
    return cls ? `<span class="${cls}">${out}</span>` : out;
  };
  const line = e => {
    let tx = (e.t ? seg(e.t, 't') + ' ' : '') + (e.tag ? `<span class="lv">${e.tag}</span> ` : '') + (e.src ? seg(e.src, 'src') + ' ' : ''), i = 0;
    for (const m of e.text.matchAll(TOKENS)) {
      tx += seg(e.text.slice(i, m.index)) + seg(m[0], Object.keys(m.groups).find(k => m.groups[k] !== undefined));
      i = m.index + m[0].length;
    }
    tx += seg(e.text.slice(i));
    const no = numbers ? `<span class="no">${e.n}</span>` : '';
    return `<div class="ln${e === curE ? ' cur' : ''}" data-lv="${e.level}">${no}<span class="tx">${tx}</span></div>`;
  };

  function render() {
    queued = 0;
    if (scroll.clientWidth !== width) {
      width = scroll.clientWidth;
      if (wrap) dirty = true;
    }
    if (dirty) build();
    if (follow) scroll.scrollTop = scroll.scrollHeight;
    else if (anchor) scroll.scrollTop = tops[index(anchor.n)];
    else if (shift) scroll.scrollTop -= shift;
    shift = 0;
    anchor = null;
    const top = scroll.scrollTop, a = Math.max(0, rowAt(top) - OVER), b = Math.min(list.length, rowAt(top + scroll.clientHeight) + OVER + 1);
    const key = `${a} ${b} ${version}`;
    if (key !== drawn) {
      drawn = key;
      win.style.top = tops[a] + 'px';
      win.innerHTML = list.length ? list.slice(a, b).map(line).join('')
        : `<div class="none">${S.lines.length ? 'No lines match' : 'No lines yet'}</div>`;
    }
    if (follow) { // again, in case the rows came out taller than counted
      scroll.scrollTop = scroll.scrollHeight;
      pinned = scroll.scrollHeight - scroll.clientHeight;
    }
    pill.hidden = follow || !list.length;
    news.textContent = fresh ? fresh.toLocaleString() + ' new' : '';
    if (!tools) return;
    if (filters) for (const lv of LEVELS) chips[lv].lastChild.textContent = (S.counts[lv] || 0).toLocaleString();
    const k = curE ? hits.indexOf(index(curE.n)) : -1;
    count.textContent = query ? (k >= 0 ? `${k + 1}/${hits.length}` : String(hits.length)) : '';
    if (pause.held === held) return;
    pause.held = held;
    pause.replaceChildren(icon(held ? 'play' : 'pause', 14));
    pause.title = pause.ariaLabel = held ? 'Follow new lines' : 'Stop following new lines';
    pause.setAttribute('aria-pressed', held);
  }

  const toEnd = () => {
    held = false;
    follow = true;
    fresh = 0;
    request();
  };
  // go selects the next search match below (d 1) or above (d -1) the selected one, or the lines in sight
  const go = d => {
    if (dirty) build();
    if (!hits.length) return;
    const at = curE && list[index(curE.n)] === curE ? index(curE.n)
      : d > 0 ? rowAt(scroll.scrollTop) - 1 : rowAt(scroll.scrollTop + scroll.clientHeight - 1) + 1;
    let k = d > 0 ? hits.findIndex(i => i > at) : hits.findLastIndex(i => i < at);
    if (k < 0) k = d > 0 ? 0 : hits.length - 1;
    curE = list[hits[k]];
    follow = false;
    scroll.scrollTop = tops[hits[k]] - (scroll.clientHeight - lh) / 2;
    version++;
    request();
  };

  scroll.addEventListener('scroll', () => {
    const end = scroll.scrollHeight - scroll.scrollTop - scroll.clientHeight <= 8;
    if (follow && !end && scroll.scrollTop >= pinned - 1) return request(); // not scrolled up: the box grew shorter under it (fill) as it followed
    if (end && !held) fresh = 0;
    follow = end && !held;
    request();
  }, { passive: true });
  new ResizeObserver(() => (anchor ||= !follow && list.length ? list[rowAt(scroll.scrollTop)] : null, request())).observe(scroll);
  document.fonts?.ready.then(() => change());

  // the toolbar: level filters with counts, search, wrap, following, copy, download and the larger view
  const chips = {}, count = h('span', { class: 'count', 'aria-live': 'polite' });
  const press = (b, on, flip) => {
    b.classList.add('ui-press');
    b.setAttribute('aria-pressed', on);
    b.addEventListener('click', () => {
      const v = flip();
      b.classList.toggle('pressed', v);
      b.setAttribute('aria-pressed', v);
    });
    b.classList.toggle('pressed', on);
    return b;
  };
  const pause = button('', () => {
    held = !held;
    if (held) follow = false;
    else toEnd();
    request();
  }, { icon: 'pause', small: true });
  const find = input('', v => {
    query = (v || '').toLowerCase();
    re = query ? new RegExp(query.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'gi') : null;
    curE = null;
    change();
  }, { type: 'search', placeholder: 'Search', label: 'Search the log', live: true });
  find.input.addEventListener('keydown', e => e.key === 'Enter' && (e.preventDefault(), go(e.shiftKey ? -1 : 1)));
  const copy = button('', async () => {
    await copyText(S.lines.map(e => e.line).join('\n'));
    copy.replaceChildren(icon('check', 14));
    setTimeout(() => copy.replaceChildren(icon('copy', 14)), 1500);
  }, { icon: 'copy', title: 'Copy all', small: true });
  const save = download('', () => S.lines.map(e => e.line).join('\n') + '\n',
    { filename: (o.label || 'log').toLowerCase().replace(/[^\w.-]+/g, '-') + '.log', small: true });
  save.title = save.ariaLabel = 'Download';
  const tools = o.toolbar !== false && h('div', { class: 'bar' },
    filters && h('div', { class: 'lvls', role: 'group', 'aria-label': 'Levels' }, LEVELS.map(lv => (chips[lv] = press(
      h('button', { type: 'button', class: 'lvl small', style: `--c: var(--lv-${lv})`, title: `Show ${NAMES[lv].toLowerCase()} lines` },
        h('i'), NAMES[lv], h('b')),
      true, () => (hidden.has(lv) ? hidden.delete(lv) : hidden.add(lv), change(), !hidden.has(lv)))))),
    filters && h('div', { class: 'find' }, find, count,
      button('', () => go(-1), { icon: 'chevron-up', title: 'Previous match', small: true }),
      button('', () => go(1), { icon: 'chevron-down', title: 'Next match', small: true }),
      press(button('Only', null, { small: true, title: 'Show only the lines that match' }), false, () => (only = !only, change(), only))),
    h('div', { class: 'acts' },
      press(button('Wrap', null, { small: true, title: 'Wrap long lines' }), wrap,
        () => (wrap = !wrap, el.classList.toggle('wrap', wrap), change(), wrap)),
      pause, copy, save, more && moreButton(more)));

  el.append(...[tools, h('div', { class: 'view' }, scroll, pill)].filter(Boolean));
  el.update = (added, gone) => {
    if (!added) [fresh, curE] = [0, null];
    else if (!follow) {
      fresh += added.filter(passes).length;
      for (const e of gone) if (passes(e)) shift += rowsOf(e) * lh;
    }
    dirty = true;
    request();
  };
  S.views.add(el);
  return el;
}

// logs shows lines of a log as they come, newest at the bottom, and follows them unless you scroll up (then a button
// jumps back to the latest). Each line is a string, or { time, level, source, text }; without a level it's found in
// the text (ERROR, WARN, level=debug, [E] and the like). Errors are red, warnings yellow and debug lines dim.
//   const log = ui.logs([], { label: 'nas', numbers: true });
//   log.push('12:00:01 ERROR backup: disk full');   // or a list of lines
// Options:
//   height   px of lines in sight (default 240)
//   keep     lines kept, dropping the oldest (default 5000)
//   time     how { time } shows: 'time' (default), 'datetime', 'iso', a function(time), or false to hide it. A Date, or
//            seconds or milliseconds since 1970, is formatted; a string shows as it is
//   numbers  line numbers
//   wrap     wraps long lines from the start (the toolbar switches it)
//   toolbar  false for the lines alone. The toolbar filters levels, searches (Enter for the next match, Shift+Enter
//            the one before, Only for matching lines alone), wraps, stops following, copies, downloads a .log file and
//            opens a larger live view
//   label    what it shows, for screen readers, the larger view and the file name
//   filters  false leaves the level buttons and the search out of the toolbar, for lines filtered already
//   mark     text to mark in the lines, in any case, like what they were searched for
// push(line or lines) adds lines, set(lines) replaces them, clear() empties it.
export function logs(lines, o = {}) {
  const S = store(o), big = () => _.clamp(Math.round(innerHeight * 0.68), 240, 900);
  const el = view(S, o, o.height ?? 240, o.toolbar !== false && (() => {
    const v = view(S, o, big(), null), d = expand(o.label ?? 'Log', v);
    d.addEventListener('close', () => S.views.delete(v));
  }));
  el.push = x => (S.add(Array.isArray(x) ? x : [x]), el);
  el.set = x => (S.clear(), el.push(x || []));
  el.clear = () => (S.clear(), el);
  return el.set(lines);
}
