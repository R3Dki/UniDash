// UniDash's standard UI elements. Widgets build their inputs and outputs from these, so every widget looks
// and behaves the same and follows the dashboard's style (colors, corners, font) by itself.
//
//   import * as ui from '/static/ui.js';
//   const cpu = ui.bar(0, { label: 'CPU', warn: 70, bad: 90 });
//   cpu.set(42);                       // outputs update in place as data arrives
//   ui.toggle('Lights', true, on => this.act(on ? 'on' : 'off'));   // inputs call back with the new value
//
// Every element is a plain DOM element. Inputs have set(v) and a value property; set() doesn't call back.
// Colors come in tones: accent, good, warn, bad, neutral and off. /static/ui.html shows them all.

// h('a', {href, onclick}, 'text', child, [more]) builds an element.
export function h(tag, attrs = {}, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (v == null || v === false && k !== 'spellcheck') continue; // spellcheck: false turns it off
    if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'class') el.className = v;
    else if (k in el && k !== 'list') el[k] = v;
    else el.setAttribute(k, v === true ? '' : v);
  }
  el.append(...kids.flat(Infinity).filter(k => k != null && k !== false));
  return el;
}

export function addStyle(css) {
  document.head.append(h('style', {}, css));
}

const svg = (tag, attrs = {}) => {
  const el = document.createElementNS('http://www.w3.org/2000/svg', tag);
  for (const [k, v] of Object.entries(attrs)) if (v != null) el.setAttribute(k, v);
  return el;
};

export const ICONS = {
  menu: '<path d="M4 6h16M4 12h16M4 18h16"/>',
  x: '<path d="M18 6 6 18M6 6l12 12"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  minus: '<path d="M5 12h14"/>',
  check: '<path d="M20 6 9 17l-5-5"/>',
  'chevron-down': '<path d="m6 9 6 6 6-6"/>',
  'chevron-up': '<path d="m18 15-6-6-6 6"/>',
  'chevron-right': '<path d="m9 18 6-6-6-6"/>',
  'arrow-up': '<path d="M12 19V5M5 12l7-7 7 7"/>',
  'arrow-down': '<path d="M12 5v14M19 12l-7 7-7-7"/>',
  pencil: '<path d="M12 20h9"/><path d="M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4Z"/>',
  trash: '<path d="M3 6h18M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/>',
  grid: '<rect x="3" y="3" width="7" height="7" rx="1"/><rect x="14" y="3" width="7" height="7" rx="1"/><rect x="3" y="14" width="7" height="7" rx="1"/><rect x="14" y="14" width="7" height="7" rx="1"/>',
  grip: '<circle cx="9" cy="6" r="1"/><circle cx="15" cy="6" r="1"/><circle cx="9" cy="12" r="1"/><circle cx="15" cy="12" r="1"/><circle cx="9" cy="18" r="1"/><circle cx="15" cy="18" r="1"/>',
  refresh: '<path d="M21 12a9 9 0 1 1-3-6.7L21 8"/><path d="M21 3v5h-5"/>',
  resize: '<path d="M21 11v10H11"/>',
  maximize: '<path d="M15 3h6v6M9 21H3v-6M21 3l-7 7M3 21l7-7"/>',
  search: '<circle cx="11" cy="11" r="7"/><path d="m20 20-3.5-3.5"/>',
  sliders: '<path d="M4 21v-7M4 10V3M12 21v-9M12 8V3M20 21v-5M20 12V3M1 14h6M9 8h6M17 16h6"/>',
  server: '<rect x="3" y="3" width="18" height="8" rx="2"/><rect x="3" y="13" width="18" height="8" rx="2"/><path d="M7 7h.01M7 17h.01"/>',
  cpu: '<rect x="5" y="5" width="14" height="14" rx="2"/><path d="M9 9h6v6H9zM9 2v3M15 2v3M9 19v3M15 19v3M2 9h3M2 15h3M19 9h3M19 15h3"/>',
  disk: '<path d="M22 12H2M5.5 5.1 2 12v6a2 2 0 0 0 2 2h16a2 2 0 0 0 2-2v-6l-3.5-6.9A2 2 0 0 0 16.8 4H7.2a2 2 0 0 0-1.7 1.1ZM6 16h.01M10 16h.01"/>',
  wifi: '<path d="M5 12.6a10 10 0 0 1 14 0M8.5 16.1a5 5 0 0 1 7 0M2 8.8a15 15 0 0 1 20 0M12 20h.01"/>',
  activity: '<path d="M22 12h-4l-3 9L9 3l-3 9H2"/>',
  power: '<path d="M12 2v10"/><path d="M18.4 6.6a9 9 0 1 1-12.8 0"/>',
  bolt: '<path d="M13 2 3 14h9l-1 8 10-12h-9l1-8Z"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/>',
  cloud: '<path d="M17.5 19H9a7 7 0 1 1 6.7-9h1.8a4.5 4.5 0 1 1 0 9Z"/>',
  thermometer: '<path d="M14 4v10.5a4 4 0 1 1-4 0V4a2 2 0 0 1 4 0Z"/>',
  clock: '<circle cx="12" cy="12" r="10"/><path d="M12 6v6l4 2"/>',
  bell: '<path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.9 1.9 0 0 0 3.4 0"/>',
  star: '<path d="m12 3 2.8 5.7 6.2.9-4.5 4.4 1.1 6.2-5.6-2.9-5.6 2.9 1.1-6.2L3 9.6l6.2-.9z"/>',
  lock: '<rect x="4" y="11" width="16" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/>',
  home: '<path d="m3 10 9-7 9 7v10a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1Z"/>',
  play: '<path d="M7 4v16l13-8Z"/>',
  pause: '<rect x="6" y="4" width="4" height="16" rx="1"/><rect x="14" y="4" width="4" height="16" rx="1"/>',
  stop: '<rect x="5" y="5" width="14" height="14" rx="2"/>',
  info: '<circle cx="12" cy="12" r="10"/><path d="M12 16v-4M12 8h.01"/>',
  alert: '<path d="M10.3 3.9 1.8 18a2 2 0 0 0 1.7 3h17a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z"/><path d="M12 9v4M12 17h.01"/>',
  'check-circle': '<circle cx="12" cy="12" r="10"/><path d="m9 12 2 2 4-4"/>',
  'x-circle': '<circle cx="12" cy="12" r="10"/><path d="m15 9-6 6M9 9l6 6"/>',
  logout: '<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9"/>',
  chat: '<path d="M21 12a8 8 0 0 1-11.6 7.1L4 20l1-4.6A8 8 0 1 1 21 12Z"/>',
  login: '<path d="M15 3h4a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2h-4M10 17l5-5-5-5M15 12H3"/>',
  'chevron-left': '<path d="m15 18-6-6 6-6"/>',
  more: '<circle cx="5" cy="12" r="1"/><circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/>',
  help: '<circle cx="12" cy="12" r="10"/><path d="M9.1 9a3 3 0 0 1 5.8 1c0 2-3 3-3 3M12 17h.01"/>',
  calendar: '<rect x="3" y="4" width="18" height="18" rx="2"/><path d="M16 2v4M8 2v4M3 10h18"/>',
  upload: '<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4M17 8l-5-5-5 5M12 3v12"/>',
  download: '<path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4M7 10l5 5 5-5M12 15V3"/>',
  file: '<path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8Z"/><path d="M14 2v6h6"/>',
  copy: '<rect x="9" y="9" width="13" height="13" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/>',
  terminal: '<rect x="2" y="3" width="20" height="18" rx="2"/><path d="m6 9 4 3-4 3M12 15h6"/>',
  external: '<path d="M15 3h6v6M10 14 21 3M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>',
  image: '<rect x="3" y="3" width="18" height="18" rx="2"/><circle cx="9" cy="9" r="2"/><path d="m21 15-5-5L5 21"/>',
  mic: '<rect x="9" y="2" width="6" height="12" rx="3"/><path d="M19 10v1a7 7 0 0 1-14 0v-1M12 18v4"/>',
  'mic-off': '<path d="m2 2 20 20M15 9.3V5a3 3 0 0 0-5.7-1.3M9 9v2a3 3 0 0 0 5.1 2.1M19 10v1a7 7 0 0 1-1.1 3.8M5 10v1a7 7 0 0 0 11.6 5.3M12 18v4"/>',

  // Devices, as they look; a -net name is the same device as a network diagram draws it.
  router: '<rect x="2" y="13" width="20" height="7" rx="2"/><path d="m6.5 13-1-9M17.5 13l1-9M6 16.5h.01M9 16.5h.01M12 16.5h.01M15 16.5h3"/>',
  'router-net': '<circle cx="12" cy="12" r="10"/><path d="M13.5 10.5 17 7M14 7h3v3M10.5 13.5 7 17M10 17H7v-3M7 7l3.5 3.5M7.5 10.5h3v-3M17 17l-3.5-3.5M16.5 13.5h-3v3"/>',
  'access-point': '<rect x="4" y="14" width="16" height="5.5" rx="2.75"/><path d="M12 16.75h.01M8.5 10.5a5 5 0 0 1 7 0M5.5 7.5a9.2 9.2 0 0 1 13 0"/>',
  'access-point-net': '<rect x="8.5" y="9" width="7" height="6" rx="1"/><path d="M5.5 8.5a5 5 0 0 0 0 7M18.5 8.5a5 5 0 0 1 0 7M3 6a9 9 0 0 0 0 12M21 6a9 9 0 0 1 0 12"/>',
  firewall: '<path d="M12 2.5 4 5.5v6c0 5 3.4 8.6 8 10 4.6-1.4 8-5 8-10v-6Z"/><path d="M4 10h16M5 15h14M12 4v6M8.5 10v5M15.5 10v5M12 15v5"/>',
  'firewall-net': '<rect x="2" y="4" width="20" height="16" rx="1.5"/><path d="M2 9.5h20M2 14.5h20M12 4v5.5M7 9.5v5M17 9.5v5M12 14.5V20"/>',
  switch: '<rect x="2" y="5" width="20" height="9" rx="2"/><path d="M6 9.5h.01M9.5 9.5h.01M13 9.5h.01M16.5 9.5h2M6 14v5M9.5 14v3M13 14v6M16.5 14v4"/>',
  'switch-net': '<rect x="2" y="4" width="20" height="16" rx="2"/><path d="M6 9.5h11.5M15.5 7.5l2 2-2 2M18 14.5H6.5M8.5 12.5l-2 2 2 2"/>',
  'switch-l3-net': '<rect x="3" y="3" width="18" height="18" rx="2"/><path d="M12 9.5v-3M10 8.5l2-2 2 2M12 14.5v3M10 15.5l2 2 2-2M9.5 12h-3M8.5 10l-2 2 2 2M14.5 12h3M15.5 10l2 2-2 2"/>',
  modem: '<rect x="2" y="12" width="20" height="8" rx="2"/><path d="M6 16h.01M9 16h.01M12 16h.01M4 6.5c1.3-2 2.7-2 4 0s2.7 2 4 0 2.7-2 4 0 2.7 2 4 0"/>',
  'modem-net': '<rect x="2" y="5" width="20" height="14" rx="2"/><path d="M5 12c1.2-2.5 2.3-2.5 3.5 0s2.3 2.5 3.5 0 2.3-2.5 3.5 0 2.3 2.5 3.5 0"/>',
  repeater: '<rect x="7" y="10" width="10" height="9" rx="2"/><path d="M10 19v3M14 19v3M12 14.5h.01M9.5 6.5a3.6 3.6 0 0 1 5 0M7 3.8a7 7 0 0 1 10 0"/>',
  'repeater-net': '<path d="M2 12h5M17 12h5M7 5.5v13L17 12Z"/>',
  gateway: '<rect x="3" y="15" width="18" height="6" rx="2"/><circle cx="12" cy="7.5" r="5"/><path d="M7 18h.01M10 18h.01M7 7.5h10M12 2.5c-1.6 1.4-2.4 3.1-2.4 5s.8 3.6 2.4 5c1.6-1.4 2.4-3.1 2.4-5s-.8-3.6-2.4-5ZM12 12.5V15"/>',
  'gateway-net': '<path d="M6 21V10a6 6 0 0 1 12 0v11M3 21h18M2 14h12M11 11l3 3-3 3"/>',
  'bridge-router': '<rect x="2" y="13" width="20" height="7" rx="2"/><path d="M6 16.5h.01M9 16.5h.01M12 16.5h.01M15 16.5h3M4 7h16M7 4 4 7l3 3M17 4l3 3-3 3"/>',
  'bridge-router-net': '<circle cx="12" cy="12" r="10"/><path d="M6 12h12M8 10l-2 2 2 2M16 10l2 2-2 2M8.5 5.5l2 2M13.5 16.5l2 2M15.5 5.5l-2 2M10.5 16.5l-2 2"/>',
  'load-balancer': '<path d="M12 3v17M7 21h10M4 7h16M2 14l3-7 3 7a3 3 0 0 1-6 0ZM16 14l3-7 3 7a3 3 0 0 1-6 0Z"/>',
  'load-balancer-net': '<path d="M2 12h6M8 6v12M8 6h12M8 12h12M8 18h12M18 4l2 2-2 2M18 10l2 2-2 2M18 16l2 2-2 2"/>',
  nic: '<path d="M3 3h3v18M6 6h14a1 1 0 0 1 1 1v8a1 1 0 0 1-1 1H6M9 16v3h8v-3"/><rect x="13" y="8.5" width="4.5" height="4.5" rx=".5"/><path d="M3 9.5h3M3 12.5h3"/>',
  'nic-net': '<rect x="3" y="3" width="18" height="18" rx="2"/><path d="M7 17v-7h2V7h6v3h2v7Z"/>',
  'server-tower': '<rect x="6" y="2" width="12" height="20" rx="2"/><path d="M9.5 6h5M9.5 9.5h5M12 17h.01"/>',
  nas: '<rect x="4" y="3" width="16" height="18" rx="2"/><rect x="7" y="6" width="4" height="9" rx="1"/><rect x="13" y="6" width="4" height="9" rx="1"/><path d="M8 18h.01M11 18h.01"/>',
  'nas-net': '<ellipse cx="12" cy="5" rx="7" ry="2.5"/><path d="M5 5v7c0 1.4 3.1 2.5 7 2.5s7-1.1 7-2.5V5M5 8.5c0 1.4 3.1 2.5 7 2.5s7-1.1 7-2.5M12 14.5V20M3 20h18"/>',
  database: '<ellipse cx="12" cy="5" rx="9" ry="3"/><path d="M3 5v14c0 1.7 4 3 9 3s9-1.3 9-3V5M3 12c0 1.7 4 3 9 3s9-1.3 9-3"/>',
  rack: '<rect x="4" y="2" width="16" height="20" rx="1.5"/><path d="M4 8h16M4 14h16M7 5h.01M7 11h.01M7 17h.01M10 5h7M10 11h7M10 17h7"/>',
  ups: '<rect x="6" y="2" width="12" height="20" rx="2"/><rect x="9" y="5" width="6" height="3" rx=".5"/><path d="M13 11l-3 4h4l-3 4"/>',
  'ups-net': '<rect x="2" y="7" width="17" height="10" rx="2"/><path d="M22 10.5v3M11.5 9 9 12h3.5L10 15"/>',
  container: '<rect x="2" y="6" width="20" height="12" rx="1"/><path d="M6 9v6M10 9v6M14 9v6M18 9v6"/>',
  'container-net': '<path d="M12 2 3 7v10l9 5 9-5V7ZM3 7l9 5 9-5M12 12v10"/>',
  vm: '<path d="M7 7V5a2 2 0 0 1 2-2h11a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2h-3"/><rect x="2" y="8" width="15" height="13" rx="2"/><path d="M2 12h15"/>',
  'vm-net': '<rect x="3" y="3" width="18" height="8" rx="2" stroke-dasharray="2 3.5"/><rect x="3" y="13" width="18" height="8" rx="2" stroke-dasharray="2 3.5"/><path d="M7 7h.01M7 17h.01"/>',
  'log-aggregator': '<rect x="3" y="3" width="18" height="18" rx="2"/><path d="M7 8h.01M10 8h7M7 12h.01M10 12h5M7 16h.01M10 16h6"/>',
  'log-aggregator-net': '<path d="M2 5l8 7M2 12h10M2 19l8-7"/><ellipse cx="17" cy="7" rx="5" ry="2"/><path d="M12 7v10c0 1.1 2.2 2 5 2s5-.9 5-2V7"/>',
  desktop: '<rect x="2" y="4" width="13" height="10" rx="1.5"/><path d="M8.5 14v6M5.5 20h6"/><rect x="17" y="4" width="5" height="16" rx="1"/><path d="M19.5 7.5h.01M19.5 16.5h.01"/>',
  monitor: '<rect x="2" y="3" width="20" height="14" rx="2"/><path d="M12 17v4M8 21h8"/>',
  laptop: '<rect x="4" y="4" width="16" height="11" rx="1.5"/><path d="M4 15 2 19.5h20L20 15"/>',
  'thin-client': '<rect x="2" y="4" width="13" height="10" rx="1.5"/><path d="M8.5 14v6M5.5 20h6M17.5 20h4"/><rect x="18" y="9" width="3" height="9" rx="1"/>',
  tablet: '<rect x="3.5" y="2" width="17" height="20" rx="2.5"/><path d="M12 18.5h.01"/>',
  smartphone: '<rect x="6" y="2" width="12" height="20" rx="2.5"/><path d="M10.5 5h3M12 18.5h.01"/>',
  'voip-phone': '<rect x="2" y="3" width="5" height="18" rx="2.5"/><rect x="9" y="3" width="13" height="18" rx="2"/><rect x="12" y="6" width="7" height="4" rx="1"/><path d="M12.5 14h.01M15.5 14h.01M18.5 14h.01M12.5 17.5h.01M15.5 17.5h.01M18.5 17.5h.01"/>',
  phone: '<path d="M5 3h3l2 5-2.5 1.5a11 11 0 0 0 7 7L16 14l5 2v3a2 2 0 0 1-2 2A17 17 0 0 1 3 5a2 2 0 0 1 2-2"/>',
  printer: '<path d="M7 9V3h10v6M7 17H4a2 2 0 0 1-2-2v-4a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2v4a2 2 0 0 1-2 2h-3M18 12h.01"/><rect x="7" y="14" width="10" height="7" rx="1"/>',
  camera: '<path d="M2 6.5 16 4l1.5 7L3.5 13.5Z"/><path d="M10 12.2V17h8M20 14v6M6 9h.01"/>',
  'camera-dome': '<path d="M3 5h18M5 5v3a7 7 0 0 0 14 0V5"/><circle cx="12" cy="10" r="2"/>',
  sbc: '<rect x="2" y="4" width="20" height="16" rx="2"/><path d="M6 7.5h.01M8.5 7.5h.01M11 7.5h.01M13.5 7.5h.01M16 7.5h.01M22 11.5h-5v5h5"/><rect x="6" y="11" width="6" height="6" rx="1"/>',
  tv: '<rect x="2" y="7" width="20" height="13" rx="2"/><path d="m7 2 5 5 5-5"/>',
  globe: '<circle cx="12" cy="12" r="10"/><path d="M2 12h20M3.4 7h17.2M3.4 17h17.2M12 2c-2.7 2.7-4 6-4 10s1.3 7.3 4 10c2.7-2.7 4-6 4-10s-1.3-7.3-4-10Z"/>', // the internet, as a wireframe globe
  antenna: '<path d="M12 10 7 22M12 10l5 12M8.6 18h6.8M8 4a6 6 0 0 0 0 8M16 4a6 6 0 0 1 0 8M5 1.5a10 10 0 0 0 0 13M19 1.5a10 10 0 0 1 0 13M12 8h.01"/>',
  memory: '<rect x="2" y="6" width="20" height="10" rx="1"/><path d="M6 9.5v3M10 9.5v3M14 9.5v3M18 9.5v3M5 16v3M8 16v3M11 16v3M14 16v3M17 16v3M20 16v3"/>',
};

// icon('pencil', 14) is one of the line icons in ICONS, drawn in the current text color.
export function icon(name, size = 16) {
  const s = svg('svg', { viewBox: '0 0 24 24', width: size, height: size, class: 'ic', 'aria-hidden': 'true' });
  s.innerHTML = ICONS[name] || '';
  return s;
}

// fill colors a range input's track up to its value (style.css reads --p). Inputs get it as they move.
export function fill(r) {
  const min = +r.min || 0, max = r.max === '' ? 100 : +r.max;
  r.style.setProperty('--p', ((r.value - min) / (max - min || 1)) * 100 + '%');
}
addEventListener('input', e => e.target.type === 'range' && fill(e.target), true);

// Style presets: every color of the theme at once. glow and base are the background's two colors.
export const PRESETS = {
  Midnight: { base: '#0a0d14', glow: '#1f2b47', cardColor: '#121826', text: '#e9edf5', accent: '#7c9cff', good: '#4ade80', warn: '#fbbf24', bad: '#f87171' },
  Daylight: { base: '#eef1f7', glow: '#ffffff', cardColor: '#ffffff', text: '#1a2130', accent: '#3b6cf6', good: '#16a34a', warn: '#d97706', bad: '#dc2626' },
  Ember: { base: '#140d0a', glow: '#43210f', cardColor: '#1e1512', text: '#f5ebe6', accent: '#ff8a4c', good: '#86efac', warn: '#fbbf24', bad: '#fb7185' },
  Forest: { base: '#0b120f', glow: '#1d3a2c', cardColor: '#121c17', text: '#e6f0ea', accent: '#5eead4', good: '#86efac', warn: '#fbbf24', bad: '#fca5a5' },
  Mono: { base: '#0c0c0c', glow: '#2a2a2a', cardColor: '#171717', text: '#f2f2f2', accent: '#f2f2f2', good: '#d4d4d4', warn: '#e5e5e5', bad: '#a3a3a3' },
};

// ---- helpers

// format shows a number with a unit: format(11.24, { unit: 'GB' }) is "11.2 GB", format(23, { unit: '%' }) is "23%".
// digits defaults to none for whole numbers and 100 or more, one decimal otherwise. Missing values are "—".
export function format(v, { digits, unit = '' } = {}) {
  if (v == null || v === '' || typeof v === 'number' && !Number.isFinite(v)) return '—';
  if (typeof v === 'number') {
    const d = digits ?? (Number.isInteger(v) || Math.abs(v) >= 100 ? 0 : 1);
    v = v.toLocaleString(undefined, { minimumFractionDigits: d, maximumFractionDigits: d });
  }
  return unit ? v + (/^[%°]/.test(unit) ? '' : ' ') + unit : String(v);
}

// level is the tone a value has passed: 'bad' past bad, 'warn' past warn, else undefined. Higher is worse,
// unless bad is set below warn, like a battery: level(12, { warn: 30, bad: 15 }) is 'bad'.
export function level(v, { warn, bad } = {}) {
  if (v == null || !Number.isFinite(+v)) return undefined;
  const up = !(warn != null && bad != null && bad < warn);
  const past = t => t != null && (up ? v >= t : v <= t);
  return past(bad) ? 'bad' : past(warn) ? 'warn' : undefined;
}

const setTone = (el, t) => t ? (el.dataset.tone = t) : delete el.dataset.tone;
const isOpts = x => x && typeof x === 'object' && !(x instanceof Node) && !Array.isArray(x);
// choices turns ['a', 'b'], [['a', 'A'], ['b', 'B']] or [{ value, label, icon }] into [value, text, icon].
const choices = list => (list || []).map(o => Array.isArray(o) ? o : isOpts(o) ? [o.value, o.label ?? o.value, o.icon] : [o, o]);
const same = (a, b) => String(a) === String(b);
let uid = 0;

// wire gives an element a value property and set(v), which returns the element.
function wire(el, get, set) {
  Object.defineProperty(el, 'value', { get, set, configurable: true });
  el.set = v => {
    set(v);
    return el;
  };
  return el;
}

// wheelSteps calls fn(1) for each notch of the mouse wheel rolled up over el and fn(-1) for each one down (a
// touchpad: every 100px of scrolling). While the page scrolls under the mouse it leaves the wheel to the page,
// so a control passing under the pointer doesn't stop the page.
let pageScrolled = 0;
addEventListener('scroll', e => e.target.closest?.('.ui-wheel, .ui-carousel') || (pageScrolled = performance.now()), { capture: true, passive: true });
function wheelSteps(el, fn) {
  let sum = 0, last = 0;
  el.addEventListener('wheel', e => {
    const now = performance.now();
    if (e.ctrlKey || now - pageScrolled < 400 && now - last > 400) return; // ctrl: zooming the page
    let d = Math.abs(e.deltaY) >= Math.abs(e.deltaX) ? e.deltaY : e.deltaX;
    if (!d) return;
    e.preventDefault();
    if (e.deltaMode) d *= e.deltaMode === 1 ? 40 : 400; // lines or pages
    if (now - last > 250) sum = 0;
    last = now;
    if (Math.abs(d) >= 40) return void fn(d < 0 ? 1 : -1); // a notch
    sum += d;
    if (Math.abs(sum) < 100) return;
    fn(sum < 0 ? 1 : -1);
    sum = 0;
  }, { passive: false });
}

const still = () => matchMedia('(prefers-reduced-motion: reduce)').matches;

// leave takes el off the page once it has finished going: a closed dialog or popover fades out (style.css), and
// anything else gets the class leaving for its way out.
export function leave(el, ms = 220) {
  if (!el) return;
  if (still()) ms = 0;
  const open = () => el.open || el.matches?.(':popover-open');
  if (!(el instanceof HTMLDialogElement) && el.popover == null) el.classList.add('leaving');
  setTimeout(() => open() || el.remove(), ms);
}

// ---- layout and text

// col(...kids) stacks them, row(...kids) puts them side by side (wrapping), spread(...kids) pushes them to
// both ends, like a name and its value. Pass { gap: 4 } first to change the spacing in pixels.
const layout = cls => (...kids) => {
  const o = isOpts(kids[0]) ? kids.shift() : {};
  return h('div', { class: cls, style: o.gap != null ? `gap: ${o.gap}px` : null }, kids);
};
export const col = layout('ui-col');
export const row = layout('ui-row');
export const spread = layout('ui-spread');
// grid(3, ...kids) lays them out in 3 equal columns.
export const grid = (n, ...kids) => h('div', { class: 'ui-grid', style: `--n: ${n}` }, kids);
export const divider = () => h('hr', { class: 'ui-divider' });

// label is a small uppercase caption, like a widget's title.
export const label = (text, ic) => h('span', { class: 'ui-label' }, ic && icon(ic, 12), text);

// text is a line of text: size sm, md, lg or xl; tone colors it; muted dims it; mono uses the monospace font.
export function text(content, { size, tone, muted, mono, weight } = {}) {
  const el = h('span', { class: ['ui-text', muted && 'muted', mono && 'mono'].filter(Boolean).join(' '), 'data-size': size, style: weight ? `font-weight: ${weight}` : null });
  setTone(el, tone);
  el.set = (v, t) => {
    el.replaceChildren(v ?? '');
    if (t !== undefined) setTone(el, t);
    return el;
  };
  return el.set(content);
}

// field puts a label above a control, with an optional hint below.
export const field = (label, control, hint) => h('label', { class: 'ui-field' }, h('span', {}, label), control, hint && h('small', {}, hint));

// ---- inputs

// button runs onclick. kind is primary, danger, ghost or soft; without text it's an icon button (give it a
// title). When onclick returns a promise, the button shows it's busy until it settles. confirm asks first.
export function button(text, onclick, { kind, icon: ic, title, small, disabled, confirm: ask } = {}) {
  const b = h('button', {
    type: 'button', class: [kind, small && 'small', !text && 'icon'].filter(Boolean).join(' ') || null,
    title, 'aria-label': text ? null : title, disabled,
  }, ic && icon(ic, small ? 14 : 16), text || null);
  b.addEventListener('click', async e => {
    if (!onclick || b.classList.contains('busy') || ask && !confirm(ask)) return;
    const r = onclick(e);
    if (typeof r?.then !== 'function') return;
    const spin = spinner();
    b.classList.add('busy');
    b.disabled = true;
    b.prepend(spin);
    try {
      await r;
    } catch {
      // the caller shows its own errors
    } finally {
      spin.remove();
      b.classList.remove('busy');
      b.disabled = !!disabled;
    }
  });
  return b;
}

// actions is a row of buttons for a widget's module actions, or nothing when the viewer may not use them.
// Actions that ask for confirmation are shown as dangerous.
export function actions(widget, { small } = {}) {
  const list = (widget.canControl && widget.manifest?.actions) || [];
  return list.length ? row(...list.map(a => button(a.label || a.name, () => widget.act(a.name), { small, kind: a.confirm ? 'danger' : undefined }))) : null;
}

const check = cls => (text, checked, onchange, { disabled } = {}) => {
  const input = h('input', { type: 'checkbox', class: cls, checked: !!checked, disabled, onchange: () => onchange?.(input.checked) });
  return wire(h('label', { class: 'check' }, input, text), () => input.checked, v => (input.checked = !!v));
};
// checkbox and toggle (a switch) call onchange with true or false.
export const checkbox = check(null);
export const toggle = check('switch');

// radios lets one of the options be picked; options are values, [value, text] pairs or { value, label, icon }.
// inline: false stacks them. segmented is the same as one bar of buttons.
export function radios(options, value, onchange, { label, inline = true, kind, round } = {}) {
  const name = 'ui' + ++uid, seg = kind === 'segmented', btn = seg || kind === 'buttons', inputs = [];
  const el = h('div', { class: seg ? 'seg' : btn ? 'ui-choice' + (round ? ' round' : '') : 'ui-radios' + (inline ? ' inline' : ''), role: 'radiogroup', 'aria-label': label },
    choices(options).map(([v, t, ic]) => {
      const i = h('input', { type: 'radio', name, value: v, checked: same(v, value), onchange: () => onchange?.(v) });
      inputs.push([i, v]);
      return h('label', { class: btn ? null : 'check' }, i,
        !btn ? t : round ? [h('span', { class: 'face' }, ic && icon(ic, 22)), h('small', {}, t)] : h('span', {}, ic && icon(ic, 16), t));
    }));
  return wire(el, () => inputs.find(([i]) => i.checked)?.[1], v => inputs.forEach(([i, x]) => (i.checked = same(x, v))));
}
export const segmented = (options, value, onchange, o = {}) => radios(options, value, onchange, { ...o, kind: 'segmented' });
// choice is the same as separate buttons, only one of them pressed, each with an icon ({ value, label, icon }).
// round: true makes them big round buttons with the label below, like a phone's call controls.
export const choice = (options, value, onchange, o = {}) => radios(options, value, onchange, { ...o, kind: 'buttons' });

// select is a drop-down list (combobox). onchange gets the option's value as given.
export function select(options, value, onchange, { label, placeholder, disabled } = {}) {
  const list = choices(options);
  const el = h('select', { 'aria-label': label, disabled },
    placeholder != null && h('option', { value: '', disabled: true, selected: value == null || value === '' }, placeholder),
    list.map(([v, t]) => h('option', { value: v, selected: same(v, value) }, t)));
  const pick = () => list.find(([v]) => same(v, el.options[el.selectedIndex]?.value))?.[0]; // not el.value: wire replaces it
  el.addEventListener('change', () => onchange?.(pick()));
  return wire(el, pick, v => { el.selectedIndex = list.findIndex(([x]) => same(x, v)) + (placeholder != null ? 1 : 0); });
}

// input is a text box: type text, number, password, search, email, time or date. A number box calls back
// with a number (null when empty) and can show a unit. suggestions offers values to pick while typing.
// It calls back when the value is committed (Enter or leaving it), or as you type with live: true.
export function input(value, onchange, { type = 'text', label, placeholder, unit, min, max, step, suggestions, live } = {}) {
  const id = suggestions?.length ? 'ui' + ++uid : null;
  const box = h('input', { type, value: value ?? '', placeholder, min, max, step, 'aria-label': label, list: id });
  const read = () => type === 'number' ? (box.value === '' ? null : +box.value) : box.value;
  box.addEventListener(live ? 'input' : 'change', () => onchange?.(read()));
  const el = h('span', { class: 'ui-input' }, box, unit && h('span', { class: 'unit' }, unit),
    id && h('datalist', { id }, suggestions.map(s => h('option', { value: s }))));
  el.input = box;
  return wire(el, read, v => (box.value = v ?? ''));
}

// slider picks a number between min and max and shows it with its unit.
export function slider(value, onchange, { min = 0, max = 100, step = 1, unit = '', digits, label, live = true } = {}) {
  const r = h('input', { type: 'range', min, max, step, value: value ?? min, 'aria-label': label });
  const out = h('output');
  const show = () => {
    out.textContent = format(+r.value, { unit, digits });
    fill(r);
  };
  r.addEventListener('input', () => {
    show();
    if (live) onchange?.(+r.value);
  });
  if (!live) r.addEventListener('change', () => onchange?.(+r.value));
  show();
  return wire(h('div', { class: 'ui-slider' }, r, out), () => +r.value, v => {
    r.value = v;
    show();
  });
}

// stepper is a number with − and + buttons, like a thermostat's set point.
export function stepper(value, onchange, { min = -Infinity, max = Infinity, step = 1, unit = '', digits, label } = {}) {
  let v = +value || 0;
  const out = h('output', { 'aria-live': 'polite' });
  const go = d => {
    v = Math.min(max, Math.max(min, +(v + d * step).toFixed(6)));
    show();
    onchange?.(v);
  };
  const less = button('', () => go(-1), { icon: 'minus', title: 'Less' }), more = button('', () => go(1), { icon: 'plus', title: 'More' });
  const show = () => {
    out.textContent = format(v, { unit, digits });
    less.disabled = v - step < min;
    more.disabled = v + step > max;
  };
  show();
  const el = h('div', { class: 'ui-stepper', role: 'group', 'aria-label': label }, less, out, more);
  wheelSteps(el, s => (s < 0 ? !less.disabled : !more.disabled) && go(s));
  return wire(el, () => v, x => {
    v = +x || 0;
    show();
  });
}

// ---- outputs

const toneOf = s => s === true ? 'good' : s === false || s == null ? 'off' : s;

// indicator is a status light in the state's tone, with an optional label. state is a tone, or true (good),
// false or null (off). shape is dot, square, ring, led, bar or icon (with icon: 'power'); pulse animates it.
// set(state, label) changes it.
export function indicator(state, { shape = 'dot', icon: ic, label, size, pulse } = {}) {
  const words = h('span', { class: 'label' });
  const el = h('span', { class: 'ui-ind' + (pulse ? ' pulse' : ''), 'data-shape': shape, style: size ? `--size: ${size}px` : null },
    shape === 'icon' ? icon(ic || 'info', size || 16) : h('i', { class: 'mark' }));
  el.set = (s, l) => {
    el.dataset.tone = toneOf(s);
    if (l !== undefined) words.replaceChildren(l ?? '');
    if (words.childNodes.length && !words.isConnected) el.append(words);
    words.childNodes.length ? el.removeAttribute('aria-label') : el.setAttribute('aria-label', el.dataset.tone);
    return el;
  };
  return el.set(state, label);
}

// badge is a small pill of text in a tone (with a dot), or with an icon instead of the dot.
export function badge(text, tone, { icon: ic } = {}) {
  const words = h('span', {});
  const el = h('span', { class: 'badge' + (ic ? ' has-icon' : '') }, ic && icon(ic, 12), words);
  el.set = (t, tn) => {
    words.textContent = t ?? '';
    if (tn !== undefined) setTone(el, tn);
    return el;
  };
  return el.set(text, tone);
}

// bar is a progress bar between min and max with a label and the value (or detail) beside it. It turns warn
// or bad past those levels; detail: false hides the value. A value of null shows it busy, moving.
// set(value, detail) updates it.
export function bar(value, { min = 0, max = 100, label, detail, unit = '%', digits, tone, warn, bad, thin } = {}) {
  const fillEl = h('i'), info = h('span', { class: 'v' });
  const track = h('div', { class: 'meter' + (thin ? ' thin' : ''), role: 'progressbar', 'aria-valuemin': min, 'aria-valuemax': max, 'aria-label': label }, fillEl);
  const el = h('div', { class: 'ui-bar' }, (label != null || detail != null && detail !== false) && h('div', { class: 'ui-spread' }, h('span', {}, label), info), track);
  el.set = (v, d = detail) => {
    const busy = v == null || !Number.isFinite(+v);
    track.classList.toggle('busy', busy);
    fillEl.style.width = busy ? '' : Math.min(100, Math.max(0, (v - min) / (max - min) * 100)) + '%';
    busy ? track.removeAttribute('aria-valuenow') : track.setAttribute('aria-valuenow', v);
    setTone(el, busy ? tone : level(v, { warn, bad }) || tone);
    info.textContent = d === false ? '' : d != null ? d : busy ? '' : format(+v, { unit, digits });
    return el;
  };
  return el.set(value);
}

const SERIES = ['accent', 'good', 'warn', 'bad', 'neutral'];

// stackedBar shows parts of a whole side by side in one bar, like memory by use or disk space by kind, with a legend.
// parts are { label, value, tone }; max defaults to their sum (the rest stays empty). size is the bar's thickness in
// pixels; vertical: true stands it up (height in pixels, the legend beside it); share: true adds each part's share
// of the whole to the legend. set(parts) updates it.
export function stackedBar(parts, { max, unit = '', digits, legend = true, size, vertical, height = 160, share } = {}) {
  const track = h('div', { class: 'meter ui-stack' + (vertical ? ' vertical' : ''), style: vertical ? `width: ${size ?? 22}px; height: ${height}px` : size ? `height: ${size}px` : null });
  const keys = h('div', { class: 'ui-legend' + (vertical ? ' rows' : '') });
  const el = h('div', { class: 'ui-bar' + (vertical ? ' ui-vbar' : '') }, track, legend && keys);
  el.set = list => {
    list ||= [];
    const sum = list.reduce((a, p) => a + (+p.value || 0), 0), total = max ?? (sum || 1);
    const tone = (p, i) => p.tone || SERIES[i % SERIES.length];
    const pct = p => format((+p.value || 0) / total * 100, { unit: '%', digits: 1 });
    track.replaceChildren(...list.map((p, i) => h('i', {
      'data-tone': tone(p, i), title: `${p.label}: ${format(p.value, { unit, digits })} (${pct(p)})`,
      style: `${vertical ? 'height' : 'width'}: ${Math.max(0, (+p.value || 0) / total * 100)}%`,
    })));
    keys.replaceChildren(...list.map((p, i) => h('span', { 'data-tone': tone(p, i) }, h('i'), p.label,
      h('b', {}, format(p.value, { unit, digits })), share && h('small', {}, pct(p)))));
    return el;
  };
  return el.set(parts);
}

// gauge is a round dial from min to max with the value in the middle. With warn and bad (or zones) a thin outer ring
// shows the levels, fine up to warn, then high, then critical, like a car's rev counter; zones are { to, tone } from
// the lowest up (the last one runs to max), and ring: false hides it. set(value) updates it.
export function gauge(value, { min = 0, max = 100, label, unit = '%', digits, tone, warn, bad, zones, ring = true, size = 120 } = {}) {
  const d = 'M 21.7 78.3 A 40 40 0 1 1 78.3 78.3'; // 270°, open at the bottom
  const val = svg('path', { d, pathLength: 100, class: 'val' }), dial = svg('svg', { viewBox: '0 0 100 100', class: 'ui-arc', 'aria-hidden': 'true' });
  dial.append(svg('path', { d, pathLength: 100, class: 'track' }), val);
  if (!zones && (warn != null || bad != null)) { // from warn and bad, which can also run downwards (lower is worse)
    const up = !(warn != null && bad != null && bad < warn), w = warn ?? bad, b = bad ?? max;
    zones = up ? [{ to: w, tone: 'good' }, ...warn != null ? [{ to: b, tone: 'warn' }] : [], { tone: 'bad' }]
      : [{ to: b, tone: 'bad' }, { to: w, tone: 'warn' }, { tone: 'good' }];
  }
  if (ring && zones?.length) {
    const outer = 'M 16.8 83.2 A 47 47 0 1 1 83.2 83.2', at = v => clamp((v - min) / (max - min) * 100, 0, 100);
    let from = 0;
    for (const z of zones) {
      const to = z.to == null ? 100 : at(z.to);
      if (to > from) dial.append(svg('path', { d: outer, pathLength: 100, class: 'zone', style: `--c: ${TONES[z.tone] || z.tone}; stroke-dasharray: 0 ${from} ${to - from - 0.6} 100` }));
      from = Math.max(from, to);
    }
  }
  const num = h('b');
  const el = h('div', { class: 'ui-gauge', role: 'meter', 'aria-label': label, 'aria-valuemin': min, 'aria-valuemax': max, style: `--size: ${size}px` },
    dial, h('div', { class: 'in' }, num, label != null && h('small', {}, label)));
  el.set = v => {
    const p = Number.isFinite(+v) && v != null ? Math.min(100, Math.max(0, (v - min) / (max - min) * 100)) : 0;
    val.style.strokeDasharray = `${p} 100`;
    val.style.opacity = p > 0 ? 1 : 0;
    el.setAttribute('aria-valuenow', v ?? '');
    setTone(el, level(v, { warn, bad }) || tone);
    num.textContent = format(v == null ? v : +v, { unit, digits: digits ?? (max - min >= 10 ? 0 : undefined) }); // whole numbers read best on a dial
    return el;
  };
  return el.set(value);
}

// sparkline is a small line chart of recent values. set(values) replaces them; push(v) adds one, keeping the
// last keep values. min and max default to the values' own range.
export function sparkline(values, { min, max, tone, area = true, height = 40, keep = 60 } = {}) {
  const line = svg('path', { class: 'line' }), under = svg('path', { class: 'area' });
  const chart = svg('svg', { viewBox: `0 0 100 ${height}`, preserveAspectRatio: 'none', height, 'aria-hidden': 'true' });
  chart.append(under, line);
  const el = h('div', { class: 'ui-sparkline' }, chart);
  setTone(el, tone);
  let data = [];
  const draw = () => {
    const n = data.length;
    if (n < 2) return [line, under].forEach(p => p.setAttribute('d', ''));
    const lo = min ?? Math.min(...data), span = (max ?? Math.max(...data)) - lo || 1;
    const pts = data.map((v, i) => `${(i / (n - 1) * 100).toFixed(2)} ${(height - 2 - (v - lo) / span * (height - 4)).toFixed(2)}`);
    line.setAttribute('d', 'M' + pts.join(' L'));
    under.setAttribute('d', area ? `M0 ${height} L${pts.join(' L')} L100 ${height} Z` : '');
  };
  el.set = list => {
    data = (list || []).map(Number).filter(Number.isFinite).slice(-keep);
    draw();
    return el;
  };
  el.push = v => el.set([...data, v]);
  return el.set(values);
}

// columns is a small bar chart, one column per value, optionally labelled below. Columns past warn or bad
// take those tones. set(values) updates it.
export function columns(values, { max, labels, tone, warn, bad, height = 64, unit = '', digits } = {}) {
  const el = h('div', { class: 'ui-columns' + (labels ? ' labeled' : ''), style: `height: ${height}px` });
  el.set = list => {
    list ||= [];
    const hi = max ?? (Math.max(0, ...list) || 1);
    el.replaceChildren(...list.map((v, i) => h('span', { style: `--p: ${Math.min(1, Math.max(0, v / hi))}`, title: (labels?.[i] != null ? labels[i] + ': ' : '') + format(v, { unit, digits }) },
      h('i', { 'data-tone': level(v, { warn, bad }) || tone }), labels && h('small', {}, labels[i]))));
    return el;
  };
  return el.set(values);
}

// ---- charts

const clamp = (v, a, b) => Math.min(b, Math.max(a, v));
const num = v => v == null || v === '' ? NaN : +v;
const textW = s => String(s).length * 6.4 + 2; // about how wide 11px text is
const STATUS_INK = 'light-dark(#fff, #0b0b0b)';
const TONES = { accent: 'var(--accent)', good: 'var(--good)', warn: 'var(--warn)', bad: 'var(--bad)', neutral: 'var(--muted)', off: 'color-mix(in srgb, var(--text) 25%, transparent)' };

// paint is [color, text color on it] for series i of n: its tone, the accent when it's alone, else one of the eight
// chart colors (--s1…--s8 in style.css, in an order checked for color blindness). They're never reused.
function paint(tone, i, n) {
  if (tone) return [TONES[tone] || tone, tone === 'accent' ? 'var(--on-accent)' : /^(good|warn|bad)$/.test(tone) ? STATUS_INK : 'var(--base)'];
  if (n === 1) return ['var(--accent)', 'var(--on-accent)'];
  return i < 8 ? [`var(--s${i + 1})`, i === 3 ? 'light-dark(#0b0b0b, #fff)' : '#fff'] : ['var(--muted)', 'var(--base)'];
}

// ticks picks round values (steps of 1, 2, 2.5 or 5 × 10ⁿ) from lo to hi in about n steps. The ends are rounded
// outwards, unless fixLo or fixHi keeps them where they are.
function ticks(lo, hi, n, fixLo, fixHi) {
  const raw = (hi - lo) / Math.max(1, n), p = 10 ** Math.floor(Math.log10(raw));
  const step = [1, 2, 2.5, 5, 10].map(m => m * p).find(s => s >= raw * 0.999);
  const a = fixLo ? Math.ceil(lo / step - 1e-9) : Math.floor(lo / step + 1e-9);
  const b = fixHi ? Math.floor(hi / step + 1e-9) : Math.ceil(hi / step - 1e-9);
  const out = [];
  for (let k = a; k <= b && out.length < 60; k++) out.push(+(k * step).toPrecision(12));
  return { out, step, lo: fixLo ? lo : a * step, hi: fixHi ? hi : b * step };
}
const compact = new Intl.NumberFormat(undefined, { notation: 'compact', maximumFractionDigits: 1 });
const tickText = (v, step, unit) => format(Math.abs(v) >= 1e4 ? compact.format(v) : v,
  { unit, digits: Math.min(4, (String(+step.toPrecision(6)).split('.')[1] || '').length) });

// curvePath is an SVG path through points: straight, smooth (never overshooting) or in steps. join 'L' continues a
// path; back says the points run right to left, for the lower edge of a band.
function curvePath(p, curve, join = 'M', back = false) {
  const xy = q => `${q[0].toFixed(1)} ${q[1].toFixed(1)}`;
  if (curve === 'step') return join + p.map((q, i) => !i ? xy(q) : back ? `V${q[1].toFixed(1)}H${q[0].toFixed(1)}` : `H${q[0].toFixed(1)}V${q[1].toFixed(1)}`).join('');
  if (curve !== 'smooth' || p.length < 3) return join + p.map(xy).join('L');
  const n = p.length, d = [], m = [];
  for (let i = 0; i < n - 1; i++) d[i] = (p[i + 1][1] - p[i][1]) / (p[i + 1][0] - p[i][0] || 1);
  for (let i = 0; i < n; i++) m[i] = !i ? d[0] : i === n - 1 ? d[n - 2] : d[i - 1] * d[i] <= 0 ? 0 : 2 / (1 / d[i - 1] + 1 / d[i]);
  let s = join + xy(p[0]);
  for (let i = 0; i < n - 1; i++) {
    const k = (p[i + 1][0] - p[i][0]) / 3;
    s += `C${xy([p[i][0] + k, p[i][1] + m[i] * k])} ${xy([p[i + 1][0] - k, p[i + 1][1] - m[i + 1] * k])} ${xy(p[i + 1])}`;
  }
  return s;
}

// segments splits points into runs without gaps (missing values), pairing each with the same point of b.
function segments(a, b = a) {
  const out = [];
  let run = null;
  a.forEach((p, i) => {
    if (!Number.isFinite(p[1]) || !Number.isFinite(b[i][1])) return void (run = null);
    if (!run) out.push(run = []);
    run.push([p, b[i]]);
  });
  return out;
}

// barPath is a bar from base y0 to the value's end y1, rounded at that end only; hbarPath is the same sideways.
function barPath(x, y0, y1, w, r) {
  const s = y1 < y0 ? 1 : -1;
  r = Math.min(r, w / 2, Math.abs(y0 - y1));
  return `M${x} ${y0}V${y1 + s * r}Q${x} ${y1} ${x + r} ${y1}H${x + w - r}Q${x + w} ${y1} ${x + w} ${y1 + s * r}V${y0}Z`;
}
function hbarPath(x0, x1, y, h, r) {
  const s = x1 > x0 ? -1 : 1;
  r = Math.min(r, h / 2, Math.abs(x1 - x0));
  return `M${x0} ${y}H${x1 + s * r}Q${x1} ${y} ${x1} ${y + r}V${y + h - r}Q${x1} ${y + h} ${x1 + s * r} ${y + h}H${x0}Z`;
}

// arc is a pie slice from angle a0 to a1, or a ring's when r (the hole) is set.
function arc(cx, cy, R, r, a0, a1) {
  a1 = Math.min(a1, a0 + 2 * Math.PI - 1e-4); // a whole circle isn't one arc
  const p = (rad, a) => `${(cx + rad * Math.cos(a)).toFixed(1)} ${(cy + rad * Math.sin(a)).toFixed(1)}`, big = a1 - a0 > Math.PI ? 1 : 0;
  return `M${p(R, a0)}A${R} ${R} 0 ${big} 1 ${p(R, a1)}` + (r ? `L${p(r, a1)}A${r} ${r} 0 ${big} 0 ${p(r, a0)}Z` : `L${cx} ${cy}Z`);
}

// ramp is the color at t (0 to 1) along stops (tones or CSS colors), mixed between the two around it.
const RAMPS = { heat: ['#2c7bb6', '#abd9e9', '#ffffbf', '#fdae61', '#d7191c'], traffic: ['good', 'warn', 'bad'], cool: ['#e0f3db', '#43a2ca', '#0868ac'] };
function ramp(stops, t) {
  stops = (RAMPS[stops] || stops).map(c => TONES[c] || c);
  if (stops.length < 2) return stops[0];
  t = clamp(Number.isFinite(t) ? t : 0, 0, 1) * (stops.length - 1);
  const k = Math.min(Math.floor(t), stops.length - 2), p = Math.round((t - k) * 100);
  return p <= 0 ? stops[k] : p >= 100 ? stops[k + 1] : `color-mix(in srgb, ${stops[k + 1]} ${p}%, ${stops[k]})`;
}
const rampCSS = stops => `linear-gradient(90deg, ${(RAMPS[stops] || stops).map(c => TONES[c] || c).join(', ')})`;
const linked = new Map(); // sync name → the charts that show the same moment together

const stepKey = (c, k, n) => {
  const d = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 }[k];
  if (d) return c == null ? (d > 0 ? 0 : n - 1) : clamp(c + d, 0, n - 1);
  return k === 'Home' ? 0 : k === 'End' ? n - 1 : undefined;
};

// chart draws data as a line, area, bar, hbar (bars sideways), scatter, pie, donut, radar or heatmap chart. data is
// a list of numbers (one series), or of rows: objects with an x value and a value for each series.
//   ui.chart([{ day: 'Mon', solar: 3.1, grid: 1.2 }, …], { type: 'bar', x: 'day', unit: 'kWh', values: 'over' })
// Options:
//   x        the rows' key for x: a label, a number or a Date (line, area and scatter charts space those by value)
//   series   keys, or { key, label, tone, unit, type, curve, band: [lowKey, highKey] }; default every number in the
//            rows. type mixes kinds (bars with a line); band shades the range around a line, like lowest to highest
//   curve    linear, smooth or step, for lines and areas
//   stacked  stacks bars and areas (negative values stack downwards, so ups and downs make centered bars);
//            'percent' stacks them as shares of each row's total, filling the chart (0 to 100 %)
//   below    on a series: draws it under the axis, mirrored, like traffic sent under traffic received; the
//            readout and labels keep its real values
//   axis     'right' on a line or area series gives it its own scale on the right, like a percentage next to watts;
//            right: { min, max, unit } sets that scale
//   zones    bands behind the data: [{ from, to, tone, label }], like heart rate zones; true makes them from warn
//            and bad
//   color    'value' colors bars by their value, and lines and areas along it: by zones, else warn and bad, else
//            colors (a list of tones or CSS colors from low to high, or 'heat', 'traffic', 'cool'). On a series it
//            applies to that one only
//   gradient true fades areas and bars from their color to see-through towards the axis, and gives lines a faded fill
//            under them; with color: 'value' the colors also blend into each other instead of changing at an edge.
//            On a series it applies to that one only
//   sync     a name: charts with the same one show the same moment together when one is pointed at
//   values   shows each value: 'over' the bar or point, 'inside' the bar near its end, or 'under' the chart; pies and
//            heatmaps take true. A value that doesn't fit is left to the hover readout
//   grid     gridlines at round values that follow the data's range and the chart's size (default true)
//   hover    under the pointer (or with the arrow keys once focused), a crosshair or highlight and every series'
//            value there (default true)
//   detail   a button that opens a larger view, with a table of the data; a function returns other data for it,
//            like a longer history, or a promise of it
//   legend   shown for two or more series (or pie slices); clicking a key hides or shows that series. 'table' lists
//            them with stats (stats: ['mean', 'max', 'min'], also 'last' and 'sum'); 'share' shows each one's
//            share of the total in big figures
//   heatmap  colors (as above) and log: true for its scale; many narrow cells draw without gaps, empty ones blank
//   annotations  events on time charts (a Date x): [{ t (ms or Date), end, text, tone }], each a thin line (a band
//            for a range, to end) behind the data and a marker on top that shows the text on hover or focus
//   min, max, unit, digits, warn and bad (bars past them take those tones), height (px, default 160), label (what
//   it shows, for screen readers and the detail view), xFormat(x) for x labels, keep (rows kept, default 1000)
// set(data) redraws it; push(row) adds a row; setAnnotations(list) replaces the annotations.
export function chart(data, o = {}) {
  const type = o.type || 'line', round = type === 'pie' || type === 'donut', X = o.x;
  const plot = svg('svg', { class: 'plot', role: 'img' }), tip = h('div', { class: 'ui-tip', hidden: true, 'aria-live': 'polite' });
  const box = tall(h('div', { class: 'box' }, plot, tip), o.height, 160), keys = h('div', { class: 'ui-legend' });
  const el = h('div', { class: 'ui-chart' }, box, keys);
  let rows = [], S = [], G = null, cur = null, hov = null, span = 0, notes = o.annotations || [];
  const off = new Set();
  const shown = () => S.filter(s => !off.has(s.key));
  const fv = (v, s) => format(v, { unit: s?.unit ?? o.unit ?? '', digits: o.digits });
  const sv = (s, r) => num(r[s.key]) * (s.below ? -1 : 1); // where it's drawn: mirrored under the axis with below
  const pct = o.stacked === 'percent';
  const xText = v => o.xFormat ? o.xFormat(v) : v instanceof Date
    ? span > 3 * 365 * 864e5 ? String(v.getFullYear()) : span > 300 * 864e5 ? v.toLocaleDateString([], { month: 'short', year: '2-digit' })
      : span > 2 * 864e5 ? v.toLocaleDateString([], { month: 'short', day: 'numeric' })
        : v.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: span < 15 * 6e4 ? '2-digit' : undefined }) // seconds over a few minutes
    : typeof v === 'number' ? format(v) : String(v ?? '');
  const lab = i => X != null ? xText(rows[i][X]) : String(i + 1);
  const put = (parent, tag, attrs, text) => {
    const e = svg(tag, attrs);
    if (text != null) e.textContent = text;
    parent.append(e);
    return e;
  };
  const add = (tag, attrs, text) => put(plot, tag, attrs, text);
  const val = (x, y, t, anchor = 'middle', ink) => add('text', { class: 'val' + (ink ? ' in' : ''), x, y, 'text-anchor': anchor, style: ink ? `fill: ${ink}` : null }, t);

  // xLabels writes the x labels that fit along the bottom, always including the last.
  const stride = (left, right) => {
    let w = 0;
    for (let i = 0; i < rows.length; i += Math.ceil(rows.length / 40)) w = Math.max(w, textW(lab(i)));
    return Math.max(1, Math.ceil(rows.length * (w + 10) / (right - left)));
  };
  const xLabels = (P, left, right, y) => {
    let edge = Infinity; // the left end of the label placed last, to its right
    for (let i = rows.length - 1, k = stride(left, right); i >= 0; i -= k) {
      const t = lab(i), half = textW(t) / 2, x = clamp(P[i], left + half, Math.max(left + half, right - half));
      if (x + half > edge - 6) continue;
      add('text', { class: 'tick', x, y, 'text-anchor': 'middle' }, t);
      edge = x - half;
    }
  };
  // fit is the value with its unit if that fits in w pixels, else without it, else null.
  const fit = (v, s, w) => [fv(v, s), format(v, { digits: o.digits })].find(t => textW(t) <= w) ?? null;
  // stack gives each series its [from, to] per row: from is the stack under it, NaN when it isn't stacked.
  // Positive values stack upwards and negative ones downwards; with stacked: 'percent' each is its share of the row.
  const stack = (vis, stacks) => {
    const runs = {}, total = pct && rows.map(r => vis.reduce((a, s) => a + (stacks(s) && Math.abs(sv(s, r)) || 0), 0));
    return new Map(vis.map(s => {
      const k = stacks(s), st = k && (runs[k] ||= rows.map(() => [0, 0]));
      return [s, rows.map((r, i) => {
        let v = sv(s, r);
        if (!st) return [NaN, v];
        if (pct) v = total[i] ? v / total[i] * 100 : NaN;
        const side = v < 0 ? 1 : 0, b = st[i][side];
        st[i][side] += Number.isFinite(v) ? v : 0;
        return [b, st[i][side]];
      })];
    }));
  };
  // zones as bands from low to high; tint is a value's color with color: 'value'
  const zoneList = () => (o.zones === true ? [
    ...o.warn != null ? [{ from: o.warn, to: o.bad, tone: 'warn' }] : [], ...o.bad != null ? [{ from: o.bad, tone: 'bad' }] : [],
  ].map(z => o.bad != null && o.warn != null && o.bad < o.warn ? { from: z.to ?? -Infinity, to: z.from, tone: z.tone } : z) : o.zones || [])
    .map(z => ({ ...z, from: z.from ?? -Infinity, to: z.to ?? Infinity }));
  const byValue = s => (s?.color ?? o.color) === 'value';
  const tint = (v, lo, hi) => {
    const z = zoneList();
    if (z.length) return z.find(q => v >= q.from && v < q.to)?.tone;
    if (o.colors) return ramp(o.colors, (v - lo) / (hi - lo || 1));
    return level(v, o);
  };
  const colorOf = c => TONES[c] || c;

  function cartesian(W, H) {
    const vis = shown(), n = rows.length, V = o.values;
    const kind = s => s.type || (type === 'bar' || type === 'area' || type === 'scatter' ? type : 'line');
    const xs = rows.map((r, i) => X != null ? r[X] : i);
    const cat = vis.some(s => kind(s) === 'bar') || !xs.every(v => typeof v === 'number' || v instanceof Date);
    const ends = stack(vis, s => o.stacked && (kind(s) === 'bar' || kind(s) === 'area') && kind(s));
    const onRight = s => s.axis === 'right' && kind(s) !== 'bar', mains = vis.filter(s => !onRight(s)), sides = vis.filter(onRight);
    const top = V === 'over' ? 22 : 8, bottom = H - (X != null ? 20 : 4) - (V === 'under' ? 16 : 0), count = Math.max(1, Math.floor((bottom - top) / 34));
    // scale works out an axis for some series: its ticks, ends and labels
    const scale = (list, fixed) => {
      const vals = list.flatMap(s => ends.get(s).flat());
      for (const s of list) if (s.band) for (const r of rows) vals.push(num(r[s.band[0]]), num(r[s.band[1]]));
      const zero = list.some(s => kind(s) === 'bar' || kind(s) === 'area'), fin = vals.filter(Number.isFinite).concat(zero ? [0] : []);
      let lo = fixed.min ?? (pct ? 0 : fin.length ? Math.min(...fin) : 0), hi = fixed.max ?? (pct ? 100 : fin.length ? Math.max(...fin) : 1);
      if (hi <= lo) {
        if (fixed.max == null) hi = lo + 1;
        if (fixed.min == null && !zero) lo -= 1;
        if (hi <= lo) hi = lo + 1;
      }
      const tk = ticks(lo, hi, count, fixed.min != null || pct, fixed.max != null || pct);
      const unit = pct && fixed === o ? '%' : fixed.unit ?? list[0]?.unit ?? '', mirror = list.some(s => s.below);
      return { ...tk, zero, labels: tk.out.map((v, i) => tickText(mirror ? Math.abs(v) : v, tk.step, i === tk.out.length - 1 ? unit : '')) };
    };
    const A = scale(mains, o), B = sides.length ? scale(sides, o.right || {}) : null;
    let { lo, hi } = A;
    const tk = A, zero = A.zero, grid = o.grid !== false, labels = A.labels;
    const left = grid ? 6 + Math.max(...labels.map(textW)) : 4, right = W - 6 - (B ? 6 + Math.max(...B.labels.map(textW)) : 0);
    const y = v => bottom - (v - lo) / (hi - lo) * (bottom - top);
    const yB = B && (v => bottom - (v - B.lo) / (B.hi - B.lo) * (bottom - top));
    const Y = s => onRight(s) ? yB : y; // the scale a series is drawn on
    const xn = xs.map(Number), x0 = Math.min(...xn), x1 = Math.max(...xn), band = (right - left) / n;
    const slots = vis.some(s => kind(s) === 'bar'); // bars need a slot each; lines run from edge to edge
    const P = xn.map((v, i) => slots ? left + band * (i + 0.5) : cat ? (n > 1 ? left + i / (n - 1) * (right - left) : (left + right) / 2)
      : x1 === x0 ? left : left + (v - x0) / (x1 - x0) * (right - left)); // a lone point in time starts the line at the left
    const base = y(clamp(0, lo, hi));
    for (const z of zoneList()) { // bands behind everything
      const a = y(clamp(Math.min(z.to, hi), lo, hi)), b = y(clamp(Math.max(z.from, lo), lo, hi));
      if (b - a > 0.5) add('rect', { class: 'zone', style: `--c: ${colorOf(z.tone)}`, x: left, y: a, width: right - left, height: b - a });
    }
    if (grid) tk.out.forEach((v, i) => {
      add('line', { class: 'rule', x1: left, x2: right, y1: y(v), y2: y(v) });
      add('text', { class: 'tick', x: left - 6, y: y(v) + 4, 'text-anchor': 'end' }, labels[i]);
    });
    if (B) B.out.forEach((v, i) => add('text', { class: 'tick', x: right + 6, y: yB(v) + 4, 'text-anchor': 'start' }, B.labels[i]));
    if (zero) add('line', { class: 'axis', x1: left, x2: right, y1: base, y2: base });
    if (X != null) xLabels(P, left, right, H - 6);
    // annotations on a time axis: a line, or a band for a range, behind the data; their markers go on top, below
    const xAt = t => { // x of time t, past the ends spaced like the rows next to them
      let i = 1;
      while (i < n - 1 && xn[i] < t) i++;
      return xn[i] === xn[i - 1] ? NaN : P[i - 1] + (t - xn[i - 1]) / (xn[i] - xn[i - 1]) * (P[i] - P[i - 1]);
    };
    const marks = n > 1 && xs.every(v => v instanceof Date) ? notes.flatMap((a, k) => {
      const a0 = xAt(+a.t), a1 = a.end != null ? xAt(+a.end) : a0;
      if (!(a1 >= left && a0 <= right)) return [];
      const x0 = clamp(a0, left, right), x1 = clamp(a1, left, right), c = colorOf(a.tone || 'neutral');
      if (x1 - x0 >= 1) add('rect', { x: x0, y: top, width: x1 - x0, height: bottom - top, style: `fill: ${c}; opacity: 0.14` });
      else add('line', { x1: x0, x2: x0, y1: top, y2: bottom, 'stroke-dasharray': '3 3', style: `stroke: ${c}` });
      return [[a, x0, c, k]];
    }) : [];
    // fill colors a line or area (faint) along its values, a gradient from the bottom of the chart to the top: by value
    // with color: 'value', and with gradient fading out towards the zero line
    const defs = add('defs'), soft = s => s.gradient ?? o.gradient;
    const fill = (s, faint) => {
      const id = 'ui' + ++uid, yy = Y(s), [a, b] = onRight(s) ? [B.lo, B.hi] : [lo, hi], stops = [];
      const at = v => clamp((v - a) / (b - a), 0, 1), colorAt = v => byValue(s) ? colorOf(tint(v, a, b) || s.paint[0]) : s.paint[0];
      if (!byValue(s)) stops.push([0, colorAt(a)], [1, colorAt(b)]);
      else if (o.colors && !zoneList().length) (RAMPS[o.colors] || o.colors).forEach((c, i, all) => stops.push([i / (all.length - 1), colorOf(c)]));
      else { // where the color changes (zone edges, or warn and bad): a step, or with gradient a blend over a tenth of the height
        const edges = [...new Set([...zoneList().flatMap(q => [q.from, q.to]), o.warn, o.bad])].filter(v => Number.isFinite(v) && v > a && v < b).sort((m, n) => m - n);
        const w = soft(s) ? 0.05 : 0;
        stops.push([0, colorAt(a)]);
        for (const e of edges) stops.push([clamp(at(e) - w, 0, 1), colorAt(e - (b - a) * 1e-6)], [clamp(at(e) + w, 0, 1), colorAt(e)]);
        stops.push([1, colorAt(b)]);
      }
      const z = clamp(0, a, b), far = Math.max(b - z, z - a) || 1, fade = faint && soft(s);
      if (fade && z > a && z < b) stops.push([at(z), colorAt(z)]); // the fade turns round at zero
      stops.sort((p, q) => p[0] - q[0]);
      const op = off => !faint ? 1 : fade ? 0.03 + 0.5 * Math.abs(a + off * (b - a) - z) / far : 0.3;
      const g = put(defs, 'linearGradient', { id, gradientUnits: 'userSpaceOnUse', x1: 0, x2: 0, y1: yy(a), y2: yy(b) });
      for (const [off, c] of stops) put(g, 'stop', { offset: off, style: `stop-color: ${c}; stop-opacity: ${op(off).toFixed(3)}` });
      return `url(#${id})`;
    };
    // fadeBar is a bar's color fading towards the axis with gradient, one gradient per color and direction
    const fades = new Map(), fadeBar = (c, down) => {
      const key = c + down;
      if (!fades.has(key)) {
        const id = 'ui' + ++uid, g = put(defs, 'linearGradient', { id, x1: 0, x2: 0, y1: down ? 1 : 0, y2: down ? 0 : 1 });
        put(g, 'stop', { offset: 0, style: `stop-color: ${c}` });
        put(g, 'stop', { offset: 1, style: `stop-color: ${c}; stop-opacity: 0.25` });
        fades.set(key, `url(#${id})`);
      }
      return fades.get(key);
    };

    for (const s of vis) {
      const E = ends.get(s), k = kind(s), c = `--c: ${s.paint[0]}`, curve = s.curve ?? o.curve, yy = Y(s), base2 = onRight(s) ? yB(clamp(0, B.lo, B.hi)) : base;
      if (s.band) {
        const up = rows.map((r, i) => [P[i], yy(num(r[s.band[1]]))]), down = rows.map((r, i) => [P[i], yy(num(r[s.band[0]]))]);
        for (const run of segments(up, down)) add('path', { class: 'band', style: c, d: curvePath(run.map(q => q[0]), curve) + curvePath(run.map(q => q[1]).reverse(), curve, 'L', true) + 'Z' });
      }
      if (k === 'area' || k === 'line' && soft(s)) {
        const up = E.map((e, i) => [P[i], yy(e[1])]), down = E.map((e, i) => [P[i], o.stacked && k === 'area' ? yy(e[0]) : base2]);
        const style = byValue(s) || soft(s) ? `${c}; fill: ${fill(s, true)}` : c;
        for (const run of segments(up, down)) add('path', { class: 'area', style, d: curvePath(run.map(q => q[0]), curve) + curvePath(run.map(q => q[1]).reverse(), curve, 'L', true) + 'Z' });
      }
    }

    const bars = vis.filter(s => kind(s) === 'bar'), groups = o.stacked ? Math.min(1, bars.length) : bars.length;
    const inside = V === 'inside' ? Math.max(0, ...bars.flatMap(s => rows.map(r => textW(fv(num(r[s.key]), s))))) + 8 : 0;
    const bw = Math.max(1, Math.min(Math.max(24, inside), (band * 0.8 - 2 * (groups - 1)) / (groups || 1)));
    const room = groups > 1 ? bw + 2 : band;
    const edge = rows.map(r => [bars.findLast(s => sv(s, r) > 0), bars.findLast(s => sv(s, r) < 0)]); // the stacks' rounded ends
    bars.forEach((s, j) => {
      const E = ends.get(s), shift = o.stacked ? 0 : (j - (groups - 1) / 2) * (bw + 2);
      rows.forEach((r, i) => {
        const v = num(r[s.key]), d = sv(s, r);
        if (!Number.isFinite(d)) return;
        const [b, t] = E[i], y0 = o.stacked ? y(b) + (b > 0 ? -2 : b < 0 ? 2 : 0) : base, y1 = y(o.stacked ? t : d);
        if (o.stacked && Math.abs(y0 - y1) < 0.5) return;
        const tone = byValue(s) ? tint(v, lo, hi) : bars.length === 1 && level(v, o);
        const [fill, ink] = tone ? paint(tone) : s.paint, cx = P[i] + shift;
        add('path', { class: 'bar', style: `--c: ${fill}` + (soft(s) ? `; fill: ${fadeBar(fill, y1 > y0)}` : ''), d: barPath(cx - bw / 2, y0, y1, bw, !o.stacked || edge[i].includes(s) ? 4 : 0) });
        if (!V) return;
        const total = o.stacked && V !== 'inside' && !pct, amount = total ? t : v, up = y1 <= y0;
        if (o.stacked && V !== 'inside' && (pct || !edge[i].includes(s))) return;
        const inner = V === 'inside' && Math.abs(y0 - y1) >= 18 && fit(amount, s, bw - 2), outer = fit(amount, s, room);
        if (inner) val(cx, up ? y1 + 13 : y1 - 5, inner, 'middle', ink);
        else if (V === 'under') outer && val(cx, bottom + 14, outer);
        else if (!(o.stacked && V === 'inside') && outer && (up ? y1 - 5 > 10 : y1 + 13 < bottom)) val(cx, up ? y1 - 5 : y1 + 13, outer);
      });
    });

    const every = stride(left, right);
    for (const s of vis) {
      const E = ends.get(s), k = kind(s), c = `--c: ${s.paint[0]}`, yy = Y(s);
      if (k === 'bar') continue;
      const pts = E.map((e, i) => [P[i], yy(e[1])]), stroke = byValue(s) && k !== 'scatter' ? `${c}; stroke: ${fill(s)}` : c;
      if (k !== 'scatter') for (const run of segments(pts)) {
        add('path', { class: 'line', style: stroke, d: curvePath(run.map(q => q[0]), s.curve ?? o.curve) });
        if (run.length === 1) add('circle', { class: 'pt', style: c, cx: run[0][0][0], cy: run[0][0][1], r: 3 });
      }
      else pts.forEach(p => Number.isFinite(p[1]) && add('circle', { class: 'pt', style: c, cx: p[0], cy: p[1], r: 4 }));
      if (V) for (let i = n - 1; i >= 0; i -= every) if (Number.isFinite(pts[i][1])) val(P[i], V === 'under' ? bottom + 14 : pts[i][1] - 8, fv(num(rows[i][s.key]), s));
    }
    for (const [a, x, c, k] of marks) { // a marker at the top, its text shown on hover or keyboard focus
      const when = xText(new Date(+a.t)) + (a.end != null ? ' – ' + xText(new Date(+a.end)) : '');
      const show = () => note(when, a.text, c, x);
      const g = add('g', { class: 'note', tabindex: 0, role: 'img', 'aria-label': `Annotation, ${when}: ${a.text}`, 'data-k': k });
      for (const ev of ['pointerenter', 'focus']) g.addEventListener(ev, show);
      g.addEventListener('pointerleave', e => e.pointerType === 'mouse' && hide()); // a tap keeps it shown
      g.addEventListener('blur', () => hide());
      g.addEventListener('pointermove', e => e.stopPropagation()); // keeps the data readout away
      g.addEventListener('pointerdown', e => (e.stopPropagation(), show()));
      put(g, 'rect', { x: x - 7, y: top - 9, width: 14, height: 12, style: 'fill: transparent' });
      put(g, 'path', { d: `M${x - 5} ${top - 7}h10l-5 7z`, style: `fill: ${c}` });
    }

    return {
      n,
      pick(mx, my) {
        let best = 0, d = Infinity;
        P.forEach((p, i) => {
          const e = type === 'scatter' ? Math.min(...vis.map(s => (p - mx) ** 2 + (Y(s)(sv(s, rows[i])) - my) ** 2).filter(Number.isFinite)) : Math.abs(p - mx);
          if (e < d) [best, d] = [i, e];
        });
        return best;
      },
      mark(i) {
        if (bars.length) put(hov, 'rect', { class: 'wash', x: P[i] - band / 2, y: top, width: band, height: bottom - top });
        else put(hov, 'line', { class: 'cross', x1: P[i], x2: P[i], y1: top, y2: bottom });
        let at = bars.length ? top + 12 : bottom;
        for (const s of vis) {
          const v = ends.get(s)[i][1];
          if (kind(s) === 'bar' || !Number.isFinite(v)) continue;
          put(hov, 'circle', { class: 'pt', style: `--c: ${s.paint[0]}`, cx: P[i], cy: Y(s)(v), r: 4 });
          at = Math.min(at, Y(s)(v));
        }
        const share = s => pct && Number.isFinite(ends.get(s)[i][1]) ? ` · ${Math.round(Math.abs(ends.get(s)[i][1] - ends.get(s)[i][0]))}%` : '';
        return {
          x: P[i], y: at, title: X != null ? lab(i) : null, at: i,
          lines: vis.map(s => [s.paint[0], fv(num(rows[i][s.key]), s),
            s.label + share(s) + (s.band ? ` (${fv(num(rows[i][s.band[0]]), s)} – ${fv(num(rows[i][s.band[1]]), s)})` : '')]),
        };
      },
    };
  }

  function hbars(W, H) {
    const vis = shown(), n = rows.length, V = o.values, grid = o.grid !== false, groups = o.stacked ? 1 : vis.length;
    const ends = stack(vis, () => o.stacked && 'bar');
    const fin = [...ends.values()].flat(2).filter(Number.isFinite).concat(0);
    const texts = vis.flatMap(s => ends.get(s).map(e => fv(e[1], s)));
    const room = V === 'over' || V === 'under' ? Math.max(...texts.map(textW)) + 8 : 0;
    const left = X != null ? Math.min(W * 0.4, Math.max(...rows.map((_, i) => textW(lab(i)))) + 8) : 4;
    const right = W - 8 - room, top = 4, bottom = H - (grid ? 20 : 4);
    let lo = o.min ?? Math.min(...fin), hi = o.max ?? Math.max(...fin);
    if (hi <= lo) hi = lo + 1;
    const tk = ticks(lo, hi, Math.max(1, Math.floor((right - left) / 64)), o.min != null, o.max != null);
    const x = v => left + (v - tk.lo) / (tk.hi - tk.lo) * (right - left), base = x(clamp(0, tk.lo, tk.hi));
    const unit = o.unit ?? vis[0]?.unit ?? '', band = (bottom - top) / n, bh = Math.max(1, Math.min(24, (band * 0.8 - 2 * (groups - 1)) / (groups || 1)));
    if (grid) tk.out.forEach((v, i) => {
      const t = tickText(v, tk.step, i === tk.out.length - 1 ? unit : ''), half = textW(t) / 2;
      add('line', { class: 'rule', x1: x(v), x2: x(v), y1: top, y2: bottom });
      add('text', { class: 'tick', x: clamp(x(v), half, W - half), y: H - 6, 'text-anchor': 'middle' }, t);
    });
    add('line', { class: 'axis', x1: base, x2: base, y1: top, y2: bottom });
    const topBar = rows.map(r => vis.findLast(s => num(r[s.key])));
    rows.forEach((r, i) => {
      if (X == null) return;
      let t = lab(i);
      while (t.length > 1 && textW(t) > left - 4) t = t.slice(0, -2) + '…';
      add('text', { class: 'tick', x: left - 6, y: top + band * (i + 0.5) + 4, 'text-anchor': 'end' }, t);
    });
    vis.forEach((s, j) => ends.get(s).forEach(([b, t], i) => {
      const v = num(rows[i][s.key]);
      if (!Number.isFinite(v)) return;
      const cy = top + band * (i + 0.5) + (o.stacked ? 0 : (j - (groups - 1) / 2) * (bh + 2));
      const x0 = o.stacked ? x(b) + (b > 0 ? 2 : 0) : base, x1 = x(o.stacked ? t : v);
      if (o.stacked && Math.abs(x1 - x0) < 0.5) return; // negative ones go left
      const tone = vis.length === 1 && level(v, o), [fill, ink] = tone ? paint(tone) : s.paint;
      add('path', { class: 'bar', style: `--c: ${fill}`, d: hbarPath(x0, x1, cy - bh / 2, bh, !o.stacked || topBar[i] === s ? 4 : 0) });
      if (!V) return;
      const total = o.stacked && V !== 'inside', txt = fv(total ? t : v, s), fwd = x1 >= x0;
      if (total && topBar[i] !== s) return;
      const inner = V === 'inside' && bh >= 14 && fit(v, s, Math.abs(x1 - x0) - 8);
      if (inner) val(fwd ? x1 - 6 : x1 + 6, cy + 4, inner, fwd ? 'end' : 'start', ink);
      else if (V === 'under') (groups === 1 || bh >= 12) && val(W - 4, cy + 4, txt, 'end');
      else if (!(o.stacked && V === 'inside') && (groups === 1 || bh >= 12)) val(fwd ? x1 + 5 : x1 - 5, cy + 4, txt, fwd ? 'start' : 'end');
    }));
    return {
      n,
      pick: (mx, my) => clamp(Math.floor((my - top) / band), 0, n - 1),
      mark(i) {
        put(hov, 'rect', { class: 'wash', x: left, y: top + band * i, width: right - left, height: band });
        return { x: Math.max(...vis.map(s => x(ends.get(s)[i][1])).filter(Number.isFinite), base), y: top + band * (i + 0.5), title: X != null ? lab(i) : null, lines: vis.map(s => [s.paint[0], fv(num(rows[i][s.key]), s), s.label]) };
      },
    };
  }

  function pie(W, H) {
    const s = shown()[0] || S[0], n = rows.length, color = i => paint(null, i, n);
    const vals = rows.map((r, i) => off.has('#' + i) ? 0 : Math.max(0, num(r[s.key]) || 0)), total = vals.reduce((a, b) => a + b, 0);
    const cx = W / 2, cy = H / 2, R = Math.max(10, Math.min(W, H) / 2 - 8), r0 = type === 'donut' ? R * 0.62 : 0, A = [];
    const pct = i => total ? Math.round(vals[i] / total * 100) + '%' : '';
    vals.reduce((a, v) => (A.push([a, a + (total ? v / total * 2 * Math.PI : 0)]), A.at(-1)[1]), -Math.PI / 2);
    if (!total) add('circle', { class: 'rule', cx, cy, r: R });
    A.forEach(([a0, a1], i) => {
      if (a1 <= a0) return;
      add('path', { class: 'slice', style: `--c: ${color(i)[0]}`, d: arc(cx, cy, R, r0, a0, a1) });
      const m = (a0 + a1) / 2, rr = r0 ? (R + r0) / 2 : R * 0.62;
      if (o.values && (a1 - a0) * rr > 30) val(cx + rr * Math.cos(m), cy + rr * Math.sin(m) + 4, pct(i), 'middle', color(i)[1]);
    });
    if (r0) {
      add('text', { class: 'total', x: cx, y: cy + (o.label ? 3 : 7), 'text-anchor': 'middle' }, fv(total, s));
      if (o.label) add('text', { class: 'tick', x: cx, y: cy + 19, 'text-anchor': 'middle' }, o.label);
    }
    return {
      n,
      pick(mx, my) {
        const d = Math.hypot(mx - cx, my - cy);
        let a = Math.atan2(my - cy, mx - cx);
        if (a < -Math.PI / 2) a += 2 * Math.PI;
        const i = A.findIndex(([a0, a1]) => a >= a0 && a < a1);
        return d > R + 8 || d < r0 - 4 || i < 0 ? null : i;
      },
      mark(i) {
        const [a0, a1] = A[i], m = (a0 + a1) / 2;
        if (a1 > a0) put(hov, 'path', { class: 'slice lift', style: `--c: ${color(i)[0]}`, d: arc(cx + 4 * Math.cos(m), cy + 4 * Math.sin(m), R, r0, a0, a1) });
        return { x: cx + R * Math.cos(m), y: cy + R * Math.sin(m), title: lab(i), lines: [[color(i)[0], fv(num(rows[i][s.key]), s), pct(i)]] };
      },
    };
  }

  function radar(W, H) {
    const vis = shown(), n = rows.length, grid = o.grid !== false;
    const vals = vis.flatMap(s => rows.map(r => num(r[s.key]))).filter(Number.isFinite);
    const tk = ticks(o.min ?? 0, o.max ?? Math.max(1e-9, ...vals), 4, true, o.max != null);
    const lw = X != null ? Math.max(...rows.map((_, i) => textW(lab(i)))) : 0;
    const cx = W / 2, cy = H / 2, R = Math.max(10, Math.min(W / 2 - lw - 10, H / 2 - 16));
    const ang = i => -Math.PI / 2 + i * 2 * Math.PI / n;
    const pt = (i, v) => {
      const r = (clamp(v, tk.lo, tk.hi) - tk.lo) / (tk.hi - tk.lo) * R;
      return [cx + r * Math.cos(ang(i)), cy + r * Math.sin(ang(i))];
    };
    const ring = (f) => 'M' + rows.map((r, i) => pt(i, f(r)).map(c => c.toFixed(1)).join(' ')).join('L') + 'Z';
    if (grid) tk.out.forEach((v, k) => {
      if (v <= tk.lo) return;
      add('path', { class: 'rule', d: ring(() => v) });
      add('text', { class: 'tick', x: cx + 4, y: pt(0, v)[1] + 11 }, tickText(v, tk.step, k === tk.out.length - 1 ? o.unit ?? '' : ''));
    });
    rows.forEach((_, i) => {
      const [ex, ey] = pt(i, tk.hi), c = Math.cos(ang(i)), sn = Math.sin(ang(i));
      add('line', { class: 'rule', x1: cx, y1: cy, x2: ex, y2: ey });
      if (X != null) add('text', { class: 'tick', x: cx + (R + 8) * c, y: cy + (R + 8) * sn + 4 + sn * 5, 'text-anchor': c > 0.3 ? 'start' : c < -0.3 ? 'end' : 'middle' }, lab(i));
    });
    for (const s of vis) add('path', { class: 'shape', style: `--c: ${s.paint[0]}`, d: ring(r => num(r[s.key]) || 0) });
    return {
      n,
      pick(mx, my) {
        let a = Math.atan2(my - cy, mx - cx) + Math.PI / 2;
        if (a < 0) a += 2 * Math.PI;
        return Math.round(a / (2 * Math.PI / n)) % n;
      },
      mark(i) {
        const [ex, ey] = pt(i, tk.hi);
        put(hov, 'line', { class: 'cross', x1: cx, y1: cy, x2: ex, y2: ey });
        for (const s of vis) {
          const v = num(rows[i][s.key]);
          if (Number.isFinite(v)) put(hov, 'circle', { class: 'pt', style: `--c: ${s.paint[0]}`, cx: pt(i, v)[0], cy: pt(i, v)[1], r: 4 });
        }
        return { x: ex, y: ey, title: lab(i), lines: vis.map(s => [s.paint[0], fv(num(rows[i][s.key]), s), s.label]) };
      },
    };
  }

  function heat(W, H) {
    const vis = shown(), n = rows.length, m = vis.length;
    if (!m) return null;
    const vals = vis.flatMap(s => rows.map(r => num(r[s.key]))).filter(Number.isFinite);
    const lo = o.min ?? Math.min(...vals), hi = o.max ?? Math.max(...vals), range = hi - lo || 1;
    const left = Math.min(W * 0.35, Math.max(...vis.map(s => textW(s.label))) + 8), right = W - 2, top = 2, bottom = H - (X != null ? 20 : 2);
    const cw = (right - left) / n, ch = (bottom - top) / m, P = rows.map((_, i) => left + cw * (i + 0.5));
    const thin = cw < 5, gap = thin ? 0 : 1; // many narrow cells (a long time line) draw edge to edge
    const cell = (i, j, cls, style) => put(cls === 'heat lift' ? hov : plot, 'rect', {
      class: cls, style, x: left + i * cw + gap, y: top + j * ch + 1, width: Math.max(0, cw - 2 * gap + (thin ? 0.6 : 0)), height: Math.max(0, ch - 2), rx: thin ? 0 : Math.min(3, cw / 4),
    });
    const pos = Math.min(...vals.filter(v => v > 0), Infinity), l0 = Math.log(Math.max(lo, pos === Infinity ? 1 : pos, 1e-9)), l1 = Math.log(Math.max(hi, 1e-9));
    const share = v => o.log ? clamp((Math.log(Math.max(v, 1e-9)) - l0) / (l1 - l0 || 1), 0, 1) : clamp((v - lo) / range, 0, 1);
    const color = v => o.colors ? ramp(o.colors, share(v)) : `color-mix(in srgb, var(--accent) ${Math.round(12 + 88 * share(v))}%, var(--panel))`;
    vis.forEach((s, j) => {
      add('text', { class: 'tick', x: left - 6, y: top + ch * (j + 0.5) + 4, 'text-anchor': 'end' }, s.label);
      rows.forEach((r, i) => {
        const v = num(r[s.key]), ok = Number.isFinite(v);
        if (!ok && thin) return;
        cell(i, j, ok ? 'heat v' : 'heat', ok ? (o.colors ? `fill: ${color(v)}` : `--p: ${Math.round(12 + 88 * share(v))}%`) : null);
        const t = ok && o.values && fv(v, s);
        if (t && textW(t) <= cw - 4 && ch >= 14) val(P[i], top + ch * (j + 0.5) + 4, t, 'middle', share(v) > 0.6 ? 'var(--on-accent)' : 'var(--text)');
      });
    });
    if (X != null) xLabels(P, left, right, H - 6);
    return {
      n, m, lo, hi,
      pick: (mx, my) => [clamp(Math.floor((mx - left) / cw), 0, n - 1), clamp(Math.floor((my - top) / ch), 0, m - 1)],
      key(c, k) {
        const [i, j] = c || [0, 0], d = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[k];
        return d ? [clamp(i + d[0], 0, n - 1), clamp(j + d[1], 0, m - 1)] : k === 'Home' ? [0, j] : k === 'End' ? [n - 1, j] : undefined;
      },
      mark([i, j]) {
        cell(i, j, 'heat lift');
        const s = vis[j], v = num(rows[i][s.key]);
        return { x: P[i] + cw / 2, y: top + ch * (j + 0.5), title: lab(i), lines: [[Number.isFinite(v) ? color(v) : 'var(--control)', fv(v, s), s.label]] };
      },
    };
  }

  const legend = () => {
    keys.className = 'ui-legend';
    if (type === 'heatmap') {
      keys.hidden = !G;
      return G && keys.replaceChildren(h('span', { class: 'scale' }, fv(G.lo), h('i', { style: o.colors ? `background: ${rampCSS(o.colors)}` : null }), fv(G.hi)));
    }
    const key = (k, t, c, line, v) => h('button', {
      type: 'button', class: 'key', 'aria-pressed': String(!off.has(k)), style: `--c: ${c}`,
      onclick: () => {
        off.has(k) ? off.delete(k) : off.add(k);
        draw();
      },
    }, h('i', { class: line ? 'ln' : null }), t, v != null && h('b', {}, v));
    const line = s => type === 'radar' || !/bar|area|scatter/.test(s.type || type);
    const vals = s => rows.map(r => num(r[s.key])).filter(Number.isFinite);
    if (!round && o.legend === 'table') { // each series with its stats, like mean, max and min
      const stats = o.stats || ['mean', 'max', 'min'], NAMES = { mean: 'Mean', max: 'Max', min: 'Min', last: 'Last', sum: 'Total' };
      const calc = (s, k) => {
        const v = vals(s), sum = v.reduce((a, b) => a + b, 0);
        return !v.length ? null : k === 'mean' ? sum / v.length : k === 'max' ? Math.max(...v) : k === 'min' ? Math.min(...v) : k === 'sum' ? sum : v.at(-1);
      };
      keys.className = 'ui-legend table';
      return keys.replaceChildren(h('table', {}, h('thead', {}, h('tr', {}, h('th', {}, 'Name'), stats.map(k => h('th', {}, NAMES[k] || k)))),
        h('tbody', {}, S.map(s => h('tr', {}, h('td', {}, key(s.key, s.label, s.paint[0], line(s))), stats.map(k => h('td', {}, fv(calc(s, k), s))))))));
    }
    if (!round && o.legend === 'share') { // each series' share of everything shown, in big figures
      const sums = S.map(s => vals(s).reduce((a, b) => a + Math.abs(b), 0)), all = S.reduce((a, s, i) => a + (off.has(s.key) ? 0 : sums[i]), 0);
      keys.className = 'ui-legend share';
      return keys.replaceChildren(...S.map((s, i) => key(s.key, s.label, s.paint[0], line(s), off.has(s.key) || !all ? '–' : format(sums[i] / all * 100, { unit: '%', digits: 1 }))));
    }
    const s0 = shown()[0] || S[0];
    const items = round ? rows.map((r, i) => ['#' + i, lab(i), paint(null, i, rows.length)[0], fv(num(r[s0?.key]), s0), false])
      : S.map(s => [s.key, s.label, s.paint[0], null, line(s)]);
    keys.hidden = !(o.legend ?? items.length > 1);
    keys.replaceChildren(...items.map(([k, t, c, v, ln]) => key(k, t, c, ln, v)));
  };

  const summary = () => {
    const name = o.label ?? 'Chart', s0 = shown()[0] || S[0];
    if (!G) return name + ': no data yet';
    if (round) return name + ': ' + rows.map((r, i) => `${lab(i)} ${fv(num(r[s0.key]), s0)}`).join(', ');
    return name + ': ' + shown().map(s => {
      const v = rows.map(r => num(r[s.key])).filter(Number.isFinite);
      return v.length ? `${s.label} from ${fv(Math.min(...v), s)} to ${fv(Math.max(...v), s)}, latest ${fv(v.at(-1), s)}` : `${s.label}: no data`;
    }).join('; ');
  };

  // tell makes the charts synced with this one show the same moment (or nothing, with null)
  const tell = i => {
    if (!o.sync) return;
    for (const ref of linked.get(o.sync) || []) {
      const c = ref.deref();
      if (!c) linked.get(o.sync).delete(ref);
      else if (c !== el && c.isConnected) c.follow(i == null || !rows[i] ? null : X != null ? rows[i][X] : i);
    }
  };
  const hide = quiet => {
    if (cur != null && quiet !== true) tell(null);
    cur = null;
    tip.hidden = true;
    hov?.replaceChildren();
  };
  const show = (c, quiet) => {
    if (!G || c == null) return hide(quiet);
    cur = Array.isArray(c) ? [Math.min(c[0], G.n - 1), Math.min(c[1], G.m - 1)] : Math.min(c, G.n - 1);
    hov.replaceChildren();
    const m = G.mark(cur);
    tip.replaceChildren(...[m.title && h('small', {}, m.title),
      ...m.lines.map(([color, v, l]) => h('div', { style: `--c: ${color}` }, h('i'), h('b', {}, v), l && h('span', {}, l)))].filter(Boolean));
    tip.hidden = false;
    const w = tip.offsetWidth, th = tip.offsetHeight;
    tip.style.left = Math.max(0, m.x + 14 + w > box.clientWidth ? m.x - 14 - w : m.x + 14) + 'px';
    tip.style.top = clamp(m.y - th / 2, 0, Math.max(0, box.clientHeight - th)) + 'px';
    if (quiet !== true && m.at != null) tell(m.at);
  };
  // note shows an annotation's time and text by its marker at x, in place of the data readout
  const note = (when, text, color, x) => {
    hide();
    tip.replaceChildren(h('small', {}, when), h('div', { style: `--c: ${color}; white-space: normal; max-width: 260px; overflow-wrap: anywhere` }, h('i'), String(text ?? '')));
    tip.hidden = false;
    const w = tip.offsetWidth;
    tip.style.left = Math.max(0, x + 10 + w > box.clientWidth ? x - 10 - w : x + 10) + 'px';
    tip.style.top = '0px';
  };
  // follow shows the row nearest x (from a synced chart), or hides the readout
  el.follow = x => {
    if (!G || round || type === 'heatmap' || type === 'radar') return;
    if (x == null) return hide(true);
    let best = null, d = Infinity;
    rows.forEach((r, i) => {
      const v = X != null ? r[X] : i, e = v instanceof Date || typeof v === 'number' ? Math.abs(Number(v) - Number(x)) : String(v) === String(x) ? 0 : Infinity;
      if (e < d) [best, d] = [i, e];
    });
    best == null ? hide(true) : show(best, true);
  };
  if (o.sync) (linked.get(o.sync) || linked.set(o.sync, new Set()).get(o.sync)).add(new WeakRef(el));

  const draw = () => {
    const W = box.clientWidth, H = box.clientHeight;
    if (!W || !H) return;
    const focused = plot.querySelector('.note:focus')?.dataset.k; // a redraw keeps a focused annotation focused
    plot.setAttribute('viewBox', `0 0 ${W} ${H}`);
    plot.replaceChildren();
    G = rows.length && S.length ? (round ? pie : type === 'radar' ? radar : type === 'heatmap' ? heat : type === 'hbar' ? hbars : cartesian)(W, H) : null;
    if (!G) add('text', { class: 'none', x: W / 2, y: H / 2, 'text-anchor': 'middle' }, 'No data yet');
    plot.append(hov = svg('g', { class: 'hov' }));
    legend();
    plot.setAttribute('aria-label', summary());
    cur != null && G ? show(cur, true) : hide(true); // a redraw doesn't move the synced charts
    if (focused != null) plot.querySelector(`.note[data-k="${focused}"]`)?.focus();
  };
  new ResizeObserver(draw).observe(box);

  if (o.hover !== false) {
    box.tabIndex = 0;
    const at = e => {
      const b = plot.getBoundingClientRect();
      return G?.pick(e.clientX - b.left, e.clientY - b.top);
    };
    plot.addEventListener('pointermove', e => show(at(e)));
    plot.addEventListener('pointerdown', e => show(at(e)));
    plot.addEventListener('pointerleave', e => e.pointerType === 'mouse' && hide());
    box.addEventListener('focus', () => G && box.matches(':focus-visible') && show(G.key ? G.key(null, 'End') : G.n - 1));
    box.addEventListener('blur', hide);
    box.addEventListener('keydown', e => {
      const c = G && (G.key ? G.key(cur, e.key) : stepKey(cur, e.key, G.n));
      if (c != null) {
        e.preventDefault();
        show(c);
      } else if (e.key === 'Escape') hide();
    });
  }

  if (o.detail) {
    const more = button('', () => openDetail(), { icon: 'maximize', title: 'Open larger', small: true });
    more.classList.add('more');
    box.append(more);
  }
  const openDetail = async () => {
    const title = o.label ?? 'Chart', big = chart([], { ...o, annotations: notes, detail: false, height: Math.round(clamp(innerHeight * 0.55, 200, 460)) });
    const list = h('div', { class: 'ui-detail-table', hidden: true });
    const d = h('dialog', { class: 'modal ui-detail', 'aria-label': title, onclose: () => leave(d), onclick: e => e.target === d && d.close() },
      h('div', { class: 'ui-spread' }, h('h2', {}, title), row(
        segmented(['Chart', 'Table'], 'Chart', v => {
          big.hidden = v === 'Table';
          list.hidden = v !== 'Table';
        }, { label: 'View' }),
        button('', () => d.close(), { icon: 'x', title: 'Close' }))),
      big, list);
    document.body.append(d);
    d.showModal();
    let full = rows;
    if (typeof o.detail === 'function') {
      const wait = spinner();
      big.hidden = true;
      big.before(wait);
      try {
        full = (await o.detail()) || [];
      } catch (e) {
        full = [];
        big.after(empty(e.message || 'Could not load the data'));
      } finally {
        wait.remove();
        big.hidden = !list.hidden;
      }
    }
    big.set(full);
    const col = (key, label, s) => ({ key, label, unit: s.unit ?? o.unit, digits: o.digits });
    const cols = [{ key: '_x', label: o.xLabel ?? (span ? 'Time' : X ?? '#') },
      ...S.flatMap(s => [col(s.key, s.label, s), ...s.band ? [col(s.band[0], s.label + ' lowest', s), col(s.band[1], s.label + ' highest', s)] : []])];
    list.replaceChildren(table(cols, full.map((r, i) => r !== null && typeof r === 'object' ? { ...r, _x: X != null ? xText(r[X]) : i + 1 } : { value: r, _x: i + 1 })));
  };

  el.set = list => {
    rows = (list || []).slice(-(o.keep ?? 1000)).map(r => r !== null && typeof r === 'object' ? r : { value: r });
    S = (o.series || Object.keys(rows[0] || {}).filter(k => k !== X && rows.some(r => typeof r[k] === 'number'))).map((s, i, all) => {
      s = typeof s === 'string' ? { key: s } : s;
      return { ...s, label: s.label ?? (s.key === 'value' ? o.label ?? 'Value' : s.key), paint: paint(s.tone, i, all.length) };
    });
    const t = X != null ? rows.map(r => r[X]).filter(v => v instanceof Date).map(Number) : [];
    span = t.length ? Math.max(...t) - Math.min(...t) : 0;
    draw();
    return el;
  };
  el.push = r => el.set([...rows, r]);
  el.setAnnotations = list => {
    notes = list || [];
    draw();
    return el;
  };
  return el.set(data);
}

// annotations fetches the annotations from from to to (Dates or ms) that the viewer may see, ready for a chart's
// annotations option; { tags: ['deploy'], dashboard: slug, feed: 'desk/system' } narrows them to those tags and
// to that dashboard's or that feed's (plus the ones for everywhere).
export async function annotations(from, to, { tags, dashboard, feed } = {}) {
  const q = new URLSearchParams({ from: +from, to: +to });
  if (tags?.length) q.set('tags', [].concat(tags).join(','));
  if (dashboard) q.set('dashboard', dashboard);
  if (feed) q.set('feed', feed);
  const r = await fetch('/api/annotations?' + q);
  if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
  return (await r.json()).map(a => ({ ...a, t: a.time }));
}

// stat is a big number with its unit, a label above and a line below. trend shows a change with an arrow.
// size is xl, lg or md. set(value, { sub, trend }) updates it.
export function stat(value, { label, icon: ic, unit = '', digits, sub, trend, tone, warn, bad, size = 'xl' } = {}) {
  const num = h('b'), arrow = h('span', { class: 'trend' }), line = h('span', { class: 'sub' });
  const el = h('div', { class: 'ui-stat' }, label != null && h('span', { class: 'ui-label' }, ic && icon(ic, 12), label),
    h('div', { class: 'v', 'data-size': size }, num, unit && h('small', { class: /^[%°]/.test(unit) ? 'tight' : null }, unit), arrow), line);
  el.set = (v, o = {}) => {
    num.textContent = format(v, { digits });
    setTone(el, level(v, { warn, bad }) || tone);
    const t = 'trend' in o ? o.trend : trend;
    arrow.hidden = t == null || !Number.isFinite(+t);
    if (!arrow.hidden) arrow.replaceChildren(icon(t < 0 ? 'arrow-down' : 'arrow-up', 12), format(Math.abs(t), { digits, unit }));
    line.textContent = ('sub' in o ? o.sub : sub) ?? '';
    return el;
  };
  return el.set(value);
}

const prim = v => v === null || typeof v !== 'object';

// keyValue lists an object's keys and values: primitives as text, lists of them comma-joined, anything else
// as compact JSON. set(data) updates it.
export function keyValue(data) {
  const el = h('dl', { class: 'kv' });
  el.set = d => {
    el.replaceChildren(...Object.entries(d || {}).flatMap(([k, v]) => [h('dt', {}, k),
      h('dd', {}, prim(v) ? String(v) : Array.isArray(v) && v.every(prim) ? v.map(String).join(', ') : h('code', {}, JSON.stringify(v)))]));
    return el;
  };
  return el.set(data);
}

// table shows rows under column headings. columns are keys, or { key, label, unit, digits, align, format, type, href }
// where format(value, row) returns the cell. type 'check' shows true and false as ✓ Yes and ✕ No badges (yes and no
// change the words); type 'badge' shows the value as a badge, toned by tones: { Online: 'good' }. href(row) makes the
// cell a link. Rows are objects (or arrays, in column order). Numbers are right-aligned. sort: true sorts the rows by
// a column when its heading is clicked; striped: true shades every other row. When it's narrow, checks show only ✓ and
// ✕, and when it still doesn't fit it scrolls sideways. set(rows) updates it.
export function table(cols, rows, { empty: none = 'Nothing yet', sort, striped } = {}) {
  const c = cols.map(x => typeof x === 'string' ? { key: x } : x);
  const cell = (r, i) => Array.isArray(r) ? r[i] : r[c[i].key];
  let list = [], by = -1, dir = 1;
  const heads = c.map((x, i) => h('th', { scope: 'col' }, sort ? h('button', { type: 'button', class: 'sort', onclick: () => {
    dir = by === i ? -dir : 1;
    by = i;
    draw();
  } }, x.label ?? x.key, icon('arrow-up', 12)) : x.label ?? x.key));
  const body = h('tbody');
  const el = h('div', { class: 'ui-table-wrap' }, h('table', { class: 'ui-table' + (striped ? ' striped' : '') }, h('thead', {}, h('tr', {}, heads)), body));
  const check = (v, x) => {
    const b = badge(v ? x.yes ?? 'Yes' : x.no ?? 'No', v ? 'good' : 'bad', { icon: v ? 'check' : 'x' });
    b.classList.add('check');
    return b;
  };
  const show = (x, v, r, n) => { // a cell's content, by the column's type
    const t = x.format ? x.format(v, r) : x.type === 'check' ? (v == null || v === '' ? '—' : check(v, x))
      : x.type === 'badge' ? (v == null || v === '' ? '' : badge(v, x.tones?.[v] ?? 'neutral')) : n ? format(v, x) : v ?? '';
    const url = x.href?.(r);
    return url ? h('a', { href: url, target: /^https?:/.test(url) ? '_blank' : null, rel: 'noopener' }, t) : t;
  };
  const blank = v => v == null || v === '';
  const order = (a, b) => {
    const x = cell(a, by), y = cell(b, by);
    if (blank(x) || blank(y)) return blank(x) - blank(y); // empty cells last, either way
    return (typeof x === 'number' && typeof y === 'number' ? x - y : String(x).localeCompare(String(y), undefined, { numeric: true })) * dir;
  };
  const draw = () => {
    const num = c.map((x, i) => x.align === 'right' || x.align !== 'left' && !x.type && list.some(r => typeof cell(r, i) === 'number'));
    heads.forEach((th, i) => {
      th.classList.toggle('num', num[i]);
      if (sort) th.setAttribute('aria-sort', by !== i ? 'none' : dir > 0 ? 'ascending' : 'descending');
    });
    const shown = by < 0 ? list : [...list].sort(order);
    body.replaceChildren(...(shown.length ? shown.map(r => h('tr', {}, c.map((x, i) => {
      const v = cell(r, i);
      return h('td', { class: num[i] ? 'num' : null }, show(x, v, r, num[i]));
    }))) : [h('tr', {}, h('td', { colSpan: c.length, class: 'none' }, none))]));
  };
  el.set = rows => {
    list = rows || [];
    draw();
    return el;
  };
  return el.set(rows);
}

// spinner shows something is loading: kind ring, dots, scan (a dot going back and forth along a row) or spokes, size
// in pixels. empty is a placeholder for no data.
export function spinner(label = 'Loading', { kind = 'ring', size } = {}) {
  const n = { dots: 3, spokes: 8, scan: 5 }[kind] || 0;
  return h('span', { class: 'ui-spin' + (n ? ' ' + kind : ''), role: 'status', 'aria-label': label, style: size ? `--size: ${size}px` : null },
    Array.from({ length: n }, (_, i) => h('i', { style: `--i: ${i}` })), kind === 'scan' && h('b'));
}
export const empty = (text, ic = 'info') => h('div', { class: 'ui-empty' }, icon(ic, 20), h('span', {}, text));

// ---- more inputs

const decimals = step => (String(step).split('.')[1] || '').length;
const snapTo = (v, min, max, step) => clamp(+(Math.round((v - min) / step) * step + min).toFixed(6), min, max);

// knob is a round control from min to max, turned by dragging around it, with the arrow keys, or with the mouse
// wheel over it. look 'arc' is a ring with the value inside; 'dial' is a raised knob with a pointer, a ring of
// dots and − and + buttons. It calls back as it turns, or once let go with live: false.
export function knob(value, onchange, { min = 0, max = 100, step = 1, unit = '', digits, label, size = 120, look = 'arc', tone, live = true } = {}) {
  const dial = look === 'dial', A0 = 135, SWEEP = 270, N = 21; // 270° from the bottom left, open at the bottom
  const at = (deg, r) => [50 + r * Math.cos(deg * Math.PI / 180), 50 + r * Math.sin(deg * Math.PI / 180)];
  const face = svg('svg', { viewBox: '0 0 100 100', 'aria-hidden': 'true' });
  let v = snapTo(value == null ? min : +value, min, max, step), parts;
  if (dial) {
    const dots = Array.from({ length: N }, (_, i) => {
      const [cx, cy] = at(A0 + SWEEP * i / (N - 1), 46);
      return svg('circle', { cx: cx.toFixed(2), cy: cy.toFixed(2), r: 2.4, class: 'tick' });
    });
    const needle = svg('line', { class: 'needle' });
    face.append(...dots, svg('circle', { cx: 50, cy: 50, r: 34, class: 'cap' }), needle);
    parts = p => {
      dots.forEach((d, i) => d.classList.toggle('on', i <= Math.round(p * (N - 1))));
      const [x1, y1] = at(A0 + SWEEP * p, 20), [x2, y2] = at(A0 + SWEEP * p, 28);
      Object.entries({ x1, y1, x2, y2 }).forEach(([k, n]) => needle.setAttribute(k, n.toFixed(2)));
    };
  } else {
    const d = 'M 21.7 78.3 A 40 40 0 1 1 78.3 78.3', val = svg('path', { d, pathLength: 100, class: 'val' }), dot = svg('circle', { r: 7, class: 'handle' });
    face.classList.add('ui-arc');
    face.append(svg('path', { d, pathLength: 100, class: 'track' }), val, dot);
    parts = p => {
      val.style.strokeDasharray = `${p * 100} 100`;
      val.style.opacity = p > 0 ? 1 : 0;
      const [x, y] = at(A0 + SWEEP * p, 40);
      dot.setAttribute('cx', x.toFixed(2));
      dot.setAttribute('cy', y.toFixed(2));
    };
  }
  const num = h('b');
  const turn = h('div', { role: 'slider', tabindex: 0, 'aria-label': label, 'aria-valuemin': min, 'aria-valuemax': max }, face,
    h('div', { class: 'in' }, num, label != null && !dial && h('small', {}, label)));
  const show = () => {
    parts((v - min) / (max - min || 1));
    num.textContent = format(v, { unit, digits: digits ?? decimals(step) });
    turn.setAttribute('aria-valuenow', v);
    turn.setAttribute('aria-valuetext', num.textContent);
  };
  const go = (n, fire = true) => {
    n = snapTo(n, min, max, step);
    if (n === v) return;
    v = n;
    show();
    if (fire) onchange?.(v);
  };
  const angle = e => {
    const r = turn.getBoundingClientRect();
    const t = ((Math.atan2(e.clientY - r.top - r.height / 2, e.clientX - r.left - r.width / 2) * 180 / Math.PI - A0) % 360 + 360) % 360;
    return min + (t <= SWEEP ? t : t < SWEEP + (360 - SWEEP) / 2 ? SWEEP : 0) / SWEEP * (max - min); // in the gap: the nearer end
  };
  let start = null;
  turn.addEventListener('pointerdown', e => {
    if (e.button) return;
    start = v;
    turn.setPointerCapture(e.pointerId);
    turn.focus();
    go(angle(e), live);
    e.preventDefault();
  });
  turn.addEventListener('pointermove', e => {
    if (start == null) return;
    const n = angle(e);
    if (Math.abs(n - v) <= (max - min) / 2) go(n, live); // not across the gap, from one end to the other
  });
  const end = () => {
    if (start != null && !live && v !== start) onchange?.(v);
    start = null;
  };
  turn.addEventListener('pointerup', end);
  turn.addEventListener('pointercancel', end);
  turn.addEventListener('keydown', e => {
    const big = Math.max(step, (max - min) / 10);
    const n = { ArrowUp: v + step, ArrowRight: v + step, ArrowDown: v - step, ArrowLeft: v - step, PageUp: v + big, PageDown: v - big, Home: min, End: max }[e.key];
    if (n == null) return;
    e.preventDefault();
    go(n);
  });
  wheelSteps(turn, s => go(v + s * step));
  const el = h('div', { class: 'ui-knob' + (dial ? ' dial' : ''), style: `--size: ${size}px` }, turn,
    dial && [button('', () => go(v - step), { icon: 'minus', title: 'Less', small: true }), button('', () => go(v + step), { icon: 'plus', title: 'More', small: true })]);
  setTone(el, tone);
  show();
  return wire(el, () => v, x => {
    v = snapTo(x == null ? min : +x, min, max, step);
    show();
  });
}

const hexRgb = s => {
  const m = /^#?([0-9a-f]{3}|[0-9a-f]{6})$/i.exec(String(s ?? '').trim());
  if (!m) return null;
  const x = m[1].length === 3 ? [...m[1]].map(c => c + c).join('') : m[1];
  return [0, 2, 4].map(i => parseInt(x.slice(i, i + 2), 16));
};
const rgbHex = rgb => '#' + rgb.map(c => Math.round(c).toString(16).padStart(2, '0')).join('');
function rgbHsv([r, g, b]) {
  [r, g, b] = [r / 255, g / 255, b / 255];
  const mx = Math.max(r, g, b), d = mx - Math.min(r, g, b);
  const hue = !d ? 0 : mx === r ? ((g - b) / d + 6) % 6 : mx === g ? (b - r) / d + 2 : (r - g) / d + 4;
  return [hue * 60, mx ? d / mx : 0, mx];
}
const hsvRgb = (H, S, V) => [5, 3, 1].map(n => {
  const k = (n + H / 60) % 6;
  return (V - V * S * Math.max(0, Math.min(k, 4 - k, 1))) * 255;
});

// colorPicker picks a color as #rrggbb: a swatch that opens a picker (saturation and brightness, hue and the hex
// code), or the picker itself with inline: true. swatches are colors to pick with one click. It calls back when you
// let go, or while dragging with live: true.
export function colorPicker(value, onchange, { label = 'Color', swatches, inline, live } = {}) {
  let [H, S, V] = rgbHsv(hexRgb(value) || [59, 108, 246]), trig;
  const hex = () => rgbHex(hsvRgb(H, S, V));
  let last = hex();
  const thumb = h('i', { class: 'thumb' }), chip = h('i', { class: 'chip' }), words = h('span');
  const area = h('div', { class: 'sv', role: 'slider', tabindex: 0, 'aria-label': 'Saturation and brightness' }, thumb);
  const hue = h('input', { type: 'range', class: 'hue', min: 0, max: 359, step: 1, 'aria-label': 'Hue' });
  const commit = () => {
    const x = hex();
    if (x !== last) onchange?.(last = x);
  };
  const show = () => {
    const x = hex();
    area.style.setProperty('--hue', H);
    for (const e of [area, chip, trig]) e?.style.setProperty('--c', x);
    thumb.style.left = S * 100 + '%';
    thumb.style.top = (1 - V) * 100 + '%';
    hue.value = H;
    box.set(x);
    words.textContent = x;
    area.setAttribute('aria-valuetext', `saturation ${Math.round(S * 100)}%, brightness ${Math.round(V * 100)}%`);
  };
  const take = c => {
    const rgb = hexRgb(c);
    if (rgb) {
      const [h2, s2, v2] = rgbHsv(rgb);
      [H, S, V] = [s2 ? h2 : H, s2, v2]; // greys keep the hue they had
    }
    show();
    commit();
  };
  const box = input('', take, { label: 'Hex code', placeholder: '#3b6cf6' });
  let dragging = false;
  const drag = e => {
    const r = area.getBoundingClientRect();
    S = clamp((e.clientX - r.left) / r.width, 0, 1);
    V = 1 - clamp((e.clientY - r.top) / r.height, 0, 1);
    show();
    if (live) commit();
  };
  area.addEventListener('pointerdown', e => {
    if (e.button) return;
    dragging = true;
    area.setPointerCapture(e.pointerId);
    area.focus();
    drag(e);
    e.preventDefault();
  });
  area.addEventListener('pointermove', e => dragging && drag(e));
  for (const ev of ['pointerup', 'pointercancel']) area.addEventListener(ev, () => dragging && (dragging = false, commit()));
  area.addEventListener('keydown', e => {
    const d = e.shiftKey ? 0.1 : 0.01, k = e.key;
    if (k === 'ArrowLeft' || k === 'ArrowRight') S = clamp(S + (k === 'ArrowRight' ? d : -d), 0, 1);
    else if (k === 'ArrowUp' || k === 'ArrowDown') V = clamp(V + (k === 'ArrowUp' ? d : -d), 0, 1);
    else return;
    e.preventDefault();
    show();
    commit();
  });
  hue.addEventListener('input', () => {
    H = +hue.value;
    show();
    if (live) commit();
  });
  hue.addEventListener('change', commit);
  const panel = h('div', { class: 'ui-color' }, area, hue, h('div', { class: 'ui-row' }, chip, box),
    swatches?.length && h('div', { class: 'swatches' }, swatches.map(c => h('button', { type: 'button', class: 'swatch', style: `--c: ${c}`, title: c, 'aria-label': c, onclick: () => take(c) }))));
  if (!inline) {
    trig = h('button', { type: 'button', class: 'ui-pick', 'aria-haspopup': 'dialog', 'aria-expanded': 'false' }, h('i', { class: 'chip' }), h('span', { class: 'ui-sr' }, label + ': '), words);
    const p = pop('ui-popcard', panel);
    trig.addEventListener('click', toggler(trig, () => p));
  }
  show();
  return wire(trig || panel, () => last, v => {
    const rgb = hexRgb(v);
    if (!rgb) return;
    [H, S, V] = rgbHsv(rgb);
    last = hex();
    show();
  });
}

// pad is a 2D control, the "matrix": a point moved around an area, like a light's warmth (x) and brightness (y),
// as { x, y }. Lines through the middle split it into four quarters, with each range's ends at their ends. x and y
// are { min, max, step, unit, label }, each with its own range, like x from -100 to 100 and y from 0 to 100. With
// curve: true the value is a list of points joined by a smooth line, like a fan curve (temperature → fan speed),
// over a grid. Drag a point, or focus it and use the arrow keys (Shift for steps of 10). It calls back while
// dragging, or once let go with live: false.
export function pad(value, onchange, { x: xo, y: yo, height = 200, curve, live = true, label } = {}) {
  const X = { min: 0, max: 100, step: 1, unit: '', label: 'X', ...xo }, Y = { min: 0, max: 100, step: 1, unit: '', label: 'Y', ...yo };
  const bg = svg('rect', { class: 'bg', x: 0.5, y: 0.5, rx: 6 }), rules = svg('g'), cross = svg('path', { class: 'cross' }), line = svg('path', { class: 'line' }), dots = svg('g');
  const plot = svg('svg', { class: 'plot' });
  plot.append(bg, rules, cross, line, dots);
  const box = h('div', { class: 'box', style: `height: ${height}px` }, plot), out = h('output', { 'aria-live': 'polite' });
  const el = h('div', { class: 'ui-pad', role: 'group', 'aria-label': label }, box, out);
  let pts = [], marks = [], W = 0, Ht = height, active = 0, held = null;
  const px = p => [(p.x - X.min) / (X.max - X.min) * W, Ht - (p.y - Y.min) / (Y.max - Y.min) * Ht];
  const say = p => `${X.label} ${format(p.x, { unit: X.unit, digits: X.digits ?? decimals(X.step) })} · ${Y.label} ${format(p.y, { unit: Y.unit, digits: Y.digits ?? decimals(Y.step) })}`;
  const draw = () => {
    if (!W) return;
    bg.setAttribute('width', W - 1);
    bg.setAttribute('height', Ht - 1);
    if (curve) { // a graph: rules to read it by
      const inner = A => ticks(A.min, A.max, Math.max(2, Math.round((A === X ? W : Ht) / 70)), true, true).out.filter(v => v > A.min && v < A.max);
      rules.replaceChildren(
        ...inner(X).map(v => svg('path', { class: 'rule', d: `M${Math.round(px({ x: v, y: Y.min })[0]) + 0.5} 0V${Ht}` })),
        ...inner(Y).map(v => svg('path', { class: 'rule', d: `M0 ${Math.round(px({ x: X.min, y: v })[1]) + 0.5}H${W}` })));
    } else { // two values: a line through the middle of each, making four quarters, with the ends of each range
      const cx = Math.round(W / 2) + 0.5, cy = Math.round(Ht / 2) + 0.5, f = (v, A) => format(v, { unit: A.unit, digits: A.digits ?? decimals(A.step) });
      const end = (t, x, y, anchor) => {
        const e = svg('text', { class: 'lim', x, y, 'text-anchor': anchor });
        e.textContent = t;
        return e;
      };
      rules.replaceChildren(svg('path', { class: 'rule mid', d: `M${cx} 0V${Ht}M0 ${cy}H${W}` }),
        end(f(X.min, X), 6, cy - 5, 'start'), end(f(X.max, X), W - 6, cy - 5, 'end'),
        end(f(Y.max, Y), cx + 5, 13, 'start'), end(f(Y.min, Y), cx + 5, Ht - 6, 'start'));
    }
    const p = pts.map(px);
    marks.forEach((m, i) => {
      m.setAttribute('cx', p[i][0].toFixed(1));
      m.setAttribute('cy', p[i][1].toFixed(1));
      m.setAttribute('aria-valuetext', say(pts[i]));
    });
    cross.setAttribute('d', curve || !p.length ? '' : `M${p[0][0].toFixed(1)} 0V${Ht}M0 ${p[0][1].toFixed(1)}H${W}`);
    line.setAttribute('d', curve && p.length > 1 ? curvePath(p, 'smooth') : '');
    out.textContent = pts[active] ? say(pts[active]) : '';
  };
  const fire = () => onchange?.(curve ? pts.map(p => ({ ...p })) : { ...pts[0] });
  const put = (i, x, y) => {
    const lo = curve && i > 0 ? pts[i - 1].x + X.step : X.min, hi = curve && i < pts.length - 1 ? pts[i + 1].x - X.step : X.max;
    pts[i] = { x: clamp(snapTo(x, X.min, X.max, X.step), lo, hi), y: snapTo(y, Y.min, Y.max, Y.step) }; // points stay in order
    active = i;
    draw();
  };
  const key = (e, i) => {
    const m = { ArrowLeft: [-X.step, 0], ArrowRight: [X.step, 0], ArrowUp: [0, Y.step], ArrowDown: [0, -Y.step] }[e.key], d = e.shiftKey ? 10 : 1;
    if (!m) return;
    e.preventDefault();
    put(i, pts[i].x + m[0] * d, pts[i].y + m[1] * d);
    fire();
  };
  const build = v => {
    pts = (curve ? v || [] : [v || { x: (X.min + X.max) / 2, y: (Y.min + Y.max) / 2 }]).map(p => ({ x: +p.x, y: +p.y }));
    if (curve) pts.sort((a, b) => a.x - b.x);
    if (marks.length !== pts.length) {
      marks = pts.map((_, i) => {
        const m = svg('circle', { class: 'pt', r: 7, tabindex: 0, role: 'slider', 'aria-label': curve ? `Point ${i + 1}` : label || 'Position' });
        m.addEventListener('focus', () => {
          active = i;
          draw();
        });
        m.addEventListener('keydown', e => key(e, i));
        return m;
      });
      dots.replaceChildren(...marks);
    }
    active = clamp(active, 0, pts.length - 1);
    draw();
  };
  const where = e => {
    const r = box.getBoundingClientRect(), x = e.clientX - r.left, y = e.clientY - r.top;
    return [X.min + x / W * (X.max - X.min), Y.min + (Ht - y) / Ht * (Y.max - Y.min), x, y];
  };
  box.addEventListener('pointerdown', e => {
    if (e.button || !pts.length) return;
    const [vx, vy, x, y] = where(e);
    let i = 0;
    if (curve) { // the nearest point, if it's close
      const d = pts.map(px).map(q => Math.hypot(q[0] - x, q[1] - y));
      i = d.indexOf(Math.min(...d));
      if (!(d[i] < 24)) return;
    }
    held = i;
    box.setPointerCapture(e.pointerId);
    marks[i].focus({ preventScroll: true });
    if (!curve) {
      put(i, vx, vy);
      if (live) fire();
    }
    e.preventDefault();
  });
  box.addEventListener('pointermove', e => {
    if (held == null) return;
    const [vx, vy] = where(e);
    put(held, vx, vy);
    if (live) fire();
  });
  const end = () => {
    if (held != null && !live) fire();
    held = null;
  };
  box.addEventListener('pointerup', end);
  box.addEventListener('pointercancel', end);
  new ResizeObserver(() => {
    W = box.clientWidth;
    Ht = box.clientHeight;
    draw();
  }).observe(box);
  build(value);
  return wire(el, () => curve ? pts.map(p => ({ ...p })) : { ...pts[0] }, build);
}

// toggleButton is a button that stays pressed until it's pressed again, like Mute. on: { text, icon } shows instead
// while pressed (Mute → Unmute); round: true makes it a big round button with the text below. It calls back with
// true or false.
export function toggleButton(text, pressed, onchange, { icon: ic, on, round, title } = {}) {
  let v = !!pressed;
  const b = h('button', { type: 'button', class: 'ui-press' + (round ? ' round' : ''), title });
  const show = () => {
    const s = v && on ? { text, icon: ic, ...on } : { text, icon: ic };
    b.replaceChildren(...(round ? [h('span', { class: 'face' }, s.icon && icon(s.icon, 22)), h('small', {}, s.text)] : [s.icon && icon(s.icon, 16), s.text].filter(Boolean)));
    b.classList.toggle('pressed', v);
    if (!on) b.setAttribute('aria-pressed', v); // with on, the changing text says it
  };
  b.addEventListener('click', () => {
    v = !v;
    show();
    onchange?.(v);
  });
  show();
  return wire(b, () => v, x => {
    v = !!x;
    show();
  });
}

// textarea is a text box of several lines, rows tall; mono for code. It calls back when you leave it, or as you
// type with live: true.
export function textarea(value, onchange, { label, placeholder, rows = 4, live, mono } = {}) {
  const t = h('textarea', { class: 'ui-textarea' + (mono ? '' : ' prose'), rows, placeholder, 'aria-label': label, value: value ?? '' });
  t.addEventListener(live ? 'input' : 'change', () => onchange?.(t.value));
  t.set = v => {
    t.value = v ?? '';
    return t;
  };
  return t;
}

async function copyText(s) {
  if (navigator.clipboard && isSecureContext) return navigator.clipboard.writeText(s);
  const t = h('textarea', { value: s, style: 'position: fixed; opacity: 0' }); // plain http has no clipboard API
  document.body.append(t);
  t.select();
  document.execCommand('copy');
  t.remove();
}

// output is text to read but not edit, like a command's output or a log: monospace unless mono: false, with copy and
// "open larger" buttons (larger: false leaves that out; the larger view keeps up with new lines). set(text) replaces
// it; push(line) adds a line, keeping the last keep lines, and follows the end unless you've scrolled up.
export function output(text, { label, mono = true, copy = true, height = 200, keep = 500, larger = true } = {}) {
  const pre = h('pre', { tabindex: 0, 'aria-label': label, style: `max-height: ${height}px` });
  const copyBtn = copy && button('', async () => {
    await copyText(pre.textContent);
    copyBtn.replaceChildren(icon('check', 14));
    setTimeout(() => copyBtn.replaceChildren(icon('copy', 14)), 1500);
  }, { icon: 'copy', title: 'Copy', small: true });
  const views = new Set([pre]); // this one, and the larger view while it's open
  const bigBtn = larger && button('', () => {
    const big = h('pre', { tabindex: 0, 'aria-label': label, class: 'big' });
    views.add(big);
    show();
    big.scrollTop = big.scrollHeight;
    expand(label || 'Text', h('div', { class: 'ui-output' + (mono ? '' : ' prose') }, big)).addEventListener('close', () => views.delete(big));
  }, { icon: 'maximize', title: 'Open larger', small: true });
  const el = h('div', { class: 'ui-output' + (mono ? '' : ' prose') }, pre, h('div', { class: 'tools' }, bigBtn, copyBtn));
  let lines = [];
  const show = () => {
    for (const p of views) {
      const atEnd = p.scrollHeight - p.scrollTop - p.clientHeight < 24;
      p.textContent = lines.join('\n');
      if (atEnd) p.scrollTop = p.scrollHeight;
    }
  };
  el.set = t => {
    lines = String(t ?? '').split('\n').slice(-keep);
    show();
    return el;
  };
  el.push = line => {
    lines = [...lines, ...String(line ?? '').split('\n')].slice(-keep);
    show();
    return el;
  };
  return el.set(text);
}

// ---- floating panels: menus, tips and pickers. They're popovers, so they show above everything, dialogs too, and
// a card's edge doesn't cut them off.

const pop = (cls, ...kids) => h('div', { class: 'ui-pop ' + cls, popover: 'auto' }, kids);

// place puts panel by anchor: below it (or above, without room) for 'bottom', centered above for 'above', at its
// right for 'right' (submenus) and 'tip' (bubbles, which go below without room). It keeps it on screen.
function place(anchor, panel, side) {
  const a = anchor.getBoundingClientRect(), p = panel.getBoundingClientRect(), m = 8, W = innerWidth, H = innerHeight, tip = side === 'tip';
  let x, y, at = side;
  if (side === 'right' || tip) {
    x = a.right + (tip ? 10 : 2);
    y = tip ? a.top + a.height / 2 - p.height / 2 : a.top - 5;
    if (x + p.width > W - m) {
      if (tip) at = 'bottom';
      else x = a.left - p.width - 2;
    }
  }
  if (at === 'bottom' || at === 'above') {
    const gap = tip ? 10 : 6, down = a.bottom + gap + p.height <= H - m, up = a.top - gap - p.height >= m;
    at = (at === 'bottom' ? down || !up : !up && down) ? 'bottom' : 'above';
    x = side === 'bottom' ? a.left : a.left + a.width / 2 - (tip ? 20 : p.width / 2);
    y = at === 'bottom' ? a.bottom + gap : a.top - gap - p.height;
  }
  x = clamp(x, m, Math.max(m, W - p.width - m));
  y = clamp(y, m, Math.max(m, H - p.height - m));
  Object.assign(panel.style, { left: x + 'px', top: y + 'px' });
  panel.dataset.at = at; // bubbles point at the anchor from this side
  panel.style.setProperty('--ax', clamp(a.left + a.width / 2 - x, 14, p.width - 14) + 'px');
  panel.style.setProperty('--ay', clamp(a.top + a.height / 2 - y, 14, p.height - 14) + 'px');
}

// openAt shows panel by anchor and keeps it there while the page scrolls. It goes inside the modal dialog the anchor
// is in, if any, since a modal dialog makes everything outside it unclickable (a submenu goes inside its menu, so
// that one stays open). When it closes it leaves the page, and the focus goes back to the anchor.
function openAt(anchor, panel, side = 'bottom', parent = anchor.closest('dialog:modal') || document.body) {
  parent.append(panel);
  panel.showPopover();
  const go = e => e?.target instanceof Node && panel.contains(e.target) || place(anchor, panel, side);
  go();
  anchor.setAttribute('aria-expanded', 'true');
  addEventListener('scroll', go, true);
  addEventListener('resize', go);
  panel.addEventListener('toggle', function done(e) {
    if (e.newState !== 'closed') return;
    panel.removeEventListener('toggle', done);
    removeEventListener('scroll', go, true);
    removeEventListener('resize', go);
    anchor.setAttribute('aria-expanded', 'false');
    const f = document.activeElement;
    if (!f || f === document.body || panel.contains(f)) anchor.focus({ preventScroll: true });
    leave(panel); // once it has faded out
  });
}

// toggler returns a click handler that opens make()'s panel by anchor, or closes it. The click that closed it by
// landing outside it (on the anchor) doesn't open it again.
function toggler(anchor, make, side) {
  let panel, shut = 0;
  return e => {
    if (panel?.matches(':popover-open')) return void panel.hidePopover();
    if (e?.detail !== 0 && performance.now() - shut < 300) return; // detail 0: from the keyboard
    const p = make();
    if (p !== panel) p.addEventListener('beforetoggle', e => e.newState === 'closed' && (shut = performance.now()));
    panel = p;
    openAt(anchor, panel, side);
    return panel;
  };
}

const firstItem = p => p.querySelector(':scope > .ui-mi:not(:disabled)');

// menuPanel builds a menu; top is the menu it's a submenu of.
function menuPanel(items, top) {
  const panel = pop('ui-menu');
  panel.setAttribute('role', 'menu');
  panel.tabIndex = -1;
  top ||= panel;
  let sub = null, hover = 0;
  const later = f => {
    clearTimeout(hover);
    hover = setTimeout(f, 120); // passing over items on the way to a submenu doesn't close it
  };
  const closeSub = () => sub?.matches(':popover-open') && sub.hidePopover();
  const openSub = (b, it, focus) => {
    clearTimeout(hover);
    if (sub?.from !== b || !sub.matches(':popover-open')) {
      closeSub();
      sub = menuPanel(it.items, top);
      sub.from = b;
      sub.addEventListener('pointerenter', () => clearTimeout(hover));
      openAt(b, sub, 'right', panel);
    }
    if (focus) firstItem(sub)?.focus();
  };
  for (const it of items || []) {
    if (it === '-') {
      panel.append(h('hr', { role: 'separator' }));
      continue;
    }
    const check = it.checked != null, more = !!it.items?.length;
    const b = h('button', {
      type: 'button', class: 'ui-mi' + (it.danger ? ' danger' : ''), tabindex: -1, disabled: it.disabled,
      role: check ? 'menuitemcheckbox' : 'menuitem', 'aria-checked': check ? String(!!it.checked) : null,
      'aria-haspopup': more ? 'menu' : null, 'aria-expanded': more ? 'false' : null,
    }, check ? h('span', { class: 'tick' }, it.checked && icon('check', 14)) : it.icon && icon(it.icon, 16), h('span', {}, it.label), more && icon('chevron-right', 14));
    b.addEventListener('pointerenter', () => {
      if (b.disabled) return;
      b.focus({ preventScroll: true });
      later(() => more ? openSub(b, it, false) : closeSub());
    });
    if (more) {
      b.addEventListener('click', () => openSub(b, it, true));
      b.addEventListener('keydown', e => e.key === 'ArrowRight' && (e.preventDefault(), openSub(b, it, true)));
    } else b.addEventListener('click', () => {
      if (check) it.checked = !it.checked;
      top.hidePopover();
      it.onclick?.(it.checked);
    });
    panel.append(b);
  }
  panel.addEventListener('keydown', e => {
    if (e.target.closest('.ui-menu') !== panel) return; // a submenu's
    const list = [...panel.querySelectorAll(':scope > .ui-mi:not(:disabled)')], n = list.length, i = list.indexOf(document.activeElement), k = e.key;
    if (k === 'ArrowDown' || k === 'ArrowUp' || k === 'Home' || k === 'End') {
      e.preventDefault();
      if (n) list[k === 'Home' ? 0 : k === 'End' ? n - 1 : i < 0 ? (k === 'ArrowUp' ? n - 1 : 0) : (i + (k === 'ArrowDown' ? 1 : -1) + n) % n].focus();
    } else if (k === 'ArrowLeft' && top !== panel) {
      e.preventDefault();
      panel.hidePopover();
    } else if (k === 'Tab') top.hidePopover();
  });
  return panel;
}

function menuOn(b, items) {
  b.setAttribute('aria-haspopup', 'menu');
  b.setAttribute('aria-expanded', 'false');
  const open = toggler(b, () => menuPanel(typeof items === 'function' ? items() : items));
  b.addEventListener('click', e => {
    const p = open(e);
    if (p) (e.detail ? p : firstItem(p))?.focus(); // from the keyboard (detail 0), straight to the first item
  });
  return b;
}

// menu is a button that opens a list of items: { label, icon, onclick, checked (true or false makes it a
// checkbox; onclick gets the new state), danger, disabled, items (a submenu) }, or '-' for a line between.
// items can be a function, called each time it opens. Without text it's a ⋯ button (give it a title).
export function menu(text, items, { icon: ic, kind, small, title } = {}) {
  const b = button(text, null, { icon: ic || (text ? null : 'more'), kind, small, title: title || (text ? null : 'More') });
  if (text) b.append(icon('chevron-down', 14));
  return menuOn(b, items);
}

// splitButton is a button for the usual action with an arrow beside it for the others, a menu of items like menu's.
export function splitButton(text, onclick, items, { kind, icon: ic, small, disabled } = {}) {
  const more = button('', null, { icon: 'chevron-down', title: 'More options', small, disabled });
  more.className = [kind, small && 'small', 'more'].filter(Boolean).join(' ');
  return h('div', { class: 'ui-split', role: 'group' }, button(text, onclick, { kind, icon: ic, small, disabled }), menuOn(more, items));
}

// tip is a small ? button that shows text in a bubble when clicked: an explanation to put by a field's label, or
// by anything else, like ui.field(['Every', ui.tip('How often it checks')], control).
export function tip(text, { label = 'More information' } = {}) {
  const b = h('button', { type: 'button', class: 'ui-tipbtn', 'aria-label': label, 'aria-expanded': 'false' }, icon('help', 15));
  if (typeof text === 'string') b.setAttribute('aria-description', text);
  const bubble = pop('ui-bubble', text), open = toggler(b, () => bubble, 'tip');
  b.addEventListener('click', e => {
    e.preventDefault();
    open(e);
  });
  return b;
}

let tipBox, tipWait;
// tooltip shows text above el while the mouse rests on it or it has keyboard focus, like what an icon button does.
// It returns el.
export function tooltip(el, text) {
  if (el.getAttribute('aria-label') !== text) el.setAttribute('aria-description', text);
  el.removeAttribute('title'); // this replaces it
  const hide = () => {
    clearTimeout(tipWait);
    if (tipBox?.owner === el && tipBox.matches(':popover-open')) tipBox.hidePopover();
  };
  const show = () => {
    clearTimeout(tipWait);
    tipWait = setTimeout(() => {
      if (!el.isConnected) return;
      tipBox ||= h('div', { class: 'ui-tooltip', popover: 'manual', role: 'tooltip' });
      if (!tipBox.isConnected) document.body.append(tipBox);
      tipBox.textContent = text;
      tipBox.owner = el;
      if (!tipBox.matches(':popover-open')) tipBox.showPopover();
      place(el, tipBox, 'above');
    }, 400);
  };
  el.addEventListener('pointerenter', e => e.pointerType === 'mouse' && show());
  el.addEventListener('focus', () => el.matches(':focus-visible') && show());
  for (const ev of ['pointerleave', 'pointerdown', 'blur']) el.addEventListener(ev, hide);
  el.addEventListener('keydown', e => e.key === 'Escape' && hide());
  return el;
}

// pickerField is a field showing a value that opens content (a calendar, wheels…) in a floating panel.
function pickerField(text, ic, label, content) {
  const words = h('span', {}, text);
  const b = h('button', { type: 'button', class: 'ui-pick', 'aria-haspopup': 'dialog', 'aria-expanded': 'false' },
    icon(ic, 16), h('span', { class: 'ui-sr' }, label + ': '), words, icon('chevron-down', 14));
  const panel = pop('ui-popcard', content);
  b.addEventListener('click', toggler(b, () => panel));
  b.show = t => (words.textContent = t);
  b.close = () => panel.matches(':popover-open') && panel.hidePopover();
  return b;
}

// ---- tabs

// tabs shows one page at a time under a row of tabs: pages are { label, icon, content, value }, where content is an
// element or a function that builds it the first time its tab opens. Everything outside the tabs stays as it is, so
// a widget keeps what every page shares (a status line, a toolbar) outside: ui.col(status, ui.tabs(pages)).
// value is the page shown first (value, or else label); onchange gets it when another tab is picked.
export function tabs(pages, { value, onchange, label } = {}) {
  const bar = h('div', { class: 'tabbar', role: 'tablist', 'aria-label': label }), body = h('div', { class: 'panels' });
  const all = pages.map(p => {
    const id = 'ui' + ++uid;
    const tab = h('button', { type: 'button', role: 'tab', id: id + 't', 'aria-controls': id, 'aria-selected': 'false', tabindex: -1 }, p.icon && icon(p.icon, 14), p.label);
    const panel = h('div', { role: 'tabpanel', id, 'aria-labelledby': id + 't', hidden: true });
    bar.append(tab);
    body.append(panel);
    return { v: p.value ?? p.label, tab, panel, p, built: false };
  });
  let cur;
  const show = (v, fire) => {
    const t = all.find(x => same(x.v, v)) || all[0];
    if (!t) return;
    for (const x of all) {
      x.tab.setAttribute('aria-selected', x === t);
      x.tab.tabIndex = x === t ? 0 : -1;
      x.panel.hidden = x !== t;
    }
    if (!t.built) {
      const c = typeof t.p.content === 'function' ? t.p.content() : t.p.content;
      if (c != null) t.panel.append(c);
      t.built = true;
    }
    const changed = cur !== t;
    cur = t;
    if (fire && changed) onchange?.(t.v);
  };
  all.forEach(x => x.tab.addEventListener('click', () => show(x.v, true)));
  bar.addEventListener('keydown', e => {
    const j = stepKey(all.indexOf(cur), e.key, all.length);
    if (j == null) return;
    e.preventDefault();
    show(all[j].v, true);
    all[j].tab.focus();
  });
  show(value ?? all[0]?.v, false);
  return wire(h('div', { class: 'ui-tabs' }, bar, body), () => cur?.v, v => show(v, false));
}

// ---- pickers

const pad2 = n => String(n).padStart(2, '0');
const isoDay = d => `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
const dayOf = s => new Date(s + 'T00:00');
const addDays = (s, n) => {
  const d = dayOf(s);
  d.setDate(d.getDate() + n);
  return isoDay(d);
};
const addMonths = (s, n) => {
  const d = dayOf(s), day = d.getDate();
  d.setDate(1);
  d.setMonth(d.getMonth() + n);
  d.setDate(Math.min(day, new Date(d.getFullYear(), d.getMonth() + 1, 0).getDate()));
  return isoDay(d);
};

// wheel picks one of the options by scrolling them through a window, like a phone's picker, and calls back once
// it settles. options are like radios'; rows is how many show (odd). Each notch of the mouse wheel turns it by one;
// it can be dragged (with the mouse too) or swiped, an option clicked, and the arrow keys, Page Up/Down, Home and
// End turn it.
export function wheel(options, value, onchange, { label, rows = 5 } = {}) {
  const list = choices(options), IH = 32; // px per row
  let idx = Math.max(0, list.findIndex(([v]) => same(v, value))), told = idx, settle, ticking = false, drag = null;
  const faces = list.map(([, t]) => h('span', {}, t)); // they tilt; the rows they're in stay put, for scroll snapping
  const items = faces.map((f, i) => h('div', { class: 'item', onclick: () => drag?.moved || go(i) }, f));
  const track = h('div', { class: 'track', style: `height: ${rows * IH}px; padding: ${(rows - 1) / 2 * IH}px 0` }, items);
  const el = h('div', { class: 'ui-wheel', role: 'spinbutton', tabindex: 0, 'aria-label': label, 'aria-valuemin': 0, 'aria-valuemax': list.length - 1 }, track);
  const paint = () => {
    ticking = false;
    const c = track.scrollTop / IH;
    faces.forEach((f, i) => {
      const d = i - c;
      f.style.opacity = 1 - Math.min(Math.abs(d), 3) * 0.28;
      f.style.transform = `rotateX(${clamp(-d * 22, -75, 75)}deg)`;
    });
  };
  const aria = () => {
    el.setAttribute('aria-valuenow', idx);
    el.setAttribute('aria-valuetext', list[idx]?.[1] ?? '');
  };
  const report = () => {
    if (told === idx || !list[idx]) return;
    told = idx;
    onchange?.(list[idx][0]);
  };
  // go turns it to option i, and calls back once it's there
  const go = (i, smooth = true) => {
    idx = clamp(i, 0, list.length - 1);
    aria();
    if (Math.abs(track.scrollTop - idx * IH) < 1) return report();
    track.scrollTo({ top: idx * IH, behavior: smooth && !still() ? 'smooth' : 'instant' });
  };
  // land settles it once it stops: on the option nearest the middle, right in the middle
  const land = () => {
    const i = clamp(Math.round(track.scrollTop / IH), 0, list.length - 1);
    if (Math.abs(track.scrollTop - i * IH) >= 1) return go(i);
    idx = i;
    aria();
    report();
  };
  track.addEventListener('scroll', () => {
    if (!ticking) {
      ticking = true;
      requestAnimationFrame(paint);
    }
    clearTimeout(settle);
    if (!drag?.moved) settle = setTimeout(land, 120);
  });
  wheelSteps(el, s => go(idx - s));
  // a finger scrolls it natively; the mouse drags it
  track.addEventListener('pointerdown', e => {
    if (e.pointerType === 'mouse' && !e.button) drag = { y: e.clientY, top: track.scrollTop, id: e.pointerId, moved: false };
  });
  track.addEventListener('pointermove', e => {
    if (!drag) return;
    const dy = e.clientY - drag.y;
    if (!drag.moved) {
      if (Math.abs(dy) < 4) return;
      drag.moved = true;
      track.setPointerCapture(drag.id);
      el.classList.add('dragging'); // no snapping while it's held
    }
    track.scrollTop = drag.top - dy;
  });
  const drop = () => {
    if (!drag) return;
    el.classList.remove('dragging');
    if (drag.moved) go(Math.round(track.scrollTop / IH));
    setTimeout(() => (drag = null)); // after the click that ends it
  };
  for (const ev of ['pointerup', 'pointercancel']) track.addEventListener(ev, drop);
  el.addEventListener('keydown', e => {
    const n = { ArrowUp: idx - 1, ArrowDown: idx + 1, PageUp: idx - 5, PageDown: idx + 5, Home: 0, End: list.length - 1 }[e.key];
    if (n == null) return;
    e.preventDefault();
    go(n);
  });
  // it can only scroll once it's on screen, like in a panel that just opened
  new ResizeObserver(() => {
    if (!track.clientHeight) return;
    track.scrollTop = idx * IH;
    paint();
  }).observe(track);
  aria();
  return wire(el, () => list[idx]?.[0], v => {
    told = idx = Math.max(0, list.findIndex(([x]) => same(x, v)));
    go(idx, false);
  });
}

// gridKeys moves the focus between box's buttons with the arrow keys, cols() of them to a row.
function gridKeys(box, cols) {
  box.addEventListener('keydown', e => {
    const all = [...box.querySelectorAll('button')], i = all.indexOf(document.activeElement);
    const d = { ArrowLeft: -1, ArrowRight: 1, ArrowUp: -cols(), ArrowDown: cols() }[e.key];
    if (i < 0 || !d || !all[i + d]) return;
    e.preventDefault();
    all[i].tabIndex = -1;
    all[i + d].tabIndex = 0;
    all[i + d].focus();
  });
}

// timePicker picks a time of day: format 'h:m' (HH:MM, the default), 'h:m:s' (HH:MM:SS) or 'h' (HH). It shows the
// hours, then the minutes and seconds, as a grid, or on wheels with wheel: true: a field that opens them, or the
// grid or wheels themselves with inline: true. step is the minutes (and seconds) between choices.
export function timePicker(value, onchange, { format = 'h:m', step = 1, wheel: wheels, inline, label = 'Time' } = {}) {
  const parts = format.split(':').slice(0, 3), names = { h: 'Hours', m: 'Minutes', s: 'Seconds' };
  let t, field, show;
  const read = v => {
    const n = String(v || '00').split(':').map(x => +x || 0);
    t = parts.map((p, i) => p === 'h' ? clamp(n[i] || 0, 0, 23) : clamp(n[i] || 0, 0, 59) - (n[i] || 0) % step);
  };
  read(value);
  const val = () => t.map(pad2).join(':');
  const nums = p => p === 'h' ? Array.from({ length: 24 }, (_, i) => i) : Array.from({ length: Math.ceil(60 / step) }, (_, i) => i * step);
  const fire = done => {
    field?.show(val());
    if (done) field?.close();
    onchange?.(val());
  };
  let body;
  if (wheels) {
    const ws = parts.map((p, i) => wheel(nums(p).map(n => [n, pad2(n)]), t[i], v => (t[i] = v, fire()), { label: names[p] }));
    body = h('div', { class: 'ui-wheels', role: 'group', 'aria-label': label }, ws.flatMap((w, i) => i ? [h('span', {}, ':'), w] : [w]));
    show = () => ws.forEach((w, i) => w.set(t[i]));
  } else {
    let at = 0; // the part being picked
    const segs = parts.map((p, i) => h('button', { type: 'button', class: 'seg', 'aria-label': names[p], onclick: () => (at = i, draw()) }));
    const cells = h('div', { class: 'cells', role: 'group' });
    const draw = () => {
      segs.forEach((s, i) => {
        s.textContent = pad2(t[i]);
        s.setAttribute('aria-pressed', i === at);
      });
      const list = nums(parts[at]);
      cells.className = 'cells' + (list.length > 24 ? ' c10' : '');
      cells.setAttribute('aria-label', names[parts[at]]);
      cells.replaceChildren(...list.map(n => h('button', {
        type: 'button', class: 'num', 'aria-pressed': String(n === t[at]), tabindex: n === t[at] ? 0 : -1,
        onclick: () => {
          t[at] = n;
          const last = at === parts.length - 1;
          at = last ? field ? 0 : at : at + 1; // on to the minutes, then the seconds
          draw();
          if (!last) cells.querySelector('[tabindex="0"]')?.focus();
          fire(last);
        },
      }, pad2(n))));
      if (!cells.querySelector('[tabindex="0"]')) cells.firstChild.tabIndex = 0;
    };
    gridKeys(cells, () => cells.classList.contains('c10') ? 10 : 6);
    body = h('div', { class: 'ui-clock', role: 'group', 'aria-label': label }, h('div', { class: 'segs' }, segs.flatMap((s, i) => i ? [h('span', {}, ':'), s] : [s])), cells);
    show = () => {
      at = 0;
      draw();
    };
    draw();
  }
  if (!inline) field = pickerField(val(), 'clock', label, body);
  return wire(field || body, val, v => {
    read(v);
    show();
    field?.show(val());
  });
}

// ---- days, weeks, months and years. Each is a key that sorts in time order: a day YYYY-MM-DD, an ISO week YYYY-Www
// (Monday to Sunday), a month YYYY-MM, a year YYYY. A period is { from, to }.

const DAY_KEYS = ['sun', 'mon', 'tue', 'wed', 'thu', 'fri', 'sat'];
const isWeekend = wd => wd === 0 || wd === 6; // getDay()
const dayName = (wd, format) => new Date(2024, 0, 7 + wd).toLocaleDateString(undefined, { weekday: format }); // 7 January 2024 was a Sunday
function isoWeek(day) {
  const d = dayOf(day), t = new Date(Date.UTC(d.getFullYear(), d.getMonth(), d.getDate()));
  t.setUTCDate(t.getUTCDate() + 4 - (t.getUTCDay() || 7)); // a week belongs to the year its Thursday is in
  const y = t.getUTCFullYear();
  return `${y}-W${pad2(Math.ceil(((t - Date.UTC(y, 0, 1)) / 864e5 + 1) / 7))}`;
}
function weekMonday(key) {
  const t = new Date(Date.UTC(+key.slice(0, 4), 0, 4)); // 4 January is always in week 1
  t.setUTCDate(t.getUTCDate() - (t.getUTCDay() || 7) + 1 + (key.slice(6) - 1) * 7);
  return `${t.getUTCFullYear()}-${pad2(t.getUTCMonth() + 1)}-${pad2(t.getUTCDate())}`;
}
const weeksIn = y => +isoWeek(`${y}-12-28`).slice(6); // 28 December is always in the last week
const keyOf = (unit, day) => unit === 'week' ? isoWeek(day) : unit === 'month' ? day.slice(0, 7) : unit === 'year' ? day.slice(0, 4) : day;
const dayOfKey = (unit, k) => unit === 'week' ? weekMonday(k) : unit === 'month' ? k + '-01' : unit === 'year' ? k + '-01-01' : k;
const span = v => Array.isArray(v) ? { from: v[0] || '', to: v[1] || '' } : { from: v?.from || '', to: v?.to || '' };
const dateText = (d, o) => dayOf(d).toLocaleDateString(undefined, o);
function keyText(unit, k) {
  if (unit === 'year') return k;
  if (unit === 'month') return dateText(k + '-01', { month: 'long', year: 'numeric' });
  if (unit === 'week') return `Week ${+k.slice(6)}, ${dateText(weekMonday(k), { day: 'numeric', month: 'short' })} – ${dateText(addDays(weekMonday(k), 6), { day: 'numeric', month: 'short', year: 'numeric' })}`;
  return dateText(k, { day: 'numeric', month: 'short', year: 'numeric' });
}
const chunk = (list, n) => Array.from({ length: Math.ceil(list.length / n) }, (_, i) => list.slice(i * n, i * n + n));
const WORD = { day: 'date', week: 'week', month: 'month', year: 'year' };
const NOW_WORD = { day: 'Today', week: 'This week', month: 'This month', year: 'This year' };
const SLIDE = { fwd: [{ opacity: 0, translate: '18px 0' }, {}], back: [{ opacity: 0, translate: '-18px 0' }, {}], view: [{ opacity: 0, scale: 0.96 }, {}] };

// gridPicker is calendar, and the grids of datePicker, weekPicker, monthPicker and yearPicker, laid out like a phone's
// date picker. On top, what's picked, in words (header: false leaves it out). Under it the month and the year, each
// with ‹ › and a button that opens the list of them to jump to. Then the days (or weeks, months or years) to pick one
// from, or a period with range: true: first where it starts, then where it ends. At the bottom, Today (today: false
// leaves it out) and, for a period, Clear.
function gridPicker(unit, value, onchange, { range, min, max, marks, weekStart = 1, label, header = true, today: todayButton = true } = {}) {
  if (unit === 'week') weekStart = 1; // ISO weeks start on Monday
  const today = () => isoDay(new Date()), Y0 = new Date().getFullYear();
  const base = unit === 'year' ? 'years' : unit === 'month' ? 'months' : 'days'; // where it's picked; the others are lists
  let sel, focus, view, hover = '', dots = new Map();
  const read = v => {
    sel = range ? span(v) : v || '';
    focus = dayOfKey(unit, (range ? sel.from : sel) || keyOf(unit, today()));
    view = base;
  };
  read(value);
  const cellUnit = () => view === 'days' ? unit : view === 'months' ? 'month' : 'year';
  const ok = k => (!min || k >= min) && (!max || k <= max);

  const what = h('small'), big = h('b', { 'aria-live': 'polite' });
  const drop = (v, name) => h('button', { type: 'button', class: 'drop', 'aria-expanded': 'false', title: 'Choose the ' + name, onclick: () => {
    view = view === v ? base : v;
    draw('view');
    focusCell();
  } });
  const mDrop = drop('months', 'month'), yDrop = drop('years', 'year');
  const arrow = (d, months, name) => button('', () => turn(d * months), { icon: d < 0 ? 'chevron-left' : 'chevron-right', title: (d < 0 ? 'Previous ' : 'Next ') + name });
  const mNav = h('div', { class: 'nav' }, arrow(-1, 1, 'month'), mDrop, arrow(1, 1, 'month'));
  const yNav = h('div', { class: 'nav' }, arrow(-1, 12, 'year'), yDrop, arrow(1, 12, 'year'));
  const grid = h('div', { role: 'grid' }), area = h('div', { class: 'area' }, grid);
  const clear = range && button('Clear', () => {
    sel = { from: '', to: '' };
    hover = '';
    draw();
    onchange?.(null);
  }, { kind: 'ghost', small: true });
  const el = h('div', { class: 'ui-cal u-' + unit, role: 'group', 'aria-label': label },
    header && h('div', { class: 'top' }, what, big),
    base !== 'years' && h('div', { class: 'bar' }, base === 'days' && mNav, yNav),
    area,
    (todayButton || range) && h('div', { class: 'foot' }, todayButton && button(NOW_WORD[unit], () => {
      const k = keyOf(unit, today());
      view = base;
      if (!range && ok(k)) return pick(k); // picks it
      focus = today(); // shows it
      draw('view');
      focusCell();
    }, { kind: 'ghost', small: true }), clear));
  const turn = n => {
    focus = addMonths(focus, n);
    draw(n < 0 ? 'back' : 'fwd');
  };
  const name = k => { // a short name for the header
    const other = k.slice(0, 4) !== String(Y0);
    if (unit === 'day') return dateText(k, { weekday: range ? undefined : 'short', day: 'numeric', month: 'short', year: other ? 'numeric' : undefined });
    if (unit === 'week') return `Week ${+k.slice(6)}${other ? ', ' + k.slice(0, 4) : ''}`;
    if (unit === 'month') return dateText(k + '-01', { month: range ? 'short' : 'long', year: 'numeric' });
    return k;
  };
  const row = kids => h('div', { role: 'row' }, kids);
  const draw = how => {
    const f = dayOf(focus), Y = f.getFullYear(), M = f.getMonth(), now = today(), fk = keyOf(cellUnit(), focus);
    el.dataset.view = view;
    mDrop.replaceChildren(h('span', {}, f.toLocaleDateString(undefined, { month: 'short' })), icon('chevron-down', 14));
    yDrop.replaceChildren(h('span', {}, String(Y)), icon('chevron-down', 14));
    mDrop.setAttribute('aria-label', 'Month: ' + f.toLocaleDateString(undefined, { month: 'long' }));
    yDrop.setAttribute('aria-label', 'Year: ' + Y);
    mDrop.setAttribute('aria-expanded', String(view === 'months' && base !== 'months'));
    yDrop.setAttribute('aria-expanded', String(view === 'years'));
    mNav.hidden = view === 'years'; // with a list open, only its button shows
    yNav.hidden = view === 'months' && base === 'days';
    mNav.querySelectorAll('button:not(.drop)').forEach(b => (b.hidden = view !== 'days'));
    yNav.querySelectorAll('button:not(.drop)').forEach(b => (b.hidden = view === 'years'));
    grid.className = 'cells ' + view + (view === 'days' && unit === 'week' ? ' weeks' : '');
    const cell = (k, kids, cls, attrs = {}) => h('button', {
      type: 'button', role: 'gridcell', class: cls, 'data-k': k, tabindex: k === fk ? 0 : -1,
      'aria-disabled': view === base && !ok(k) ? 'true' : null, ...attrs,
    }, kids);
    if (view === 'years') {
      const fy = +focus.slice(0, 4), a = min ? +min.slice(0, 4) : Math.min(Y0 - 100, fy), b = max ? +max.slice(0, 4) : Math.max(Y0 + 50, fy);
      const all = Array.from({ length: b - a + 1 }, (_, i) => cell(String(a + i), h('span', { class: 'n' }, a + i), 'year', { 'aria-current': a + i === Y0 ? 'date' : null }));
      grid.replaceChildren(...chunk(all, 3).map(row));
    } else if (view === 'months') {
      const all = Array.from({ length: 12 }, (_, i) => {
        const k = `${Y}-${pad2(i + 1)}`, d = new Date(Y, i, 1);
        return cell(k, h('span', { class: 'n' }, d.toLocaleDateString(undefined, { month: 'short' })), 'month',
          { 'aria-label': d.toLocaleDateString(undefined, { month: 'long', year: 'numeric' }), 'aria-current': k === now.slice(0, 7) ? 'date' : null });
      });
      grid.replaceChildren(...chunk(all, 3).map(row));
    } else {
      const lead = (new Date(Y, M, 1).getDay() - weekStart + 7) % 7; // days shown from the month before
      const head = row([unit === 'week' && h('span', { class: 'wn', 'aria-hidden': 'true' }), ...Array.from({ length: 7 }, (_, i) => {
        const wd = (weekStart + i) % 7;
        return h('abbr', { role: 'columnheader', class: isWeekend(wd) ? 'we' : null, title: dayName(wd, 'long') }, dayName(wd, 'narrow'));
      })]);
      const weeks = Array.from({ length: 6 }, (_, w) => Array.from({ length: 7 }, (_, i) => new Date(Y, M, 1 - lead + w * 7 + i)));
      const cls = d => (d.getMonth() !== M ? ' out' : '') + (isWeekend(d.getDay()) ? ' we' : '');
      grid.replaceChildren(head, ...weeks.map(days => {
        if (unit === 'week') {
          const k = isoWeek(isoDay(days[0]));
          return row(cell(k, [h('span', { class: 'wn' }, 'W' + +k.slice(6)), ...days.map(d => h('span', { class: 'n' + cls(d) + (isoDay(d) === now ? ' now' : '') }, d.getDate()))],
            'week', { 'aria-label': keyText('week', k) }));
        }
        return row(days.map(d => {
          const k = isoDay(d);
          return cell(k, [h('span', { class: 'n' }, d.getDate()), view === base && dots.has(k) && h('i', { 'data-tone': dots.get(k) === true ? null : dots.get(k) })],
            'day' + cls(d), { 'aria-current': k === now ? 'date' : null, 'aria-label': dateText(k, { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' }) });
        }));
      }));
    }
    paint();
    if (view === 'years') { // the list opens at the year shown
      const c = grid.querySelector('[tabindex="0"]');
      if (c) area.scrollTop = c.offsetTop - area.clientHeight / 2 + c.offsetHeight / 2;
    } else area.scrollTop = 0;
    if (how && !still()) grid.animate(SLIDE[how], { duration: 180, easing: 'ease-out' });
  };
  // paint shows what's picked: in the header, and on the day (or week…), or the period's ends and the days between,
  // while it's being picked too
  const paint = () => {
    const ph = t => h('span', { class: 'ph' }, t), w = WORD[unit];
    if (!range) {
      what.textContent = 'Select ' + w;
      big.replaceChildren(sel ? name(sel) : ph('None'), unit === 'week' && sel ? h('small', {}, keyText('week', sel).replace(/^[^,]*, /, '')) : '');
    } else {
      what.textContent = !sel.from ? `Pick the first ${w}` : !sel.to ? `Now pick the last ${w}` : 'Selected period';
      const ends = !sel.from ? [ph('Start'), ph('End')] // what the mouse points at shows dimmed, as it would be
        : sel.to ? [name(sel.from), name(sel.to)]
          : !hover || hover === sel.from ? [name(sel.from), ph('End')]
            : hover < sel.from ? [ph(name(hover)), name(sel.from)] : [name(sel.from), ph(name(hover))];
      big.replaceChildren(ends[0], ' – ', ends[1]);
      if (clear) clear.hidden = !sel.from;
    }
    el.classList.toggle('picking', !!range && !!sel.from && !sel.to);
    if (view !== base) { // a list opened from the bar: it shows which month or year is shown
      const k = keyOf(cellUnit(), focus);
      return grid.querySelectorAll('[data-k]').forEach(c => c.setAttribute('aria-selected', String(c.dataset.k === k)));
    }
    const [a, b] = !range ? [sel, sel] : sel.to ? [sel.from, sel.to] : sel.from && hover ? [sel.from, hover].sort() : [sel.from, sel.from];
    for (const c of grid.querySelectorAll('[data-k]')) {
      const k = c.dataset.k, two = range && a && b !== a;
      c.setAttribute('aria-selected', String(!!a && (k === a || k === b)));
      c.classList.toggle('in', !!two && k > a && k < b);
      c.classList.toggle('from', !!two && k === a);
      c.classList.toggle('to', !!two && k === b);
    }
  };
  const focusCell = () => grid.querySelector(`[data-k="${keyOf(cellUnit(), focus)}"]`)?.focus({ preventScroll: true });
  const pick = k => {
    if (view !== base) { // from a list: to that month or year, back where it's picked
      const f = dayOf(focus);
      focus = addMonths(focus, view === 'years' ? (+k - f.getFullYear()) * 12 : (+k.slice(0, 4) - f.getFullYear()) * 12 + +k.slice(5) - 1 - f.getMonth());
      view = base;
      draw('view');
      return focusCell();
    }
    if (!ok(k)) return;
    focus = dayOfKey(unit, k);
    if (!range) sel = k;
    else if (!sel.from || sel.to) sel = { from: k, to: '' };
    else sel = k < sel.from ? { from: k, to: sel.from } : { from: sel.from, to: k };
    hover = '';
    draw();
    focusCell();
    if (!range) onchange?.(k);
    else if (sel.to) onchange?.({ ...sel });
  };
  grid.addEventListener('click', e => {
    const k = e.target.closest('[data-k]')?.dataset.k;
    if (k) pick(k);
  });
  grid.addEventListener('pointerover', e => {
    const k = e.target.closest('[data-k]')?.dataset.k;
    if (!range || !sel.from || sel.to || view !== base || !k || k === hover) return;
    hover = k;
    paint();
  });
  grid.addEventListener('pointerleave', () => {
    hover = '';
    paint();
  });
  const MOVES = { // [days, months]
    day: { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [-7, 0], ArrowDown: [7, 0], PageUp: [0, -1], PageDown: [0, 1] },
    week: { ArrowUp: [-7, 0], ArrowDown: [7, 0], PageUp: [0, -1], PageDown: [0, 1] },
    months: { ArrowLeft: [0, -1], ArrowRight: [0, 1], ArrowUp: [0, -3], ArrowDown: [0, 3], PageUp: [0, -12], PageDown: [0, 12] },
    years: { ArrowLeft: [0, -12], ArrowRight: [0, 12], ArrowUp: [0, -36], ArrowDown: [0, 36], PageUp: [0, -144], PageDown: [0, 144] },
  };
  grid.addEventListener('keydown', e => {
    if (e.key === 'Escape' && view !== base) { // closes the list, not the panel it's in
      e.preventDefault();
      e.stopPropagation();
      view = base;
      draw('view');
      return focusCell();
    }
    let m = MOVES[view === 'days' ? unit : view][e.key];
    if (view === 'days' && unit === 'day' && (e.key === 'Home' || e.key === 'End')) {
      const wd = (dayOf(focus).getDay() - weekStart + 7) % 7;
      m = [e.key === 'Home' ? -wd : 6 - wd, 0];
    }
    if (!m) return;
    e.preventDefault();
    const was = focus.slice(0, 7);
    focus = addMonths(addDays(focus, m[0]), m[1] * (e.shiftKey && view === 'days' && e.key.startsWith('Page') ? 12 : 1));
    if (range && sel.from && !sel.to && view === base) hover = keyOf(unit, focus);
    draw(view === 'days' && focus.slice(0, 7) !== was ? (focus < was ? 'back' : 'fwd') : undefined);
    focusCell();
  });
  el.mark = m => {
    dots = new Map(Array.isArray(m) ? m.map(d => [d, true]) : Object.entries(m || {}));
    draw();
    return el;
  };
  el.mark(marks);
  return wire(el, () => range ? (sel.from && sel.to ? { ...sel } : null) : sel || null, v => {
    read(v);
    draw();
  });
}

// unitWheels picks a day (day, month and year wheels), a week (week and year), a month (month and year) or a year.
function unitWheels(unit, value, onchange, { min, max } = {}) {
  const now = new Date(), Y = now.getFullYear();
  const y0 = min ? +min.slice(0, 4) : Y - 100, y1 = max ? +max.slice(0, 4) : Y + 20;
  let y, a, b; // the year; the month or week; the day
  const read = k => {
    k ||= keyOf(unit, isoDay(now));
    y = +k.slice(0, 4);
    a = unit === 'week' ? +k.slice(6) : unit === 'year' ? 0 : +k.slice(5, 7);
    b = unit === 'day' ? +k.slice(8, 10) : 0;
  };
  read(value);
  const val = () => unit === 'year' ? String(y) : unit === 'week' ? `${y}-W${pad2(a)}` : unit === 'month' ? `${y}-${pad2(a)}` : `${y}-${pad2(a)}-${pad2(b)}`;
  const wheels = [];
  const show = () => wheels.forEach(([w, get]) => w.set(get()));
  const changed = () => {
    if (unit === 'day') b = Math.min(b, new Date(y, a, 0).getDate()); // 31 February is 28 or 29
    if (unit === 'week') a = Math.min(a, weeksIn(y));
    read(min && val() < min ? min : max && val() > max ? max : val());
    show();
    onchange?.(val());
  };
  const add = (list, get, put, label) => wheels.push([wheel(list, get(), v => (put(v), changed()), { label }), get]);
  if (unit === 'day') add(Array.from({ length: 31 }, (_, i) => i + 1), () => b, v => (b = v), 'Day');
  if (unit === 'week') add(Array.from({ length: 53 }, (_, i) => [i + 1, 'W' + pad2(i + 1)]), () => a, v => (a = v), 'Week');
  if (unit === 'day' || unit === 'month') {
    add(Array.from({ length: 12 }, (_, i) => [i + 1, new Date(2000, i, 1).toLocaleDateString(undefined, { month: unit === 'day' ? 'short' : 'long' })]), () => a, v => (a = v), 'Month');
  }
  add(Array.from({ length: y1 - y0 + 1 }, (_, i) => y0 + i), () => y, v => (y = v), 'Year');
  return wire(h('div', { class: 'ui-wheels', role: 'group', 'aria-label': unit === 'day' ? 'Date' : unit[0].toUpperCase() + unit.slice(1) }, wheels.map(([w]) => w)), val, v => {
    read(v);
    show();
  });
}

// rangeWheels picks a period on two sets of wheels, From and To; the other end follows so it never ends before it starts.
function rangeWheels(unit, value, onchange, o) {
  const now = keyOf(unit, isoDay(new Date()));
  let from, to;
  const read = v => {
    ({ from, to } = span(v));
    from ||= now;
    to ||= from;
  };
  read(value);
  const fire = () => onchange?.({ from, to });
  const a = unitWheels(unit, from, v => {
    from = v;
    if (to < from) b.set(to = from);
    fire();
  }, o);
  const b = unitWheels(unit, to, v => {
    to = v;
    if (to < from) a.set(from = to);
    fire();
  }, o);
  return wire(h('div', { class: 'ui-range-wheels' }, h('div', {}, label('From'), a), h('div', {}, label('To'), b)), () => ({ from, to }), v => {
    read(v);
    a.set(from);
    b.set(to);
  });
}

// unitPicker is datePicker, weekPicker, monthPicker and yearPicker: a field that opens a grid (or wheels with
// wheel: true), or the grid or wheels themselves with inline: true. With range: true it picks a period.
function unitPicker(unit, value, onchange, o = {}) {
  const { range, wheel: wheels, inline, label = { day: 'Date', week: 'Week', month: 'Month', year: 'Year' }[unit] } = o;
  const make = (v, cb) => wheels ? (range ? rangeWheels : unitWheels)(unit, v, cb, o) : gridPicker(unit, v, cb, { ...o, label });
  if (inline) return make(value, onchange);
  let cur = range ? span(value) : value || '';
  const text = () => range ? (cur.from && cur.to ? `${keyText(unit, cur.from)} – ${keyText(unit, cur.to)}` : 'Pick a period') : cur ? keyText(unit, cur) : `Pick a ${unit}`;
  const body = make(value, v => {
    cur = range ? span(v) : v;
    field.show(text());
    if (!wheels && v) field.close(); // not when a period was cleared
    onchange?.(v);
  });
  const field = pickerField(text(), 'calendar', label, body);
  return wire(field, () => range ? (cur.from && cur.to ? { ...cur } : null) : cur || null, v => {
    cur = range ? span(v) : v || '';
    field.show(text());
    body.set(v);
  });
}

// calendar is a month to pick a day from, as YYYY-MM-DD, or a period ({ from, to }) with range: true, laid out like a
// phone's date picker: the date picked on top, the month and the year to change (‹ › or a list), the days, and Today.
// The arrow keys move by day and week, Page Up/Down by month (with Shift, by year). min and max limit it. marks puts a
// dot under days: a list of days, or { 'YYYY-MM-DD': tone }; mark(marks) changes them. header: false and today: false
// leave out the top and the Today button. Saturdays and Sundays show in the weekend color.
export const calendar = (value, onchange, o = {}) => gridPicker('day', value, onchange, o);

// datePicker picks a day (YYYY-MM-DD) or, with range: true, a period ({ from, to }); weekPicker picks an ISO week
// (YYYY-Www, Monday to Sunday), monthPicker a month (YYYY-MM) and yearPicker a year (YYYY), each a period with range
// too. Each is a field that opens a grid, or wheels with wheel: true; inline: true shows the grid or wheels
// themselves. min and max limit them, in the same form as the value.
export const datePicker = (value, onchange, o) => unitPicker('day', value, onchange, o);
export const weekPicker = (value, onchange, o) => unitPicker('week', value, onchange, o);
export const monthPicker = (value, onchange, o) => unitPicker('month', value, onchange, o);
export const yearPicker = (value, onchange, o) => unitPicker('year', value, onchange, o);

// weekdays picks days of the week as 'mon', 'tue' and so on: several, or one with multiple: false. format is
// 'narrow' (M T W), 'short' (Mon Tue Wed, the default) or 'long' (Monday Tuesday Wednesday). Saturday and Sunday show
// in the weekend color.
export function weekdays(value, onchange, { format = 'short', multiple = true, weekStart = 1, label = 'Days' } = {}) {
  const group = 'ui' + ++uid, inputs = [];
  const get = () => multiple ? inputs.filter(i => i.checked).map(i => i.value) : inputs.find(i => i.checked)?.value ?? null;
  const el = h('div', { class: 'ui-choice ui-weekdays ' + format, role: multiple ? 'group' : 'radiogroup', 'aria-label': label },
    Array.from({ length: 7 }, (_, i) => {
      const wd = (weekStart + i) % 7, full = dayName(wd, 'long');
      const input = h('input', { type: multiple ? 'checkbox' : 'radio', name: group, value: DAY_KEYS[wd], 'aria-label': format === 'long' ? null : full, onchange: () => onchange?.(get()) });
      inputs.push(input);
      return h('label', { class: isWeekend(wd) ? 'we' : null, title: format === 'long' ? null : full }, input, h('span', {}, dayName(wd, format)));
    }));
  const set = v => {
    const on = new Set(multiple ? v || [] : [v]);
    inputs.forEach(i => (i.checked = on.has(i.value)));
  };
  set(value);
  return wire(el, get, set);
}

// monthDays picks days of the month, 1 to 31, and 'last' (the last day, however long the month is): several, like the
// 1st and the 15th, or one with multiple: false. last: false leaves 'last' out.
export function monthDays(value, onchange, { multiple = true, last = true, label = 'Days of the month' } = {}) {
  const keys = [...Array.from({ length: 31 }, (_, i) => i + 1), ...(last ? ['last'] : [])];
  let sel;
  const read = v => (sel = new Set(multiple ? v || [] : v != null ? [v] : []));
  const get = () => multiple ? keys.filter(k => sel.has(k)) : [...sel][0] ?? null;
  const btns = keys.map((k, i) => h('button', {
    type: 'button', class: 'num' + (k === 'last' ? ' last' : ''), tabindex: i ? -1 : 0,
    onclick: () => {
      if (!multiple) sel = new Set([k]);
      else if (sel.has(k)) sel.delete(k);
      else sel.add(k);
      show();
      onchange?.(get());
    },
  }, k === 'last' ? 'Last day' : String(k)));
  const show = () => btns.forEach((b, i) => b.setAttribute('aria-pressed', sel.has(keys[i])));
  const el = h('div', { class: 'ui-mdays', role: 'group', 'aria-label': label }, btns);
  gridKeys(el, () => 7);
  read(value);
  show();
  return wire(el, get, v => {
    read(v);
    show();
  });
}

// ---- showing things

// carousel shows items one at a time, moved by swiping, its arrows and dots, or the arrow keys. It goes round: after
// the last item comes the first. peek (default on) shows a bit of the ones beside; auto moves on every that many
// milliseconds, pausing while it's pointed at or focused. set(items) replaces them; go(i) shows one; onchange gets
// the index shown.
export function carousel(items, { label = 'Slides', peek = true, auto, onchange } = {}) {
  const track = h('div', { class: 'track' }), dots = h('div', { class: 'dots' });
  // The track has a copy of the last slide before the first and of the first after the last. Past the last slide it
  // moves on to the copy of the first, then jumps to the real one, which looks the same. Positions run from -1 (the
  // copy before) to n (the copy after).
  let slides = [], all = [], idx = 0, at = 0, ticking = false, seen = false, settle;
  const n = () => slides.length, wrap = i => (i % n() + n()) % n();
  const box = i => all[n() > 1 ? i + 1 : 0];
  const left = i => box(i).offsetLeft - (track.clientWidth - box(i).offsetWidth) / 2;
  const nearest = () => {
    const mid = track.scrollLeft + track.clientWidth / 2;
    let best = 0, bd = Infinity;
    all.forEach((s, j) => {
      const d = Math.abs(s.offsetLeft + s.offsetWidth / 2 - mid);
      if (d < bd) [best, bd] = [j, d];
    });
    return n() > 1 ? best - 1 : 0;
  };
  const shown = i => {
    if (i === idx) return;
    idx = i;
    [...dots.children].forEach((b, j) => b.setAttribute('aria-current', j === idx));
    onchange?.(idx);
  };
  // moving: it scrolls by itself, without snapping on the way
  const jump = i => {
    el.classList.add('moving');
    track.scrollTo({ left: left(i), behavior: 'instant' });
    at = i;
  };
  const land = () => {
    clearTimeout(settle);
    el.classList.remove('moving');
    if (!n()) return;
    const i = nearest();
    if (i < 0 || i >= n()) {
      jump(wrap(i)); // from the copy to the real one
      requestAnimationFrame(() => el.classList.remove('moving'));
    } else at = i;
    shown(wrap(at));
  };
  const go = (i, smooth = true) => {
    if (!n()) return;
    if (at < 0 || at >= n()) jump(wrap(at)); // on its way to a copy: from the real one instead
    at = n() > 1 ? clamp(i, -1, n()) : 0;
    shown(wrap(at));
    if (Math.abs(track.scrollLeft - left(at)) < 1) return land();
    el.classList.add('moving');
    track.scrollTo({ left: left(at), behavior: smooth && !still() ? 'smooth' : 'instant' });
    clearTimeout(settle);
    settle = setTimeout(land, 700); // in case it can't move
  };
  const step = d => go(wrap(at) + d);
  const paint = () => {
    ticking = false;
    const mid = track.scrollLeft + track.clientWidth / 2;
    if (peek) all.forEach(s => {
      const a = Math.min(Math.abs((s.offsetLeft + s.offsetWidth / 2 - mid) / (s.offsetWidth || 1)), 1.5);
      s.style.scale = 1 - a * 0.1;
      s.style.opacity = 1 - a * 0.45;
    });
    if (!el.classList.contains('moving') && n()) shown(wrap(nearest())); // swiped: the dots follow
  };
  track.addEventListener('scroll', () => {
    if (!ticking) {
      ticking = true;
      requestAnimationFrame(paint);
    }
    clearTimeout(settle);
    settle = setTimeout(land, 120);
  });
  track.addEventListener('click', e => { // a click on one beside brings it to the middle
    const j = all.findIndex(s => s.contains(e.target)), i = n() > 1 ? j - 1 : 0;
    if (j < 0 || i === at) return;
    e.preventDefault();
    e.stopPropagation();
    step(i - at);
  }, true);
  track.addEventListener('focusin', e => {
    const i = slides.findIndex(s => s.contains(e.target));
    if (i >= 0 && i !== wrap(at)) go(i);
  });
  const stage = h('div', { class: 'stage' }, track,
    button('', () => step(-1), { icon: 'chevron-left', title: 'Previous' }), button('', () => step(1), { icon: 'chevron-right', title: 'Next' }));
  const el = h('section', { class: 'ui-carousel' + (peek ? ' peek' : ''), 'aria-roledescription': 'carousel', 'aria-label': label }, stage, dots);
  el.addEventListener('keydown', e => {
    const d = { ArrowLeft: -1, ArrowRight: 1 }[e.key];
    if (!d || e.target.closest('input, textarea, select, [role=slider]')) return;
    e.preventDefault();
    step(d);
  });
  el.set = list => {
    list ||= [];
    slides = list.map((c, i) => h('div', { class: 'slide', role: 'group', 'aria-roledescription': 'slide', 'aria-label': `${i + 1} of ${list.length}` }, c));
    // shortcut: the copies are clones, so they don't follow later changes to a slide; they only show for a moment
    const copy = s => {
      const c = s.cloneNode(true);
      c.inert = true;
      c.setAttribute('aria-hidden', 'true');
      return c;
    };
    all = slides.length > 1 ? [copy(slides.at(-1)), ...slides, copy(slides[0])] : slides;
    track.replaceChildren(...all);
    dots.replaceChildren(...slides.map((_, i) => h('button', { type: 'button', 'aria-label': `Slide ${i + 1}`, 'aria-current': String(!i), onclick: () => go(i) })));
    stage.classList.toggle('one', slides.length < 2);
    dots.hidden = slides.length < 2;
    idx = at = 0;
    requestAnimationFrame(() => {
      if (!n()) return;
      jump(0);
      paint();
      requestAnimationFrame(() => el.classList.remove('moving'));
    });
    return el;
  };
  el.go = i => go(i);
  new ResizeObserver(() => {
    if (!n() || !track.clientWidth) return;
    jump(wrap(at));
    requestAnimationFrame(() => el.classList.remove('moving'));
  }).observe(track);
  if (auto > 0) {
    const t = setInterval(() => {
      if (!el.isConnected) return void (seen && clearInterval(t));
      seen = true;
      if (!el.matches(':hover, :focus-within') && !still()) step(1);
    }, auto);
  }
  return el.set(items);
}

const bytes = n => {
  let i = 0;
  for (; n >= 1024 && i < 4; i++) n /= 1024;
  return format(n, { unit: ['B', 'KB', 'MB', 'GB', 'TB'][i], digits: i && n < 100 ? 1 : 0 });
};

// upload takes files, picked or dropped on it: a drop area, or a button with compact: true. onfiles gets a list of
// File objects; while the promise it returns runs it shows it's busy, then whether it worked. accept limits the
// kinds the file picker shows, like 'image/*' or '.json,.yaml'.
export function upload(onfiles, { accept, multiple, label = 'Choose a file', hint, compact } = {}) {
  const pick = h('input', { type: 'file', accept, multiple, hidden: true, onchange: () => take(pick.files) });
  const files = h('ul', { class: 'ui-files' });
  const el = compact
    ? h('div', { class: 'ui-row ui-upload' }, button(label, () => pick.click(), { icon: 'upload' }), files, pick)
    : h('div', { class: 'ui-drop' }, icon('upload', 22),
      h('span', {}, h('button', { type: 'button', class: 'link', onclick: () => pick.click() }, label), ' or drop it here'), hint && h('small', {}, hint), files, pick);
  let busy = false;
  // shortcut: dropped files aren't checked against accept; onfiles checks them where it matters
  const take = async list => {
    list = [...list || []].slice(0, multiple ? Infinity : 1);
    if (!list.length || busy) return;
    const rows = list.map(f => h('li', {}, icon('file', 14), h('span', {}, f.name), h('small', {}, bytes(f.size))));
    files.replaceChildren(...rows);
    pick.value = '';
    const r = onfiles?.(list);
    if (typeof r?.then !== 'function') return;
    busy = true;
    el.classList.add('busy');
    rows.forEach(li => li.firstChild.replaceWith(spinner('Uploading', { size: 14 })));
    try {
      await r;
      rows.forEach(li => (li.firstChild.replaceWith(icon('check-circle', 14)), li.dataset.tone = 'good'));
    } catch (e) {
      rows.forEach(li => (li.firstChild.replaceWith(icon('x-circle', 14)), li.dataset.tone = 'bad'));
      files.append(h('li', { 'data-tone': 'bad' }, e?.message || 'It didn’t work'));
    } finally {
      busy = false;
      el.classList.remove('busy');
    }
  };
  el.addEventListener('dragover', e => {
    e.preventDefault();
    el.classList.add('over');
  });
  el.addEventListener('dragleave', e => el.contains(e.relatedTarget) || el.classList.remove('over'));
  el.addEventListener('drop', e => {
    e.preventDefault();
    el.classList.remove('over');
    take(e.dataTransfer.files);
  });
  return el;
}

// download is a button that saves data as a file: text, a Blob, an object (saved as JSON), a URL, or a function
// returning one (or a promise of one), called when it's clicked.
export function download(text, data, { filename = 'download.txt', type = 'text/plain', kind, small, icon: ic = 'download' } = {}) {
  return button(text, async () => {
    const d = typeof data === 'function' ? await data() : data;
    const a = h('a', { download: filename, hidden: true });
    if (d instanceof URL) a.href = d.href;
    else {
      a.href = URL.createObjectURL(d instanceof Blob ? d : new Blob([typeof d === 'string' ? d : JSON.stringify(d, null, 2)], { type }));
      setTimeout(() => URL.revokeObjectURL(a.href), 10000);
    }
    document.body.append(a);
    a.click();
    a.remove();
  }, { icon: ic, kind, small });
}

// viewer shows a picture over the whole page, to zoom (the mouse wheel, pinching, a double click, + and −) and move
// around (dragging, the arrow keys). Esc, the × or a click beside the picture closes it.
function viewer(src, alt) {
  const img = h('img', { src, alt, draggable: 'false' }), stage = h('div', { class: 'stage' }, img);
  const pct = h('button', { type: 'button', class: 'pct', title: 'Fit to the screen', onclick: () => fit(true) });
  const d = h('dialog', { class: 'ui-viewer', 'aria-label': alt || 'Picture', onclose: () => (removeEventListener('resize', size), leave(d)) },
    stage, alt && h('div', { class: 'name' }, alt),
    h('div', { class: 'tools' }, button('', () => zoom(1 / 1.5, 0, 0, true), { icon: 'minus', title: 'Zoom out' }), pct,
      button('', () => zoom(1.5, 0, 0, true), { icon: 'plus', title: 'Zoom in' })),
    button('', () => d.close(), { icon: 'x', title: 'Close' }));
  d.lastChild.classList.add('close');
  let s = 1, x = 0, y = 0, fw = 0, fh = 0; // zoom, how far the middle has moved, the size that fits the screen
  const show = () => {
    img.style.transform = `translate(-50%, -50%) translate(${x}px, ${y}px) scale(${s})`;
    pct.textContent = Math.round(s * 100) + '%';
    d.classList.toggle('zoomed', s > 1);
  };
  const keep = () => { // the picture covers the screen as far as it can
    const mx = Math.max(0, (fw * s - stage.clientWidth) / 2), my = Math.max(0, (fh * s - stage.clientHeight) / 2);
    x = clamp(x, -mx, mx);
    y = clamp(y, -my, my);
  };
  const glide = on => d.classList.toggle('anim', !!on);
  const zoom = (f, px, py, smooth) => { // by f, keeping the point px, py (from the middle) where it is
    const n = clamp(s * f, 1, 10), r = n / s;
    x = px - (px - x) * r;
    y = py - (py - y) * r;
    s = n;
    glide(smooth);
    keep();
    show();
  };
  const fit = smooth => {
    s = 1;
    x = y = 0;
    glide(smooth);
    show();
  };
  const size = () => {
    const W = stage.clientWidth, H = stage.clientHeight, nw = img.naturalWidth || 16, nh = img.naturalHeight || 9;
    const k = Math.min((W - 32) / nw, (H - 140) / nh);
    fw = nw * k;
    fh = nh * k;
    Object.assign(img.style, { width: fw + 'px', height: fh + 'px' });
    keep();
    show();
  };
  const from = e => { // a point, from the middle of the screen
    const r = stage.getBoundingClientRect();
    return [e.clientX - r.left - r.width / 2, e.clientY - r.top - r.height / 2];
  };
  stage.addEventListener('wheel', e => {
    e.preventDefault();
    const dy = e.deltaY * (e.deltaMode === 1 ? 40 : e.deltaMode === 2 ? 400 : 1);
    zoom(Math.exp(-dy * (e.ctrlKey ? 0.01 : 0.0015)), ...from(e)); // ctrl: a touchpad pinch
  }, { passive: false });
  stage.addEventListener('dblclick', e => s > 1 ? fit(true) : zoom(2.5, ...from(e), true));
  const held = new Map(); // pointers down: where each was last
  let pinch = 0, moved = false, onImg = false;
  stage.addEventListener('pointerdown', e => {
    if (e.button) return;
    stage.setPointerCapture(e.pointerId);
    held.set(e.pointerId, [e.clientX, e.clientY]);
    if (held.size === 1) {
      moved = false;
      onImg = e.target === img;
    }
    const [a, b] = [...held.values()];
    pinch = b ? Math.hypot(a[0] - b[0], a[1] - b[1]) : 0;
    glide(false);
    d.classList.add('held');
  });
  stage.addEventListener('pointermove', e => {
    const p = held.get(e.pointerId);
    if (!p) return;
    const dx = e.clientX - p[0], dy = e.clientY - p[1];
    held.set(e.pointerId, [e.clientX, e.clientY]);
    if (Math.abs(dx) + Math.abs(dy) > 1) moved = true;
    if (held.size === 1) {
      x += dx;
      y += dy;
      keep();
      return show();
    }
    const [a, b] = [...held.values()], dist = Math.hypot(a[0] - b[0], a[1] - b[1]);
    if (pinch) zoom(dist / pinch, ...from({ clientX: (a[0] + b[0]) / 2, clientY: (a[1] + b[1]) / 2 }));
    pinch = dist;
  });
  const up = e => {
    if (!held.delete(e.pointerId)) return;
    pinch = 0;
    if (held.size) return;
    d.classList.remove('held');
    if (!moved && !onImg && e.type === 'pointerup') d.close(); // a click beside the picture
  };
  stage.addEventListener('pointerup', up);
  stage.addEventListener('pointercancel', up);
  d.addEventListener('keydown', e => {
    const k = e.key, pan = { ArrowLeft: [80, 0], ArrowRight: [-80, 0], ArrowUp: [0, 80], ArrowDown: [0, -80] }[k];
    if (k === '+' || k === '=') zoom(1.5, 0, 0, true);
    else if (k === '-') zoom(1 / 1.5, 0, 0, true);
    else if (k === '0') fit(true);
    else if (pan && s > 1) {
      x += pan[0];
      y += pan[1];
      glide(true);
      keep();
      show();
    } else return;
    e.preventDefault();
  });
  document.body.append(d);
  d.showModal();
  addEventListener('resize', size);
  if (img.complete) size();
  else img.addEventListener('load', size, { once: true });
}

// image shows a picture from a URL, filling its frame (fit 'cover') or whole ('contain'). ratio like '4 / 3' or a
// height in pixels sizes the frame (default 16 / 9). refresh reloads it every that many seconds, like a camera's
// snapshot, without flicker; zoom (default on) opens it over the whole page when clicked, to zoom into and move
// around. set(src) changes it.
export function image(src, { alt = '', fit = 'cover', ratio, height, caption, refresh, zoom = true } = {}) {
  const img = h('img', { alt, decoding: 'async', style: `object-fit: ${fit}` }), state = h('div', { class: 'state' });
  const frame = h(zoom ? 'button' : 'div', { type: zoom ? 'button' : null, class: 'frame', 'aria-label': zoom ? `Show ${alt || 'the image'} larger` : null,
    style: height ? `height: ${height}px` : `aspect-ratio: ${ratio || '16 / 9'}` }, img, state);
  const el = h('figure', { class: 'ui-image' }, frame, caption && h('figcaption', {}, caption));
  let url = '', seen = false;
  const load = quiet => {
    if (!url) {
      img.removeAttribute('src');
      return state.replaceChildren(icon('image', 20), h('span', {}, 'No image'));
    }
    if (!quiet) state.replaceChildren(spinner('Loading the image'));
    const u = quiet && !/^(data|blob):/.test(url) ? url + (url.includes('?') ? '&' : '?') + '_=' + Date.now() : url; // a fresh copy
    const next = new Image();
    next.onload = () => {
      img.src = u;
      state.replaceChildren();
    };
    next.onerror = () => quiet || state.replaceChildren(icon('image', 20), h('span', {}, 'Couldn’t load the image'));
    next.src = u;
  };
  if (zoom) frame.addEventListener('click', () => img.src && viewer(img.src, alt));
  if (refresh > 0) {
    const t = setInterval(() => {
      if (!el.isConnected) return void (seen && clearInterval(t));
      seen = true;
      load(true);
    }, refresh * 1000);
  }
  el.set = s => {
    url = s || '';
    load(false);
    return el;
  };
  return el.set(src);
}

// list shows items as rows: text, or { label, sub, icon, tone (a status dot instead of the icon), value (text or an
// element at the end), onclick }. onclick for the whole list gets the item clicked. set(items) updates it.
export function list(items, { empty: none = 'Nothing yet', onclick } = {}) {
  const el = h('ul', { class: 'ui-list' });
  el.set = all => {
    all ||= [];
    el.replaceChildren(...(all.length ? all.map(it => {
      const o = isOpts(it) ? it : { label: it };
      const click = o.onclick || onclick && (() => onclick(it));
      const lead = 'tone' in o ? indicator(o.tone) : o.icon ? icon(o.icon, 16) : null;
      const kids = [lead && h('span', { class: 'lead' }, lead), h('span', { class: 'txt' }, h('span', {}, o.label), o.sub && h('small', {}, o.sub)),
        o.value != null && h('span', { class: 'val' }, o.value instanceof Node ? o.value : String(o.value)), click && icon('chevron-right', 14)];
      return h('li', {}, click ? h('button', { type: 'button', class: 'row', onclick: click }, kids) : h('div', { class: 'row' }, kids));
    }) : [h('li', { class: 'none' }, none)]));
    return el;
  };
  return el.set(items);
}

// steps shows how far a process has got: the steps done, the one running and the ones to come, like Download →
// Verify → Install. Steps are text or { label, sub }; current is the running one's index (the number of steps once
// all are done). failed: true marks it failed; running: true shows it's being worked on, with a turning ring. It
// stacks the steps when it's narrow. set(current, { failed, running, steps }) moves it, one step after another.
export function steps(list, current = 0, { failed, running, label = 'Progress' } = {}) {
  const ol = h('ol', { 'aria-label': label }), el = h('div', { class: 'ui-steps' }, ol);
  const said = { done: 'done', current: 'in progress', failed: 'failed', todo: 'not started' };
  let lis = [], at = null, timers = [];
  const build = () => {
    lis = list.map(st => {
      const x = isOpts(st) ? st : { label: st };
      return h('li', {}, h('span', { class: 'mark', 'aria-hidden': 'true' }),
        h('span', { class: 'txt' }, h('b', {}, x.label), x.sub && h('small', {}, x.sub), h('span', { class: 'ui-sr' })));
    });
    ol.replaceChildren(...lis);
    at = null;
  };
  el.set = (c, o = {}) => {
    if (o.steps) list = o.steps;
    if (o.steps || !lis.length) build();
    timers.forEach(clearTimeout);
    timers = [];
    const first = at == null, ahead = !first && c >= at && !still();
    let wait = 0;
    lis.forEach((li, i) => {
      const st = i < c ? 'done' : i > c ? 'todo' : o.failed ? 'failed' : 'current', busy = st === 'current' && !!o.running;
      const apply = () => {
        const was = li.dataset.state;
        li.classList.toggle('running', busy);
        li.querySelector('.ui-sr').textContent = ', ' + (busy ? 'running' : said[st]);
        if (i === c) li.setAttribute('aria-current', 'step');
        else li.removeAttribute('aria-current');
        if (was === st) return;
        li.dataset.state = st;
        li.querySelector('.mark').replaceChildren(st === 'done' ? icon('check', 14) : st === 'failed' ? icon('x', 14) : String(i + 1));
        if (!first && st !== 'todo') { // it pops in (a failure shakes), and the line on to the next one fills
          li.classList.remove('pop');
          void li.offsetWidth;
          li.classList.add('pop');
        }
      };
      if (ahead && li.dataset.state !== st) timers.push(setTimeout(apply, 300 * wait++)); // moving on: one after another
      else apply();
    });
    at = c;
    return el;
  };
  return el.set(current, { failed, running });
}

// ---- messages

const TONE_ICON = { good: 'check-circle', warn: 'alert', bad: 'x-circle' };
let toasts;

// toast shows a short message at the bottom of the page for a few seconds (longer with tone 'bad'), above
// everything, dialogs too: what just happened, or a problem. action is { label, onclick }, a button on it; timeout
// 0 keeps it until it's closed. It returns the toast; close() takes it away.
export function toast(text, { tone, icon: ic, timeout, action } = {}) {
  toasts ||= h('div', { class: 'ui-toasts', popover: 'manual', 'aria-live': 'polite' });
  const close = () => {
    t.classList.add('out');
    setTimeout(() => {
      t.remove();
      if (!toasts.children.length && toasts.matches(':popover-open')) toasts.hidePopover();
    }, 200);
  };
  const t = h('div', { class: 'ui-toast', 'data-tone': tone || null, role: tone === 'bad' ? 'alert' : null },
    icon(ic || TONE_ICON[tone] || 'info', 16), h('span', {}, text),
    action && h('button', { type: 'button', class: 'small soft', onclick: () => (close(), action.onclick?.()) }, action.label),
    h('button', { type: 'button', class: 'icon small', 'aria-label': 'Close', onclick: close }, icon('x', 14)));
  t.close = close;
  if (!toasts.isConnected) document.body.append(toasts);
  toasts.append(t);
  while (toasts.children.length > 4) toasts.firstChild.remove();
  if (toasts.matches(':popover-open') && document.querySelector('dialog:modal')) toasts.hidePopover(); // to show it again, above the dialog
  if (!toasts.matches(':popover-open')) toasts.showPopover();
  const ms = timeout ?? (tone === 'bad' ? 8000 : 4000);
  if (ms > 0) {
    let timer = setTimeout(close, ms);
    t.addEventListener('pointerenter', () => clearTimeout(timer));
    t.addEventListener('pointerleave', () => (timer = setTimeout(close, 2500)));
  }
  return t;
}

// alert is a box with a message in a tone (warn unless set) to put at the top of a widget or a page: a problem, or
// something to know. title is a bold first line, actions are buttons on it, and onclose adds a close button.
// set(text, tone) changes it.
export function alert(text, { tone = 'warn', title, icon: ic, actions: acts, onclose } = {}) {
  const sym = h('span', { class: 'sym' }), words = h('span');
  const el = h('div', { class: 'ui-alert' }, sym, h('div', { class: 'txt' }, title && h('b', {}, title), words), acts && h('div', { class: 'acts' }, acts),
    onclose && button('', () => (leave(el), onclose()), { icon: 'x', title: 'Close', small: true }));
  el.set = (t, tn = tone) => {
    words.textContent = t ?? '';
    el.dataset.tone = tn;
    el.setAttribute('role', tn === 'bad' ? 'alert' : 'status');
    sym.replaceChildren(icon(ic || TONE_ICON[tn] || 'info', 18));
    return el;
  };
  return el.set(text);
}

// browser shows a web page inside the widget, with its address and buttons to reload it and open it in a tab. Many
// sites refuse to be shown inside other pages; devices on your network (a router, a camera, Grafana) usually don't.
// Only http and https addresses open. set(url) goes to another page.
export function browser(url, { title = 'Web page', height = 320 } = {}) {
  const frame = h('iframe', { title, loading: 'lazy', referrerPolicy: 'no-referrer', sandbox: 'allow-scripts allow-same-origin allow-forms allow-popups allow-popups-to-escape-sandbox' });
  const addr = h('span', { class: 'addr' }), none = h('div', { class: 'ui-empty' }, icon('external', 20), h('span', {}, 'No page'));
  const open = h('a', { class: 'btn', target: '_blank', rel: 'noopener noreferrer', title: 'Open in a new tab', 'aria-label': 'Open in a new tab' }, icon('external', 14));
  const el = h('div', { class: 'ui-browser' },
    h('div', { class: 'bar' }, button('', () => frame.src && (frame.src = frame.src), { icon: 'refresh', title: 'Reload', small: true }), addr, open),
    h('div', { class: 'view', style: `height: ${height}px` }, frame, none));
  el.set = u => {
    let x = null;
    try {
      x = u ? new URL(u, location.href) : null;
    } catch {
      // not an address
    }
    if (!/^https?:$/.test(x?.protocol)) x = null; // never javascript: and the like
    frame.hidden = open.hidden = !x;
    none.hidden = !!x;
    addr.textContent = x ? x.host + (x.pathname === '/' ? '' : x.pathname) : '';
    if (x) frame.src = open.href = x.href;
    else frame.removeAttribute('src');
    return el;
  };
  return el.set(url);
}

// ---- shared with the element files below (ui-graphs.js, ui-map.js, ui-3d.js, ui-logs.js, ui-panels.js, ui-traces.js), which ui.js passes on

// expand opens content over the page in a large dialog with a title and a ×: the "open larger" view of graphs, maps
// and logs. tools are elements put by the ×. Closing it takes it away. It returns the dialog.
export function expand(title, content, { tools } = {}) {
  const d = h('dialog', { class: 'modal ui-detail ui-expand', 'aria-label': title, onclose: () => leave(d), onclick: e => e.target === d && d.close() },
    h('div', { class: 'ui-spread' }, h('h2', {}, title), row(tools, button('', () => d.close(), { icon: 'x', title: 'Close' }))), content);
  document.body.append(d);
  d.showModal();
  return d;
}

// moreButton is the small "open larger" button in an element's top right corner (put it in a box with
// position: relative); onclick usually calls expand.
export function moreButton(onclick) {
  const b = button('', onclick, { icon: 'maximize', title: 'Open larger', small: true });
  b.classList.add('ui-more');
  return b;
}

// _ holds helpers the element files share with charts: the same colors, ticks, number and text handling.
// tall gives a chart's or graph's box its height: pixels, or 'fill' for the height left free in the widget's card
// (shared by the boxes filling one card, at least 60 px), which follows the card as it's resized. Outside a
// widget, 'fill' is def pixels.
function tall(box, height, def) {
  box.style.height = (+height || def) + 'px';
  if (height === 'fill') {
    box.classList.add('ui-fill');
    fills.observe(box);
  }
  return box;
}
let fitting = 0;
const fills = new ResizeObserver(() => (fitting ||= requestAnimationFrame(fitFills))), watched = new WeakSet();
function fitFills() {
  fitting = 0;
  for (const body of document.querySelectorAll('.card > .body:has(.ui-fill)')) {
    for (const el of [body, ...body.children]) if (!watched.has(el)) watched.add(el), fills.observe(el); // the card or the widget changed size
    const boxes = [...body.querySelectorAll('.ui-fill')].filter(b => b.getClientRects().length); // not in a hidden tab
    const used = [...body.children].reduce((n, c) => n + c.getBoundingClientRect().height, 0);
    const spare = (body.clientHeight - used) / new Set(boxes.map(b => Math.round(b.getBoundingClientRect().top))).size; // shared by rows of boxes
    if (Math.abs(spare) >= 1) for (const b of boxes) {
      const r = b.getBoundingClientRect(), z = r.height / b.offsetHeight || 1; // a zoomed widget's pixels are bigger
      b.style.height = Math.max(60, Math.floor((r.height + spare) / z)) + 'px';
    }
  }
}

export const _ = { tall, svg, paint, ticks, tickText, textW, num, clamp, curvePath, segments, TONES, isOpts, setTone, still, wheelSteps, stepKey, compact, level, ramp, bytes, toggler };

export * from './ui-map.js';
export * from './ui-graphs.js';
export * from './ui-3d.js';
export * from './ui-logs.js';
export * from './ui-panels.js';
export * from './ui-traces.js';
export * from './ui-layout.js';
export * from './ui-terminal.js';
