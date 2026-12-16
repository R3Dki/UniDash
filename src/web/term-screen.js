// term-screen.js: what a terminal shows, from what a program writes to it: the screen of an xterm-like terminal, as
// far as shells and full-screen programs (vi, top, less, htop) need. No DOM, so node tests it (term_screen_test.mjs);
// ui-terminal.js draws it. Every character is one column wide.

const DEC = { j: '┘', k: '┐', l: '┌', m: '└', n: '┼', q: '─', t: '├', u: '┤', v: '┴', w: '┬', x: '│', a: '▒', '`': '◆', f: '°', g: '±', '~': '·', o: '⎺', s: '⎽', y: '≤', z: '≥', '{': 'π', '|': '≠', '}': '£' };
const SCROLLBACK = 1000;

// A cell is [char, style]; a style is a small object shared by the cells written with it: fg, bg (a color index
// 0–255, or '#rrggbb'), and bold, dim, italic, under, inverse.
const PLAIN = Object.freeze({});
const blank = st => [' ', st.bg !== undefined ? { bg: st.bg } : PLAIN];

export class Screen {
  constructor(cols = 80, rows = 24, reply = () => {}) {
    this.reply = reply; // answers to the program's questions (where's the cursor, what are you)
    this.cols = cols;
    this.rows = rows;
    this.reset();
  }

  reset() {
    this.main = this.grid(this.rows);
    this.alt = null; // the alternate screen of full-screen programs, while they're on it
    this.lines = this.main;
    this.back = []; // lines scrolled off the main screen, oldest first
    this.x = this.y = 0;
    this.wrapNext = false;
    this.style = PLAIN;
    this.top = 0;
    this.bottom = this.rows - 1;
    this.saved = null;
    this.cursor = true;
    this.appCursor = false;
    this.paste = false; // bracketed paste
    this.autowrap = true;
    this.dec = false; // the DEC line-drawing set is in G0
    this.state = 0; // 0 text, 1 ESC, 2 CSI, 3 OSC, 4 a charset's name, 5 ESC in an OSC
    this.seq = '';
    this.dirty = true;
  }

  grid(n) { return Array.from({ length: n }, () => this.row()); }
  row(st = PLAIN) { return Array.from({ length: this.cols }, () => blank(st)); }

  resize(cols, rows) {
    cols = Math.max(2, cols | 0);
    rows = Math.max(1, rows | 0);
    if (cols === this.cols && rows === this.rows) return;
    const fit = l => l.length > cols ? l.slice(0, cols) : l.concat(Array.from({ length: cols - l.length }, () => blank(PLAIN)));
    for (const g of [this.main, this.alt]) {
      if (!g) continue;
      g.forEach((l, i) => { g[i] = fit(l); });
      while (g.length > rows) { // from the top, into the scrollback, as the cursor's line stays in sight
        if (g === this.main && this.y > 0) this.back.push(g.shift());
        else g.pop();
        if (g === this.lines && this.y > 0) this.y--;
      }
      while (g.length < rows) g.push(Array.from({ length: cols }, () => blank(PLAIN)));
    }
    this.back = this.back.map(fit).slice(-SCROLLBACK);
    this.cols = cols;
    this.rows = rows;
    this.top = 0;
    this.bottom = rows - 1;
    this.x = Math.min(this.x, cols - 1);
    this.y = Math.min(this.y, rows - 1);
    this.wrapNext = false;
    this.dirty = true;
  }

  // write takes text the program wrote (already decoded from UTF-8).
  write(s) {
    for (const ch of s) {
      const c = ch.codePointAt(0);
      switch (this.state) {
        case 0:
          if (c >= 32 && c !== 127) this.put(ch);
          else this.control(c);
          break;
        case 1: this.escape(ch); break;
        case 2:
          if (c >= 0x40 && c <= 0x7e) {
            this.state = 0;
            this.csi(this.seq, ch);
          } else if (c === 27) this.state = 1; // cut short
          else if (this.seq.length < 64) this.seq += ch;
          break;
        case 3:
          if (c === 7) this.state = 0; // an OSC ends with BEL, or ESC \ (titles, colors: left out)
          else if (c === 27) this.state = 5;
          break;
        case 5: this.state = ch === '\\' ? 0 : 3; break;
        case 4:
          if (this.seq === '(') this.dec = ch === '0';
          this.state = 0;
          break;
      }
    }
    this.dirty = true;
  }

  put(ch) {
    if (this.dec && DEC[ch]) ch = DEC[ch];
    if (this.wrapNext) {
      this.wrapNext = false;
      this.x = 0;
      this.down();
    }
    this.lines[this.y][this.x] = [ch, this.style];
    if (this.x < this.cols - 1) this.x++;
    else if (this.autowrap) this.wrapNext = true;
  }

  control(c) {
    switch (c) {
      case 8: if (this.x > 0) this.x--; this.wrapNext = false; break;
      case 9: this.x = Math.min(this.cols - 1, (this.x >> 3 << 3) + 8); break;
      case 10: case 11: case 12: this.down(); break;
      case 13: this.x = 0; this.wrapNext = false; break;
      case 14: case 15: break; // shift out and in
      case 27: this.state = 1; break;
    }
  }

  escape(ch) {
    this.state = 0;
    switch (ch) {
      case '[': this.state = 2; this.seq = ''; break;
      case ']': this.state = 3; break;
      case '(': case ')': case '*': case '+': this.state = 4; this.seq = ch; break;
      case '7': this.save(); break;
      case '8': this.restore(); break;
      case 'D': this.down(); break;
      case 'E': this.x = 0; this.down(); break;
      case 'M': this.up(); break;
      case 'c': this.reset(); break;
    }
  }

  // down moves to the next line, scrolling the region when the cursor is at its bottom; up the other way.
  down() {
    if (this.y === this.bottom) this.scroll(1);
    else if (this.y < this.rows - 1) this.y++;
  }
  up() {
    if (this.y === this.top) this.scroll(-1);
    else if (this.y > 0) this.y--;
  }

  // scroll moves the lines of the scroll region up by n (down for a negative n), blank ones coming in.
  scroll(n, at = this.top) {
    const l = this.lines;
    for (; n > 0; n--) {
      const gone = l.splice(at, 1)[0];
      if (l === this.main && at === 0) this.back.push(gone) > SCROLLBACK && this.back.shift();
      l.splice(this.bottom, 0, this.row(this.style));
    }
    for (; n < 0; n++) {
      l.splice(this.bottom, 1);
      l.splice(at, 0, this.row(this.style));
    }
  }

  save() { this.saved = { x: this.x, y: this.y, style: this.style, dec: this.dec }; }
  restore() {
    if (!this.saved) return;
    Object.assign(this, this.saved);
    this.wrapNext = false;
  }

  erase(l, from, to) { for (let x = from; x < to; x++) l[x] = blank(this.style); }

  csi(seq, f) {
    const priv = seq[0] === '?', ps = (priv || seq[0] === '>' ? seq.slice(1) : seq).split(';').map(n => parseInt(n, 10));
    const n = (i = 0, d = 1) => ps[i] > 0 ? ps[i] : d;
    const clampY = () => { this.y = Math.max(0, Math.min(this.rows - 1, this.y)); };
    if (f !== 'm') this.wrapNext = false;
    const l = this.lines[this.y];
    switch (f) {
      case 'A': this.y = Math.max(this.y < this.top ? 0 : this.top, this.y - n()); break;
      case 'B': case 'e': this.y = Math.min(this.y > this.bottom ? this.rows - 1 : this.bottom, this.y + n()); break;
      case 'C': case 'a': this.x = Math.min(this.cols - 1, this.x + n()); break;
      case 'D': this.x = Math.max(0, this.x - n()); break;
      case 'E': this.x = 0; this.y += n(); clampY(); break;
      case 'F': this.x = 0; this.y -= n(); clampY(); break;
      case 'G': case '`': this.x = Math.min(this.cols - 1, n() - 1); break;
      case 'd': this.y = n() - 1; clampY(); break;
      case 'H': case 'f': this.y = n(0) - 1; this.x = Math.min(this.cols - 1, n(1) - 1); clampY(); break;
      case 'J': {
        const m = ps[0] || 0;
        if (m === 0) {
          this.erase(l, this.x, this.cols);
          for (let y = this.y + 1; y < this.rows; y++) this.erase(this.lines[y], 0, this.cols);
        } else if (m === 1) {
          this.erase(l, 0, this.x + 1);
          for (let y = 0; y < this.y; y++) this.erase(this.lines[y], 0, this.cols);
        } else {
          for (const r of this.lines) this.erase(r, 0, this.cols);
          if (m === 3) this.back = [];
        }
        break;
      }
      case 'K': {
        const m = ps[0] || 0;
        this.erase(l, m === 0 ? this.x : 0, m === 1 ? this.x + 1 : this.cols);
        break;
      }
      case '@': l.splice(this.x, 0, ...Array.from({ length: Math.min(n(), this.cols - this.x) }, () => blank(this.style))); l.length = this.cols; break;
      case 'P': l.splice(this.x, Math.min(n(), this.cols - this.x)); while (l.length < this.cols) l.push(blank(this.style)); break;
      case 'X': this.erase(l, this.x, Math.min(this.cols, this.x + n())); break;
      case 'L': case 'M':
        if (this.y >= this.top && this.y <= this.bottom) this.scroll(f === 'L' ? -n() : n(), this.y);
        this.x = 0;
        break;
      case 'S': this.scroll(n()); break;
      case 'T': this.scroll(-n()); break;
      case 'r': {
        const t = n(0) - 1, b = n(1, this.rows) - 1;
        if (t < b && b < this.rows) {
          this.top = t;
          this.bottom = b;
          this.x = this.y = 0;
        }
        break;
      }
      case 's': this.save(); break;
      case 'u': this.restore(); break;
      case 'n':
        if (ps[0] === 6) this.reply(`\x1b[${this.y + 1};${this.x + 1}R`);
        else if (ps[0] === 5) this.reply('\x1b[0n');
        break;
      case 'c': if (!seq.startsWith('>')) this.reply('\x1b[?1;2c'); break; // a VT100 with advanced video
      case 'h': case 'l': if (priv) for (const p of ps) this.mode(p, f === 'h'); break;
      case 'm': this.sgr(ps); break;
    }
  }

  mode(p, on) {
    switch (p) {
      case 1: this.appCursor = on; break;
      case 7: this.autowrap = on; break;
      case 25: this.cursor = on; break;
      case 2004: this.paste = on; break;
      case 47: case 1047: case 1049:
        if (on && !this.alt) {
          if (p === 1049) this.save();
          this.alt = this.grid(this.rows);
          this.lines = this.alt;
        } else if (!on && this.alt) {
          this.alt = null;
          this.lines = this.main;
          if (p === 1049) this.restore();
        }
        break;
    }
  }

  sgr(ps) {
    const st = { ...this.style };
    for (let i = 0; i < ps.length; i++) {
      const p = ps[i] || 0;
      if (p === 0) for (const k of Object.keys(st)) delete st[k];
      else if (p === 1) st.bold = true;
      else if (p === 2) st.dim = true;
      else if (p === 3) st.italic = true;
      else if (p === 4) st.under = true;
      else if (p === 7) st.inverse = true;
      else if (p === 22) delete st.bold, delete st.dim;
      else if (p === 23) delete st.italic;
      else if (p === 24) delete st.under;
      else if (p === 27) delete st.inverse;
      else if (p >= 30 && p <= 37) st.fg = p - 30;
      else if (p >= 90 && p <= 97) st.fg = p - 82;
      else if (p >= 40 && p <= 47) st.bg = p - 40;
      else if (p >= 100 && p <= 107) st.bg = p - 92;
      else if (p === 39) delete st.fg;
      else if (p === 49) delete st.bg;
      else if (p === 38 || p === 48) {
        const k = p === 38 ? 'fg' : 'bg';
        if (ps[i + 1] === 5) {
          st[k] = (ps[i + 2] || 0) & 255;
          i += 2;
        } else if (ps[i + 1] === 2) {
          st[k] = '#' + [ps[i + 2], ps[i + 3], ps[i + 4]].map(v => ((v || 0) & 255).toString(16).padStart(2, '0')).join('');
          i += 4;
        }
      }
    }
    this.style = Object.keys(st).length ? st : PLAIN;
  }

  // text is the screen as plain text, a line each, trailing spaces cut: for tests, and copying.
  text() { return this.lines.map(l => l.map(c => c[0]).join('').trimEnd()).join('\n').replace(/\n+$/, ''); }
}

// key is what a key press sends, or '' for one the browser should handle (or that types text, which comes as input).
export function key(e, appCursor) {
  const arrows = { ArrowUp: 'A', ArrowDown: 'B', ArrowRight: 'C', ArrowLeft: 'D', Home: 'H', End: 'F' };
  const tilde = { Insert: 2, Delete: 3, PageUp: 5, PageDown: 6, F5: 15, F6: 17, F7: 18, F8: 19, F9: 20, F10: 21, F11: 23, F12: 24 };
  const ss3 = { F1: 'P', F2: 'Q', F3: 'R', F4: 'S' };
  const mod = 1 + (e.shiftKey ? 1 : 0) + (e.altKey ? 2 : 0) + (e.ctrlKey ? 4 : 0);
  if (arrows[e.key]) return mod > 1 ? `\x1b[1;${mod}${arrows[e.key]}` : (appCursor ? '\x1bO' : '\x1b[') + arrows[e.key];
  if (tilde[e.key]) return `\x1b[${tilde[e.key]}${mod > 1 ? ';' + mod : ''}~`;
  if (ss3[e.key]) return '\x1bO' + ss3[e.key];
  switch (e.key) {
    case 'Enter': return e.altKey ? '\x1b\r' : '\r';
    case 'Backspace': return e.ctrlKey ? '\x08' : e.altKey ? '\x1b\x7f' : '\x7f';
    case 'Tab': return e.shiftKey ? '\x1b[Z' : '\t';
    case 'Escape': return '\x1b';
  }
  if (e.key.length !== 1 || e.metaKey) return '';
  if (e.ctrlKey && !e.altKey) {
    const c = e.key.toUpperCase().charCodeAt(0);
    if (c >= 64 && c <= 95) return String.fromCharCode(c - 64); // ^A … ^_, ^@
    if (e.key === ' ' || e.key === '2') return '\x00';
    if (e.key === '/') return '\x1f';
    return '';
  }
  if (e.altKey && !e.ctrlKey) return '\x1b' + e.key; // meta: ESC first, as xterm does
  return '';
}
