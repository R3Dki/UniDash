import { h, addStyle } from '/static/app.js';

addStyle(`
w-weather { display: grid; gap: 0.6rem; }
w-weather .now { display: flex; align-items: center; gap: 0.8rem; }
w-weather .icon { font-size: 2.6rem; line-height: 1; }
w-weather .temp { font-size: 2rem; font-weight: 600; }
w-weather .muted { opacity: 0.7; font-size: 0.85rem; }
w-weather .days { display: grid; grid-template-columns: repeat(5, 1fr); gap: 0.3rem; text-align: center; font-size: 0.85rem; }
w-weather .days span { display: block; }
`);

// WMO weather codes, as Open-Meteo reports them.
function sky(c) {
  if (c === 0) return ['Clear', '☀️'];
  if (c <= 2) return ['Partly cloudy', '⛅'];
  if (c === 3) return ['Overcast', '☁️'];
  if (c <= 48) return ['Fog', '🌫️'];
  if (c <= 57) return ['Drizzle', '🌦️'];
  if (c <= 67) return ['Rain', '🌧️'];
  if (c <= 77) return ['Snow', '🌨️'];
  if (c <= 82) return ['Showers', '🌦️'];
  if (c <= 86) return ['Snow showers', '🌨️'];
  return ['Thunderstorm', '⛈️'];
}

export default class extends HTMLElement {
  push(d) {
    const f = d.forecast, now = f.current, day = f.daily, unit = f.current_units.temperature_2m;
    const [label, icon] = sky(now.weather_code);
    this.replaceChildren(
      h('div', { class: 'now' },
        h('span', { class: 'icon', 'aria-hidden': 'true' }, icon),
        h('div', {},
          h('div', { class: 'temp' }, `${Math.round(now.temperature_2m)}${unit}`),
          h('div', { class: 'muted' }, `${label} · feels ${Math.round(now.apparent_temperature)}° · wind ${Math.round(now.wind_speed_10m)} km/h · ${now.relative_humidity_2m}%`))),
      d.place && h('div', { class: 'muted' }, d.place),
      day && h('div', { class: 'days' }, day.time.map((t, i) => { // a message refilled from the history has no forecast
        const [dl, di] = sky(day.weather_code[i]);
        return h('div', {},
          h('span', { class: 'muted' }, new Date(t + 'T12:00').toLocaleDateString(undefined, { weekday: 'short' })),
          h('span', { role: 'img', 'aria-label': dl }, di),
          h('span', {}, `${Math.round(day.temperature_2m_max[i])}° / ${Math.round(day.temperature_2m_min[i])}°`));
      })));
  }
}
