// The gallery at /static/ui.html: every standard element from ui.js, in any preset, with live data.
import * as ui from '/static/ui.js';

const { h } = ui;
const wait = ms => new Promise(r => setTimeout(r, ms));
const demo = (title, code, ...kids) => h('section', { class: 'demo' }, ui.label(title), ui.col(...kids), code && h('code', {}, code));
const said = ui.text('Use a control: its callback shows here.', { muted: true, size: 'sm' });
const tell = what => v => said.set(`${what} → ${JSON.stringify(v)}`);

function preset(name) {
  const p = ui.PRESETS[name], s = document.documentElement.style;
  const rgb = [1, 3, 5].map(i => parseInt(p.cardColor.slice(i, i + 2), 16)).join(' ');
  const vars = {
    '--base': p.base, '--accent': p.accent, '--text': p.text, '--good': p.good, '--warn': p.warn, '--bad': p.bad,
    '--panel': p.cardColor, '--card': `rgb(${rgb} / 0.72)`, '--bg': `radial-gradient(circle at 20% 0%, ${p.glow}, ${p.base} 65%)`,
    'color-scheme': name === 'Daylight' ? 'light' : 'dark',
  };
  for (const [k, v] of Object.entries(vars)) s.setProperty(k, v);
}

// outputs that the live data moves
const cpu = ui.bar(23, { label: 'CPU', warn: 70, bad: 90 });
const mem = ui.bar(11.2, { label: 'Memory', max: 32, unit: 'GB' });
const gauges = [ui.gauge(23, { label: 'CPU', warn: 70, bad: 90 }), ui.gauge(52, { label: 'GPU', unit: '°C', warn: 70, bad: 85 }), ui.gauge(91, { label: 'Disk', warn: 80, bad: 90, size: 96 })];
let series = Array.from({ length: 40 }, (_, i) => 30 + 14 * Math.sin(i / 4) + 8 * Math.sin(i / 1.7));
const spark = ui.sparkline(series, { height: 48 });
const week = ui.columns([4.2, 6.8, 5.1, 9.4, 7.7, 3.2, 2.5], { labels: ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'], warn: 9, unit: 'kWh' });
const load = ui.stat(23, { label: 'CPU', icon: 'cpu', unit: '%', sub: '8 cores · 3.4 GHz', trend: 4, warn: 70, bad: 90 });
const down = ui.stat(42.1, { label: 'Download', icon: 'arrow-down', unit: 'Mb/s', size: 'lg', sub: 'nas · eth0' });
const live = ui.indicator('off', { pulse: true, label: 'Paused' });

// charts
const days = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];
const minute = 60000, now = Date.now();
const hour = Array.from({ length: 60 }, (_, i) => {
  const cpu = 34 + 14 * Math.sin(i / 7) + 6 * Math.sin(i / 2.3);
  return { t: new Date(now - (59 - i) * minute), cpu: +cpu.toFixed(1), low: +(cpu - 5 - 3 * Math.abs(Math.sin(i))).toFixed(1), high: +(cpu + 6 + 5 * Math.abs(Math.cos(i / 2))).toFixed(1) };
});
const net = Array.from({ length: 40 }, (_, i) => ({ t: new Date(now - (39 - i) * minute), down: +(30 + 25 * Math.sin(i / 5) ** 2 + 8 * Math.sin(i)).toFixed(1), up: +(6 + 4 * Math.cos(i / 4) ** 2).toFixed(1) }));
const room = Array.from({ length: 48 }, (_, i) => ({ t: new Date(now - (47 - i) * 30 * minute), temp: +(20.4 + 1.6 * Math.sin(i / 8) + 0.3 * Math.sin(i)).toFixed(1), target: i < 14 ? 18 : i < 34 ? 21 : 19.5 }));
const energy = days.map((day, i) => ({ day, used: [7.2, 8.1, 6.4, 9.6, 8.8, 4.3, 3.9][i], solar: [2.1, 3.4, 1.2, 4.2, 3.8, 4.9, 5.2][i], grid: [5.1, 4.7, 5.2, 5.4, 5, 1.2, 0.8][i] }));
energy.forEach((d, i) => (d.average = +(energy.slice(0, i + 1).reduce((a, b) => a + b.used, 0) / (i + 1)).toFixed(1)));
const rooms = days.map((day, i) => ({ day, Kitchen: [2.1, 2.4, 1.9, 2.8, 2.2, 1.4, 1.2][i], Office: [3.2, 3.6, 2.9, 4.1, 3.8, 0.4, 0.3][i], Living: [1.9, 2.1, 1.6, 2.7, 2.8, 2.5, 2.4][i] }));
const disks = [{ machine: 'nas', used: 6.9 }, { machine: 'gaming-pc', used: 1.6 }, { machine: 'laptop', used: 0.4 }, { machine: 'raspberry', used: 0.06 }];
const storage = [{ kind: 'Media', tb: 4.1 }, { kind: 'Backups', tb: 1.8 }, { kind: 'Photos', tb: 0.9 }, { kind: 'Other', tb: 0.4 }];
const heating = Array.from({ length: 36 }, (_, i) => { const temp = -4 + i * 0.5; return { temp, kw: +Math.max(0.2, 4.2 - temp * 0.22 + Math.sin(i * 1.7) * 0.5).toFixed(2) }; });
const cores = Array.from({ length: 8 }, (_, i) => ({ core: 'CPU ' + i, desk: [62, 48, 71, 39, 55, 44, 80, 36][i], nas: [12, 18, 9, 22, 15, 11, 7, 19][i] }));
const byHour = Array.from({ length: 24 }, (_, hr) => Object.fromEntries([['hour', String(hr).padStart(2, '0')],
  ...days.map((d, j) => [d, +(0.2 + (hr > 6 && hr < 23 ? 0.5 : 0) + (hr > 17 && hr < 22 ? 0.9 : 0) + (j < 5 && hr > 8 && hr < 18 ? 0.6 : 0) + 0.15 * Math.sin(hr * j)).toFixed(2)])]));

const cpuChart = ui.chart(hour, { x: 't', series: [{ key: 'cpu', label: 'CPU', band: ['low', 'high'] }], unit: '%', min: 0, max: 100, curve: 'smooth', label: 'CPU, last hour', keep: 60, detail: true });
const placed = h('div');
const place = v => placed.replaceChildren(ui.chart(energy, { type: 'bar', x: 'day', series: [{ key: 'used', label: 'Used' }], unit: 'kWh', warn: 9, values: v === 'off' ? undefined : v, label: 'Energy used this week' }));
place('over');

// each newer demo shows its own callbacks
const echo = () => {
  const t = ui.text('Use it: its callback shows here.', { muted: true, size: 'sm' });
  return [t, what => v => t.set(`${what} → ${JSON.stringify(v)}`)];
};
const [kSaid, kTell] = echo(), [cSaid, cTell] = echo(), [mSaid, mTell] = echo(), [pSaid, pTell] = echo(), [wSaid, wTell] = echo(), [fSaid, fTell] = echo();
const logBox = ui.output('unidash: started\nweb: listening on :8443\nagent desk: connected', { height: 120, label: 'Log' });
const stepNames = ['Download', 'Verify', { label: 'Install', sub: 'about 2 min' }, 'Restart'];
let stepAt = 1;
const progress = ui.steps(stepNames, stepAt);
const picture = 'data:image/svg+xml,' + encodeURIComponent('<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 180"><defs><linearGradient id="s" x2="0" y2="1"><stop offset="0" stop-color="#3b6cf6"/><stop offset="1" stop-color="#f5a3c7"/></linearGradient></defs><rect width="320" height="180" fill="url(#s)"/><circle cx="236" cy="62" r="24" fill="#ffe08a"/><path d="M0 140 70 80l50 44 46-36 74 52 80-40v80H0z" fill="#1f2b47"/><path d="m0 160 90-34 70 22 80-30 80 26v36H0z" fill="#121826"/></svg>');
const slide = (ic, title, sub, hue) => h('div', { class: 'slide-demo', style: `--h: ${hue}` }, ui.icon(ic, 26), h('b', {}, title), h('small', {}, sub));
const page = ui.browser('', { height: 220 });
const notice = ui.alert('nas has 6 % disk space left.', { tone: 'warn', title: 'Almost full', actions: ui.button('Open', null, { small: true }), onclose: () => {} });

let timer = 0, v = 23;
function tick() {
  v = Math.max(2, Math.min(99, v + (Math.random() - 0.45) * 22));
  const prev = series.at(-1);
  series = [...series.slice(1), v];
  cpu.set(v);
  gauges[0].set(v);
  gauges[1].set(40 + v / 2);
  load.set(v, { trend: v - prev });
  down.set(20 + Math.random() * 60);
  mem.set(8 + Math.random() * 12);
  spark.push(v);
  cpuChart.push({ t: new Date(), cpu: +v.toFixed(1), low: +Math.max(0, v - 6).toFixed(1), high: +Math.min(100, v + 9).toFixed(1) });
  week.set(Array.from({ length: 7 }, () => 2 + Math.random() * 9));
  logBox.push(`${new Date().toLocaleTimeString()} cpu ${v.toFixed(1)} %`);
}

const icons = Object.keys(ui.ICONS).map(n => h('span', {}, ui.icon(n, 20), n));
const tones = ['good', 'warn', 'bad', 'accent', 'neutral', 'off'];

document.getElementById('main').append(
  h('header', { class: 'gallery-head' }, h('span', { class: 'logo' }, ui.icon('grid')), h('h1', {}, 'UI elements'),
    ui.segmented(Object.keys(ui.PRESETS), 'Midnight', preset, { label: 'Preset' }),
    ui.toggle('Live data', false, on => {
      clearInterval(timer);
      if (on) timer = setInterval(tick, 1200);
      live.set(on ? 'good' : 'off', on ? 'Live' : 'Paused');
    })),
  h('div', { class: 'gallery' },
    demo('Buttons', "ui.button('Restart', () => this.act('restart'), { icon: 'refresh' })\nui.actions(this)  // the module's actions",
      ui.row(ui.button('Default'), ui.button('Primary', null, { kind: 'primary' }), ui.button('Danger', null, { kind: 'danger' }), ui.button('Soft', null, { kind: 'soft' }), ui.button('Ghost', null, { kind: 'ghost' })),
      ui.row(ui.button('Small', null, { small: true }), ui.button('With icon', null, { icon: 'plus', small: true }),
        ui.button('', null, { icon: 'refresh', title: 'Refresh' }), ui.button('', null, { icon: 'pencil', title: 'Edit' }), ui.button('', null, { icon: 'trash', title: 'Delete' })),
      ui.row(ui.button('Busy while it runs', () => wait(1500), { icon: 'refresh' }), ui.button('Asks first', () => wait(800), { kind: 'danger', icon: 'power', confirm: 'Shut down gaming-pc?' })),
      ui.actions({ canControl: true, act: () => wait(1200), manifest: { actions: [{ name: 'on', label: 'Turn on' }, { name: 'restart', label: 'Restart' }, { name: 'off', label: 'Shut down', confirm: true }] } })),
    demo('Choices', "ui.toggle('Lights', true, on => …)\nui.radios(['Low', 'Medium', 'High'], 'Medium', v => …)\nui.segmented(['1 h', '24 h', '7 d'], '1 h', v => …)",
      ui.toggle('Lights', true, tell('toggle')),
      ui.checkbox('Notify me', false, tell('checkbox')),
      ui.radios(['Low', 'Medium', 'High'], 'Medium', tell('radios'), { label: 'Fan speed' }),
      ui.radios([['heat', 'Heat'], ['cool', 'Cool'], ['auto', 'Automatic']], 'auto', tell('radios'), { label: 'Mode', inline: false }),
      ui.segmented(['1 h', '24 h', '7 d'], '1 h', tell('segmented'), { label: 'Range' }),
      said),
    demo('Inputs', "ui.select(['Kitchen', 'Bedroom'], 'Kitchen', v => …)\nui.input(30, v => …, { type: 'number', unit: 's' })\nui.slider(60, v => …, { unit: '%' })\nui.stepper(21.5, v => …, { step: 0.5, unit: '°C' })",
      ui.field('Room (combobox)', ui.select(['Living room', 'Kitchen', 'Bedroom'], 'Kitchen', tell('select'), { label: 'Room' })),
      ui.field('Machine', ui.input('', tell('input'), { placeholder: 'gaming-pc', suggestions: ['gaming-pc', 'nas', 'raspberry'], label: 'Machine' }), 'Suggests as you type'),
      ui.field('Every', ui.input(30, tell('number'), { type: 'number', unit: 's', min: 5, label: 'Every' })),
      ui.field('Brightness', ui.slider(60, tell('slider'), { unit: '%', label: 'Brightness' })),
      ui.spread(ui.text('Set point'), ui.stepper(21.5, tell('stepper'), { step: 0.5, min: 10, max: 30, unit: '°C', label: 'Set point' }))),
    demo('Bars', "ui.bar(42, { label: 'CPU', warn: 70, bad: 90 })\nui.bar(null)  // busy\nbar.set(57)",
      cpu, mem,
      ui.bar(86, { label: 'nas:/media', detail: '6.9 / 8 TB · almost full', warn: 80, bad: 95 }),
      ui.bar(12, { label: 'Battery (low is bad)', warn: 30, bad: 15 }),
      ui.bar(64, { thin: true, detail: false }),
      ui.bar(null, { label: 'Updating…' }),
      ui.stackedBar([{ label: 'Media', value: 4.1 }, { label: 'Backups', value: 1.8 }, { label: 'Photos', value: 0.9 }, { label: 'Free', value: 1.2, tone: 'off' }], { unit: 'TB' })),
    demo('Indicators', "ui.indicator(true, { label: 'Online' })\nui.indicator('warn', { shape: 'icon', icon: 'alert' })\nind.set('bad', 'Offline')",
      ...['dot', 'square', 'ring', 'led', 'bar'].map(shape => ui.spread(ui.text(shape, { muted: true, size: 'sm' }), ui.row(...tones.map(t => ui.indicator(t, { shape, size: 12 }))))),
      ui.spread(ui.text('icon', { muted: true, size: 'sm' }), ui.row(...[['good', 'check-circle'], ['warn', 'alert'], ['bad', 'x-circle'], ['accent', 'info'], ['neutral', 'clock'], ['off', 'power']].map(([t, i]) => ui.indicator(t, { shape: 'icon', icon: i })))),
      ui.divider(),
      ui.row(ui.indicator(true, { label: 'Online' }), ui.indicator(false, { shape: 'square', label: 'Offline' }), live),
      ui.indicator('good', { shape: 'icon', icon: 'power', size: 28, label: ui.text('On', { size: 'xl' }) })),
    demo('Gauges', "ui.gauge(23, { label: 'CPU', warn: 70, bad: 90 })", ui.row({ gap: 16 }, ...gauges)),
    demo('Stats', "ui.stat(23, { label: 'CPU', unit: '%', trend: 4, sub: '8 cores' })", ui.grid(2, load, down),
      ui.grid(3, ui.stat(14, { label: 'Rome', icon: 'sun', unit: '°', size: 'md' }), ui.stat(3, { label: 'Agents', icon: 'server', size: 'md' }), ui.stat(2, { label: 'Alerts', icon: 'bell', size: 'md', tone: 'bad' }))),
    demo('Small charts', "ui.sparkline(values)  // then .push(v)\nui.columns(values, { labels })",
      ui.text('CPU, last minute', { muted: true, size: 'sm' }), spark, week),
    demo('Line charts', "ui.chart(rows, { x: 't', series: [{ key: 'cpu', band: ['low', 'high'] }],\n  curve: 'smooth', unit: '%', detail: true })\nui.chart(rows, { type: 'area', stacked: true })\n{ key: 'target', curve: 'step' }",
      ui.text('CPU with lowest and highest · hover, arrow keys, ⤢ for details', { muted: true, size: 'sm' }), cpuChart,
      ui.text('Network, stacked areas', { muted: true, size: 'sm' }),
      ui.chart(net, { type: 'area', x: 't', stacked: true, curve: 'smooth', unit: 'Mb/s', series: [{ key: 'down', label: 'Download' }, { key: 'up', label: 'Upload' }], label: 'Network' }),
      ui.text('Room temperature and set point (step)', { muted: true, size: 'sm' }),
      ui.chart(room, { x: 't', unit: '°C', series: [{ key: 'temp', label: 'Temperature', curve: 'smooth' }, { key: 'target', label: 'Set point', curve: 'step' }], label: 'Living room' })),
    demo('Bar values', "ui.chart(rows, { type: 'bar', x: 'day', warn: 9,\n  values: 'over' })  // or 'inside', 'under'",
      ui.segmented([['off', 'Off'], ['over', 'Over'], ['inside', 'Inside'], ['under', 'Under']], 'over', place, { label: 'Values' }), placed,
      ui.text('Grouped, values inside', { muted: true, size: 'sm' }),
      ui.chart(energy, { type: 'bar', x: 'day', series: [{ key: 'solar', label: 'Solar' }, { key: 'grid', label: 'Grid' }], unit: 'kWh', values: 'inside', height: 180, label: 'Solar and grid' })),
    demo('Bar charts', "ui.chart(rows, { type: 'bar', stacked: true, values: 'under' })\nui.chart(rows, { type: 'hbar', values: 'over' })\n{ key: 'average', type: 'line' }  // mixed",
      ui.text('Stacked by room, totals under', { muted: true, size: 'sm' }),
      ui.chart(rooms, { type: 'bar', x: 'day', stacked: true, unit: 'kWh', values: 'under', label: 'Energy by room' }),
      ui.text('Sideways', { muted: true, size: 'sm' }),
      ui.chart(disks, { type: 'hbar', x: 'machine', series: [{ key: 'used', label: 'Used' }], unit: 'TB', values: 'over', height: 120, label: 'Disk used' }),
      ui.text('Bars with a line: day and running average', { muted: true, size: 'sm' }),
      ui.chart(energy, { type: 'bar', x: 'day', unit: 'kWh', series: [{ key: 'used', label: 'Used' }, { key: 'average', label: 'Average', type: 'line', curve: 'smooth' }], label: 'Energy and average' })),
    demo('Parts and shapes', "ui.chart(rows, { type: 'donut', x: 'kind', values: true })\nui.chart(rows, { type: 'radar', x: 'core' })\nui.chart(rows, { type: 'scatter', x: 'temp' })",
      ui.grid(2, ui.chart(storage, { type: 'pie', x: 'kind', unit: 'TB', values: true, label: 'Storage' }),
        ui.chart(storage, { type: 'donut', x: 'kind', unit: 'TB', label: 'TB used' })),
      ui.text('Load per core', { muted: true, size: 'sm' }),
      ui.chart(cores, { type: 'radar', x: 'core', unit: '%', max: 100, height: 220, label: 'Load per core' }),
      ui.text('Heating power by outside temperature', { muted: true, size: 'sm' }),
      ui.chart(heating, { type: 'scatter', x: 'temp', series: [{ key: 'kw', label: 'Heating' }], unit: 'kW', xFormat: v => v + '°', label: 'Heating' })),
    demo('Heatmap', "ui.chart(rows, { type: 'heatmap', x: 'hour', series: days })",
      ui.text('Power by hour and day', { muted: true, size: 'sm' }),
      ui.chart(byHour, { type: 'heatmap', x: 'hour', series: days, unit: 'kW', height: 200, label: 'Power by hour' })),
    demo('Text and labels', "ui.label('Network')\nui.text('42.1 Mb/s', { size: 'xl' })\nui.badge('Online', 'good')",
      ui.label('Section label', 'activity'),
      ui.text('42.1 Mb/s', { size: 'xl' }), ui.text('Large text', { size: 'lg' }), ui.text('Body text, the default.'),
      ui.text('Muted small text for details', { muted: true, size: 'sm' }),
      ui.row(ui.text('good', { tone: 'good' }), ui.text('warn', { tone: 'warn' }), ui.text('bad', { tone: 'bad' }), ui.text('accent', { tone: 'accent' }), ui.text('mono 19:42:07', { mono: true })),
      ui.row(ui.badge('Online', 'good'), ui.badge('Busy', 'warn'), ui.badge('Offline', 'bad'), ui.badge('Idle', 'neutral'), ui.badge('v1.2.0'), ui.badge('Locked', 'accent', { icon: 'lock' }))),
    demo('Data', "ui.keyValue({ Host: 'nas' })\nui.table(['name', { key: 'cpu', unit: '%' }], rows)",
      ui.keyValue({ Host: 'nas', System: 'Debian 13', Uptime: '3 d 4 h', Modules: ['system', 'logs', 'power'] }),
      ui.table([{ key: 'name', label: 'Machine' }, { key: 'cpu', label: 'CPU', unit: '%' }, { key: 'state', label: 'State', format: v => ui.indicator(v === 'Online' ? 'good' : v === 'Busy' ? 'warn' : 'off', { label: v }) }],
        [{ name: 'gaming-pc', cpu: 23, state: 'Online' }, { name: 'nas', cpu: 7.5, state: 'Online' }, { name: 'raspberry', cpu: 64, state: 'Busy' }, { name: 'laptop', cpu: null, state: 'Offline' }], { sort: true })),
    demo('Knobs', "ui.knob(40, v => …, { unit: '%', label: 'Volume' })\nui.knob(21, v => …, { look: 'dial', min: 10, max: 30,\n  step: 0.5, unit: '°C' })  // drag, arrows, wheel once focused",
      ui.row({ gap: 28 }, ui.knob(40, kTell('knob'), { unit: '%', label: 'Volume' }), ui.knob(21, kTell('dial'), { look: 'dial', min: 10, max: 30, step: 0.5, unit: '°C', label: 'Heating' })),
      ui.row({ gap: 20 }, ui.knob(70, kTell('small'), { size: 80, label: 'Fan', tone: 'good' }), ui.knob(3, kTell('steps'), { size: 80, look: 'dial', min: 0, max: 5, label: 'Speed' })),
      kSaid),
    demo('Choice buttons', "ui.choice([{ value: 'heat', label: 'Heat', icon: 'sun' }, …], 'heat', v => …)\nui.choice(options, v, fn, { round: true })\nui.toggleButton('Mute', false, on => …, { icon: 'mic',\n  on: { text: 'Unmute', icon: 'mic-off' } })",
      ui.choice([{ value: 'heat', label: 'Heat', icon: 'sun' }, { value: 'cool', label: 'Cool', icon: 'cloud' }, { value: 'off', label: 'Off', icon: 'power' }], 'heat', cTell('choice'), { label: 'Mode' }),
      ui.choice([{ value: 'cam', label: 'Camera', icon: 'image' }, { value: 'mic', label: 'Microphone', icon: 'mic' }, { value: 'none', label: 'Neither', icon: 'x' }], 'mic', cTell('round'), { label: 'Share', round: true }),
      ui.row(ui.toggleButton('Mute', false, cTell('toggleButton'), { icon: 'mic', on: { text: 'Unmute', icon: 'mic-off' } }), ui.toggleButton('Notify', true, cTell('pressed'), { icon: 'bell' })),
      ui.row({ gap: 18 }, ui.toggleButton('Mute', false, cTell('round'), { round: true, icon: 'mic', on: { text: 'Unmute', icon: 'mic-off' } }), ui.toggleButton('Lights', true, cTell('round'), { round: true, icon: 'sun' })),
      cSaid),
    demo('Menus', "ui.menu('Actions', [{ label: 'Restart', icon: 'refresh', onclick },\n  { label: 'Power', items: [...] }, '-', { label: 'Remove', danger: true }])\nui.splitButton('Restart', fn, items)\nui.menu('', items, { title: 'More' })  // a ⋯ button",
      ui.row(
        ui.menu('Actions', [{ label: 'Restart', icon: 'refresh', onclick: () => mTell('menu')('restart') },
          { label: 'Power', icon: 'power', items: [{ label: 'Wake', onclick: () => mTell('menu')('wake') }, { label: 'Sleep', onclick: () => mTell('menu')('sleep') }, { label: 'Shut down', danger: true, onclick: () => mTell('menu')('shutdown') }] },
          { label: 'Show in', icon: 'grid', items: [{ label: 'Kitchen', onclick: () => mTell('menu')('kitchen') }, { label: 'Office', items: [{ label: 'Desk', onclick: () => mTell('menu')('desk') }, { label: 'Shelf', onclick: () => mTell('menu')('shelf') }] }] },
          { label: 'Notifications', checked: true, onclick: mTell('checked') }, '-',
          { label: 'Remove', icon: 'trash', danger: true, onclick: () => mTell('menu')('remove') }, { label: 'Can’t do this', disabled: true }]),
        ui.menu('', [{ label: 'Edit', icon: 'pencil', onclick: () => mTell('more')('edit') }, { label: 'Copy', icon: 'copy', onclick: () => mTell('more')('copy') }], { title: 'More' })),
      ui.row(ui.splitButton('Restart', () => mTell('split')('restart'), [{ label: 'Restart in 5 min', onclick: () => mTell('split')('later') }, { label: 'Shut down', danger: true, onclick: () => mTell('split')('shutdown') }], { icon: 'refresh' }),
        ui.splitButton('Save', () => mTell('split')('save'), [{ label: 'Save as copy', onclick: () => mTell('split')('copy') }], { kind: 'primary' })),
      mSaid),
    demo('Tips and tooltips', "ui.field(['Every', ui.tip('How often it checks')], control)\nui.tooltip(element, 'Restart the service')",
      ui.field(['Check every ', ui.tip('How often the module asks the device for new values. Shorter is fresher but busier.')], ui.input(30, null, { type: 'number', unit: 's', label: 'Check every' })),
      ui.spread(ui.text('Hover or focus these'), ui.row(...[['refresh', 'Restart the service'], ['power', 'Shut down'], ['trash', 'Remove']].map(([i, t]) => ui.tooltip(ui.button('', null, { icon: i, title: t }), t))))),
    demo('Tabs', "ui.col(status, ui.tabs([{ label: 'Now', content },\n  { label: 'History', content: () => build() }]))  // status stays",
      ui.indicator('good', { label: 'desk · online, shown on every page' }),
      ui.tabs([
        { label: 'Now', icon: 'activity', content: ui.col(ui.bar(42, { label: 'CPU', warn: 70, bad: 90 }), ui.bar(61, { label: 'Memory' })) },
        { label: 'History', icon: 'clock', content: () => ui.chart(hour.slice(-30), { x: 't', series: [{ key: 'cpu', label: 'CPU' }], unit: '%', height: 110, label: 'CPU' }) },
        { label: 'Settings', icon: 'sliders', content: ui.col(ui.toggle('Notify me', true), ui.field('Name', ui.input('desk', null, { label: 'Name' }))) },
      ], { label: 'desk' })),
    demo('Spinners', "ui.spinner()  ui.spinner('Loading', { kind: 'dots' })\nui.spinner('Loading', { kind: 'spokes', size: 32 })\nui.bar(null)  // busy bar",
      ui.row({ gap: 24 }, ui.spinner(), ui.spinner('Loading', { kind: 'dots' }), ui.spinner('Loading', { kind: 'spokes' }),
        ui.spinner('Loading', { size: 32 }), ui.spinner('Loading', { kind: 'dots', size: 32 }), ui.spinner('Loading', { kind: 'spokes', size: 32 })),
      ui.bar(null, { label: 'Updating…' })),
    demo('Color', "ui.colorPicker('#3b6cf6', c => …, { swatches })\nui.colorPicker(c, fn, { inline: true })",
      ui.field('Light color', ui.colorPicker('#ff8a4c', pTell('color'), { label: 'Light color', swatches: ['#ff8a4c', '#ffd27a', '#ffffff', '#7c9cff', '#4ade80', '#f87171'] })),
      ui.colorPicker('#7c9cff', pTell('inline'), { inline: true, live: true }), pSaid),
    demo('2D pad', "ui.pad({ x: 50, y: 70 }, p => …, { x: { label: 'Warmth', unit: '%' }, y: {…} })\nui.pad(points, list => …, { curve: true,\n  x: { min: 20, max: 90, unit: '°C' } })  // drag or arrow keys",
      ui.pad({ x: 35, y: 70 }, pTell('pad'), { x: { label: 'Warmth', unit: '%' }, y: { label: 'Brightness', unit: '%' }, height: 150, label: 'Light' }),
      ui.text('Fan curve: temperature → fan speed', { muted: true, size: 'sm' }),
      ui.pad([{ x: 30, y: 20 }, { x: 50, y: 30 }, { x: 65, y: 55 }, { x: 80, y: 100 }], pTell('curve'), { curve: true, x: { min: 20, max: 90, label: 'Temperature', unit: '°C' }, y: { label: 'Fan', unit: '%' }, height: 160, label: 'Fan curve' })),
    demo('Text boxes', "ui.textarea('', text => …, { rows: 3 })\nui.output(text)  // then .push(line); read-only, copy button",
      ui.field('Note', ui.textarea('', wTell('textarea'), { rows: 3, placeholder: 'Write something', label: 'Note' })),
      logBox, ui.row(ui.button('Add a line', () => logBox.push(`${new Date().toLocaleTimeString()} hello`), { small: true }), ui.text('Live data adds lines too', { muted: true, size: 'sm' })), wSaid),
    demo('Wheels and time', "ui.wheel(['Off', 'Low', 'Medium', 'High'], 'Low', v => …)\nui.timePicker('07:30', t => …, { step: 5 })\nui.timePicker(t, fn, { inline: true, seconds: true })",
      ui.row({ gap: 20 }, ui.wheel(['Off', 'Low', 'Medium', 'High', 'Turbo'], 'Medium', wTell('wheel'), { label: 'Fan', rows: 5 }),
        ui.timePicker('07:30:00', wTell('time'), { inline: true, seconds: true })),
      ui.field('Wake at', ui.timePicker('07:30', wTell('timePicker'), { step: 5, label: 'Wake at' })),
      ui.field('Birthday (wheels)', ui.datePicker('1990-04-12', wTell('date'), { wheel: true, label: 'Birthday' }))),
    demo('Calendar', "ui.datePicker('2026-11-12', d => …)  // a field\nui.calendar(day, fn, { marks: { '2026-11-14': 'warn' } })",
      ui.field('Run on', ui.datePicker(null, wTell('datePicker'), { label: 'Run on' })),
      ui.calendar(new Date().toISOString().slice(0, 10), wTell('calendar'), { marks: Object.fromEntries([2, 5, 9].map((n, i) => { const d = new Date(); d.setDate(d.getDate() + n); return [d.toISOString().slice(0, 10), ['accent', 'warn', 'good'][i]]; })) })),
    demo('Carousel', "ui.carousel([el, el, el], { auto: 6000 })  // swipe, arrows, dots, keys",
      ui.carousel([slide('sun', 'Rome', '14° · clear', 35), slide('cloud', 'London', '9° · cloudy', 210), slide('bolt', 'Solar', '3.4 kWh today', 140), slide('server', 'nas', '6.9 of 8 TB', 260), slide('home', 'Home', 'All doors locked', 330)], { label: 'Highlights' })),
    demo('Image', "ui.image(url, { caption, refresh: 10 })  // click to zoom",
      ui.image(picture, { alt: 'Hills at sunset', caption: 'Camera · front garden' }),
      ui.grid(2, ui.image('/no-such-picture.jpg', { alt: 'Missing', ratio: '4 / 3' }), ui.image('', { ratio: '4 / 3' }))),
    demo('Files', "ui.upload(files => send(files), { accept: '.json', hint })\nui.upload(fn, { compact: true })\nui.download('Export', () => data, { filename: 'rules.json' })",
      ui.upload(files => (fTell('upload')(files.map(f => f.name)), wait(1500)), { hint: 'JSON or YAML, up to 1 MB', accept: '.json,.yaml,.yml' }),
      ui.upload(files => fTell('compact')(files.map(f => f.name)), { compact: true, multiple: true, label: 'Choose files' }),
      ui.row(ui.download('Export rules', () => ({ rules: ['every 30m: press server/desk-power wake'] }), { filename: 'rules.json', type: 'application/json' }), ui.download('Save log', () => logBox.textContent, { filename: 'log.txt', small: true })),
      fSaid),
    demo('List', "ui.list([{ label: 'desk', sub: 'Fedora', tone: 'good', value: '23 %', onclick }])",
      ui.list([{ label: 'desk', sub: 'Fedora 45 · agent 1.4', tone: 'good', value: '23 %', onclick: () => ui.toast('desk') },
        { label: 'nas', sub: 'Debian 13', tone: 'warn', value: ui.badge('Disk 94 %', 'warn') },
        { label: 'laptop', sub: 'Last seen 2 h ago', tone: false, value: 'Offline' },
        { label: 'Backups', icon: 'disk', sub: 'Every night at 03:00', onclick: () => ui.toast('Backups') }, 'Just text'])),
    demo('Progress steps', "ui.steps(['Download', 'Verify', 'Install'], 1)\nsteps.set(2)  steps.set(2, { failed: true })",
      progress,
      ui.row(ui.button('Next', () => progress.set(stepAt = Math.min(stepNames.length, stepAt + 1)), { small: true }),
        ui.button('Fail', () => progress.set(stepAt, { failed: true }), { small: true, kind: 'danger' }),
        ui.button('Reset', () => progress.set(stepAt = 0), { small: true, kind: 'ghost' }))),
    demo('Toasts and alerts', "ui.toast('Saved', { tone: 'good' })\nui.toast(text, { action: { label: 'Undo', onclick } })\nui.alert(text, { tone: 'bad', title, actions, onclose })",
      ui.row(ui.button('Toast', () => ui.toast('Dashboard saved'), { small: true }), ui.button('Good', () => ui.toast('Backup finished', { tone: 'good' }), { small: true }),
        ui.button('Problem', () => ui.toast('desk went offline', { tone: 'bad' }), { small: true }),
        ui.button('With undo', () => ui.toast('Widget removed', { action: { label: 'Undo', onclick: () => ui.toast('Put back', { tone: 'good' }) } }), { small: true })),
      notice, ui.alert('The weather source can’t reach Open-Meteo.', { tone: 'bad', title: 'Weather is failing' }),
      ui.alert('Rules run in the server’s time zone, Europe/Rome.', { tone: 'accent' })),
    demo('Browser window', "ui.browser('http://192.168.1.1')  // many public sites refuse",
      ui.input('', u => page.set(u), { placeholder: 'https://… then Enter', label: 'Address' }), page),
    demo('Layout and feedback', "ui.spread(a, b)  ui.row(…)  ui.col(…)  ui.grid(3, …)\nui.spinner()  ui.empty('No data yet')",
      ui.spread(ui.text('Download'), ui.text('42.1 Mb/s', { weight: 600 })),
      ui.spread(ui.text('Upload'), ui.text('3.2 Mb/s', { weight: 600 })),
      ui.divider(),
      ui.row(ui.spinner(), ui.text('Loading…', { muted: true })),
      ui.empty('No data yet. It shows up as soon as the module sends some.')),
    h('section', { class: 'demo wide' }, ui.label('Icons'), h('div', { class: 'icons' }, icons), h('code', {}, "ui.icon('power', 20)  ·  ui.indicator('good', { shape: 'icon', icon: 'power' })  ·  ui.button('', fn, { icon: 'trash', title: 'Delete' })"))));
