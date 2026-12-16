// The IP places section of Settings: turns DB-IP's free database of where addresses are on or off (places.go).
// app.js imports this file late, as it does assistant.js.
import { h, api, attempt, buttons, field } from '/static/app.js';

export async function placesSection() {
  const s = await api('/places/settings');
  const on = h('input', { type: 'checkbox', checked: s.enabled });
  const state = s.ready ? `Ready: the database of ${new Date(s.built * 1000).toLocaleDateString(undefined, { year: 'numeric', month: 'long' })}, ${Math.round(s.size / 1e6)} MB.`
    : s.downloading ? 'Downloading the database…' : s.enabled ? 'Not downloaded yet.' : 'Off.';
  return h('section', {}, h('h3', {}, 'IP places'),
    h('p', { class: 'hint' }, 'Where IP addresses are, by country and city, for maps of traffic like the firewall module’s, and for modules through GET /api/places. ',
      'Turning it on downloads DB-IP’s free IP to City Lite database (about 130 MB) from db-ip.com, and its new version each month; turning it off removes it. ',
      'Private and reserved addresses show as local either way. Maps that use it say ', h('a', { href: s.link, target: '_blank', rel: 'noopener' }, s.credit), ' (CC BY 4.0).'),
    h('form', {
      'data-setting': 'places',
      onsubmit: e => { e.preventDefault(); attempt(() => api('/places/settings', { method: 'PUT', body: { enabled: on.checked } }), 'IP places saved'); },
    }, field('Look up where IP addresses are', on), h('p', { class: 'hint' }, state), s.error && h('p', { class: 'warn' }, 'The last download failed: ' + s.error),
    buttons(h('button', { class: 'primary' }, 'Save'))));
}
