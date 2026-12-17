// ui-map.js: ui.worldMap, a world map for widgets. ui.js passes it on, so widgets use it as ui.worldMap.
//
// Country borders: the map loads them from /static/world.json, which is countries-110m.json from the world-atlas
// package (Mike Bostock, from Natural Earth's public domain data). Any other TopoJSON with a countries object, or a
// GeoJSON FeatureCollection, works too: features match countries by their ISO 3166-1 numeric or alpha-2 id, or their
// name. Without the file the map is a simplified world drawn by hand (ui-map-lite.js, loaded only then), where regions
// are continents.

import { h, button, format, expand, moreButton, _ } from './ui.js';

// Every country: alpha-2 code, ISO numeric id, continent, a center [lat, lon] and about how far it reaches from there
// (degrees of latitude), then its name. Points and links by country code use the center; zooming to one uses the reach.
const COUNTRIES = `
AD 20 eu 42.5 1.5 .3 Andorra
AE 784 as 23.9 54.2 3 United Arab Emirates
AF 4 as 33.9 67.7 6 Afghanistan
AG 28 na 17.1 -61.8 .4 Antigua and Barbuda
AI 660 na 18.2 -63.1 .2 Anguilla
AL 8 eu 41.1 20 1.5 Albania
AM 51 as 40.1 45 1.5 Armenia
AO 24 af -12.3 17.5 8 Angola
AQ 10 an -80 0 30 Antarctica
AR 32 sa -35.4 -65.2 17 Argentina
AS 16 oc -14.3 -170.7 .3 American Samoa
AT 40 eu 47.6 14.1 2.5 Austria
AU 36 oc -25.7 134.5 18 Australia
AW 533 na 12.5 -70 .2 Aruba
AX 248 eu 60.2 20 .5 Åland Islands
AZ 31 as 40.3 47.6 2 Azerbaijan
BA 70 eu 44.2 17.8 1.8 Bosnia and Herzegovina
BB 52 na 13.2 -59.6 .2 Barbados
BD 50 as 23.8 90.3 3 Bangladesh
BE 56 eu 50.6 4.6 1.5 Belgium
BF 854 af 12.3 -1.7 4 Burkina Faso
BG 100 eu 42.8 25.2 2.5 Bulgaria
BH 48 as 26 50.6 .3 Bahrain
BI 108 af -3.4 29.9 1 Burundi
BJ 204 af 9.6 2.3 3.5 Benin
BL 652 na 17.9 -62.8 .1 Saint Barthélemy
BM 60 na 32.3 -64.8 .2 Bermuda
BN 96 as 4.5 114.7 .7 Brunei
BO 68 sa -16.7 -64.7 7 Bolivia
BQ 535 na 12.2 -68.3 .3 Caribbean Netherlands
BR 76 sa -10.8 -53.1 20 Brazil
BS 44 na 24.3 -76.6 3 Bahamas
BT 64 as 27.4 90.4 1 Bhutan
BV 74 an -54.4 3.4 .1 Bouvet Island
BW 72 af -22.2 23.8 5 Botswana
BY 112 eu 53.5 28 4 Belarus
BZ 84 na 17.2 -88.7 1.2 Belize
CA 124 na 61.4 -98.3 25 Canada
CC 166 as -12.2 96.9 .2 Cocos Islands
CD 180 af -2.9 23.6 10 DR Congo
CF 140 af 6.6 20.5 6 Central African Republic
CG 178 af -0.8 15.2 4 Congo
CH 756 eu 46.8 8.2 1.5 Switzerland
CI 384 af 7.6 -5.6 3.5 Côte d'Ivoire
CK 184 oc -21.2 -159.8 1 Cook Islands
CL 152 sa -35.7 -71.5 19 Chile
CM 120 af 5.7 12.7 5 Cameroon
CN 156 as 36.6 103.8 20 China
CO 170 sa 3.9 -73.1 8 Colombia
CR 188 na 9.97 -84.2 1.5 Costa Rica
CU 192 na 21.6 -79 4 Cuba
CV 132 af 15.9 -23.9 1 Cabo Verde
CW 531 na 12.2 -69 .2 Curaçao
CX 162 as -10.5 105.7 .1 Christmas Island
CY 196 eu 35 33.2 .8 Cyprus
CZ 203 eu 49.8 15.3 2.5 Czechia
DE 276 eu 51.1 10.4 4.5 Germany
DJ 262 af 11.8 42.6 1 Djibouti
DK 208 eu 56 9.9 2 Denmark
DM 212 na 15.4 -61.4 .2 Dominica
DO 214 na 18.9 -70.5 2 Dominican Republic
DZ 12 af 28.2 2.6 11 Algeria
EC 218 sa -1.5 -78.4 4 Ecuador
EE 233 eu 58.7 25.5 1.5 Estonia
EG 818 af 26.6 29.8 6 Egypt
EH 732 af 24.6 -13.2 4 Western Sahara
ER 232 af 15.4 38.8 3 Eritrea
ES 724 eu 40.2 -3.6 5 Spain
ET 231 af 8.6 39.6 7 Ethiopia
FI 246 eu 64.5 26.3 6 Finland
FJ 242 oc -17.4 178.1 1.5 Fiji
FK 238 sa -51.7 -59.4 1.5 Falkland Islands
FM 583 oc 6.9 158.2 1 Micronesia
FO 234 eu 62 -6.9 .5 Faroe Islands
FR 250 eu 46.6 2.4 5 France
GA 266 af -0.6 11.8 3.5 Gabon
GB 826 eu 54.2 -2.9 5 United Kingdom
GD 308 na 12.1 -61.7 .2 Grenada
GE 268 as 42.2 43.5 2 Georgia
GF 254 sa 4 -53.2 1.5 French Guiana
GG 831 eu 49.5 -2.6 .1 Guernsey
GH 288 af 7.9 -1.2 3.5 Ghana
GI 292 eu 36.1 -5.35 .1 Gibraltar
GL 304 na 73 -41 13 Greenland
GM 270 af 13.4 -15.4 1 Gambia
GN 324 af 10.4 -10.9 3.5 Guinea
GP 312 na 16.2 -61.6 .4 Guadeloupe
GQ 226 af 1.6 10.4 1 Equatorial Guinea
GR 300 eu 39.1 22.6 3.5 Greece
GS 239 an -54.4 -36.6 1.5 South Georgia
GT 320 na 15.7 -90.4 2 Guatemala
GU 316 oc 13.4 144.8 .2 Guam
GW 624 af 12 -15 1.2 Guinea-Bissau
GY 328 sa 4.8 -58.9 3.5 Guyana
HK 344 as 22.35 114.15 .3 Hong Kong
HM 334 an -53.1 73.5 .3 Heard and McDonald Islands
HN 340 na 14.8 -86.6 2.5 Honduras
HR 191 eu 45.1 16.4 2.5 Croatia
HT 332 na 19 -72.7 1.5 Haiti
HU 348 eu 47.2 19.4 2.5 Hungary
ID 360 as -2.2 117.4 23 Indonesia
IE 372 eu 53.2 -8.1 2.5 Ireland
IL 376 as 31.4 35 2 Israel
IM 833 eu 54.2 -4.5 .3 Isle of Man
IN 356 as 22.9 79.6 15 India
IO 86 as -6.3 71.9 .5 British Indian Ocean Territory
IQ 368 as 33 43.7 5 Iraq
IR 364 as 32.6 54.3 9 Iran
IS 352 eu 65 -18.6 3 Iceland
IT 380 eu 42.8 12.6 5.5 Italy
JE 832 eu 49.2 -2.1 .1 Jersey
JM 388 na 18.1 -77.3 1 Jamaica
JO 400 as 31.2 36.8 2.5 Jordan
JP 392 as 36.6 138.5 10 Japan
KE 404 af 0.6 37.9 5 Kenya
KG 417 as 41.5 74.6 3 Kyrgyzstan
KH 116 as 12.7 104.9 3 Cambodia
KI 296 oc 1.4 173 2 Kiribati
KM 174 af -11.9 43.7 1 Comoros
KN 659 na 17.3 -62.7 .2 Saint Kitts and Nevis
KP 408 as 40.2 127.2 3 North Korea
KR 410 as 36.4 127.8 2.5 South Korea
KW 414 as 29.3 47.6 1 Kuwait
KY 136 na 19.3 -81.2 .3 Cayman Islands
KZ 398 as 48.2 67.3 14 Kazakhstan
LA 418 as 18.5 103.8 5 Laos
LB 422 as 33.9 35.9 .8 Lebanon
LC 662 na 13.9 -61 .2 Saint Lucia
LI 438 eu 47.15 9.55 .1 Liechtenstein
LK 144 as 7.6 80.7 2 Sri Lanka
LR 430 af 6.4 -9.4 2.5 Liberia
LS 426 af -29.6 28.2 1 Lesotho
LT 440 eu 55.3 23.9 2 Lithuania
LU 442 eu 49.8 6.1 .4 Luxembourg
LV 428 eu 56.9 24.6 2 Latvia
LY 434 af 27 17.3 11 Libya
MA 504 af 31.8 -6.9 5 Morocco
MC 492 eu 43.74 7.42 .1 Monaco
MD 498 eu 47.2 28.5 1.8 Moldova
ME 499 eu 42.8 19.3 1 Montenegro
MF 663 na 18.08 -63.05 .1 Saint Martin
MG 450 af -19.4 46.7 8 Madagascar
MH 584 oc 7.1 171.2 2 Marshall Islands
MK 807 eu 41.6 21.7 1.2 North Macedonia
ML 466 af 17.3 -3.5 9 Mali
MM 104 as 21.2 96.5 9 Myanmar
MN 496 as 46.8 103.1 12 Mongolia
MO 446 as 22.2 113.55 .1 Macao
MP 580 oc 15.2 145.7 1 Northern Mariana Islands
MQ 474 na 14.65 -61 .3 Martinique
MR 478 af 20.3 -10.3 8 Mauritania
MS 500 na 16.75 -62.2 .1 Montserrat
MT 470 eu 35.9 14.4 .3 Malta
MU 480 af -20.3 57.6 .5 Mauritius
MV 462 as 3.2 73.2 2 Maldives
MW 454 af -13.2 34.3 4 Malawi
MX 484 na 23.9 -102.5 14 Mexico
MY 458 as 4.2 109.5 8 Malaysia
MZ 508 af -17.3 35.5 9 Mozambique
NA 516 af -22.1 17.2 7 Namibia
NC 540 oc -21.3 165.6 2 New Caledonia
NE 562 af 17.4 9.4 9 Niger
NF 574 oc -29 167.95 .1 Norfolk Island
NG 566 af 9.6 8.1 6 Nigeria
NI 558 na 12.9 -85 2.5 Nicaragua
NL 528 eu 52.2 5.5 1.5 Netherlands
NO 578 eu 64.5 12 7 Norway
NP 524 as 28.3 84 4 Nepal
NR 520 oc -0.53 166.93 .1 Nauru
NU 570 oc -19.05 -169.87 .1 Niue
NZ 554 oc -41.8 172.5 7 New Zealand
OM 512 as 20.6 56.1 5 Oman
PA 591 na 8.5 -80.1 2.5 Panama
PE 604 sa -9.2 -74.4 10 Peru
PF 258 oc -17.6 -149.4 2 French Polynesia
PG 598 oc -6.5 145.3 6 Papua New Guinea
PH 608 as 12 122.9 9 Philippines
PK 586 as 29.9 69.4 8 Pakistan
PL 616 eu 52.1 19.4 3.5 Poland
PM 666 na 46.9 -56.3 .2 Saint Pierre and Miquelon
PN 612 oc -25.07 -130.1 .2 Pitcairn Islands
PR 630 na 18.2 -66.5 .8 Puerto Rico
PS 275 as 31.9 35.2 .8 Palestine
PT 620 eu 39.6 -8 3 Portugal
PW 585 oc 7.5 134.6 .5 Palau
PY 600 sa -23.2 -58.4 6 Paraguay
QA 634 as 25.3 51.2 .8 Qatar
RE 638 af -21.1 55.5 .3 Réunion
RO 642 eu 45.9 25 3.5 Romania
RS 688 eu 44 20.8 2.5 Serbia
RU 643 eu 61.5 98 37 Russia
RW 646 af -2 29.9 1 Rwanda
SA 682 as 24 44.6 10 Saudi Arabia
SB 90 oc -9.6 160.2 4 Solomon Islands
SC 690 af -4.7 55.5 1 Seychelles
SD 729 af 15.6 30 9 Sudan
SE 752 eu 62 15 7.5 Sweden
SG 702 as 1.35 103.82 .2 Singapore
SH 654 af -15.95 -5.7 .3 Saint Helena
SI 705 eu 46.1 14.8 1 Slovenia
SJ 744 eu 78.5 17 4 Svalbard
SK 703 eu 48.7 19.5 1.8 Slovakia
SL 694 af 8.5 -11.8 2 Sierra Leone
SM 674 eu 43.94 12.46 .1 San Marino
SN 686 af 14.4 -14.5 3.5 Senegal
SO 706 af 5.2 46.2 8 Somalia
SR 740 sa 4.1 -55.9 2.5 Suriname
SS 728 af 7.3 30.3 6 South Sudan
ST 678 af 0.2 6.6 .5 São Tomé and Príncipe
SV 222 na 13.8 -88.9 1.2 El Salvador
SX 534 na 18.04 -63.07 .1 Sint Maarten
SY 760 as 35 38.5 4 Syria
SZ 748 af -26.5 31.5 1 Eswatini
TC 796 na 21.7 -71.8 .5 Turks and Caicos Islands
TD 148 af 15.4 18.7 9 Chad
TF 260 an -49.3 69.3 2 French Southern Lands
TG 768 af 8.6 0.8 2.5 Togo
TH 764 as 15.1 101 7 Thailand
TJ 762 as 38.9 71.3 3 Tajikistan
TK 772 oc -9.2 -171.8 .3 Tokelau
TL 626 as -8.8 125.7 1.5 Timor-Leste
TM 795 as 39 59.6 5 Turkmenistan
TN 788 af 34.1 9.6 3 Tunisia
TO 776 oc -21.2 -175.2 1.5 Tonga
TR 792 as 39.1 35.2 7 Turkey
TT 780 na 10.5 -61.3 .6 Trinidad and Tobago
TV 798 oc -8.5 179.2 1 Tuvalu
TW 158 as 23.7 121 2 Taiwan
TZ 834 af -6.4 34.9 6 Tanzania
UA 804 eu 49 31.4 6.5 Ukraine
UG 800 af 1.3 32.4 3 Uganda
UM 581 oc 19.3 166.6 1 U.S. Outlying Islands
US 840 na 39.8 -98.6 23 United States
UY 858 sa -32.8 -56 3 Uruguay
UZ 860 as 41.4 64.6 6 Uzbekistan
VA 336 eu 41.9 12.45 .1 Vatican City
VC 670 na 13.25 -61.2 .2 Saint Vincent and the Grenadines
VE 862 sa 7.1 -66.2 7 Venezuela
VG 92 na 18.4 -64.6 .2 British Virgin Islands
VI 850 na 18.35 -64.9 .2 U.S. Virgin Islands
VN 704 as 16 106.3 8 Vietnam
VU 548 oc -15.4 166.9 2.5 Vanuatu
WF 876 oc -13.8 -177.2 .3 Wallis and Futuna
WS 882 oc -13.8 -172.1 .6 Samoa
XK - eu 42.6 20.9 1 Kosovo
YE 887 as 15.9 47.5 6 Yemen
YT 175 af -12.8 45.15 .2 Mayotte
ZA 710 af -29 25.1 9 South Africa
ZM 894 af -13.5 27.8 6 Zambia
ZW 716 af -19 29.9 4 Zimbabwe`;

// Continents: their names and the box [lon0, lat0, lon1, lat1] zoomTo shows.
const CONTINENTS = {
  europe: ['Europe', [-25, 34, 45, 72]],
  asia: ['Asia', [26, -11, 150, 72]],
  africa: ['Africa', [-19, -36, 52, 38]],
  'north-america': ['North America', [-168, 7, -52, 72]],
  'south-america': ['South America', [-82, -56, -34, 13]],
  oceania: ['Oceania', [110, -48, 180, 0]],
  antarctica: ['Antarctica', [-180, -90, 180, -60]],
};
const SHORT = { af: 'africa', an: 'antarctica', as: 'asia', eu: 'europe', na: 'north-america', oc: 'oceania', sa: 'south-america' };

let table = null;
function countries() {
  if (table) return table;
  table = { a2: new Map(), num: new Map(), name: new Map() };
  for (const line of COUNTRIES.trim().split('\n')) {
    const [a2, n, c, lat, lon, size, ...name] = line.split(' ');
    const e = { a2, continent: SHORT[c], lat: +lat, lon: +lon, size: +size, name: name.join(' ') };
    table.a2.set(a2, e);
    if (n !== '-') table.num.set(+n, e);
    table.name.set(e.name.toLowerCase(), e);
  }
  return table;
}

// country finds one by its alpha-2 code ('IT'), ISO numeric id (380 or '380') or name.
function country(ref) {
  if (ref == null) return null;
  const t = countries(), s = String(ref).trim();
  return (/^\d+$/.test(s) ? t.num.get(+s) : t.a2.get(s.toUpperCase()) ?? t.name.get(s.toLowerCase())) ?? null;
}

// where is a place as [lon, lat]: from [lat, lon], a country code or a continent.
function where(ref) {
  if (Array.isArray(ref)) return Number.isFinite(+ref[0]) && Number.isFinite(+ref[1]) && ref.length > 1 ? [+ref[1], +ref[0]] : null;
  const b = CONTINENTS[String(ref).toLowerCase()]?.[1], c = !b && country(ref);
  return b ? [(b[0] + b[2]) / 2, (b[1] + b[3]) / 2] : c ? [c.lon, c.lat] : null;
}
const placeName = ref => Array.isArray(ref) ? `${(+ref[0]).toFixed(2)}°, ${(+ref[1]).toFixed(2)}°`
  : CONTINENTS[String(ref).toLowerCase()]?.[0] ?? country(ref)?.name ?? String(ref);

// project is the Equal Earth projection (Šavrič, Patterson and Jenny, 2018): [lon, lat] in degrees to x right, y down,
// in units of a hundredth of the earth's radius.
const A1 = 1.340264, A2 = -0.081106, A3 = 0.000893, A4 = 0.003796, M = Math.sqrt(3) / 2, D = Math.PI / 180;
const PXY = new Float64Array(2); // projXY's answer: project without making an array, for the moving particles
function projXY(lon, lat) {
  const t = Math.asin(M * Math.sin(lat * D)), t2 = t * t, t6 = t2 * t2 * t2;
  PXY[0] = 100 * lon * D * Math.cos(t) / (M * (A1 + 3 * A2 * t2 + t6 * (7 * A3 + 9 * A4 * t2)));
  PXY[1] = -100 * t * (A1 + A2 * t2 + t6 * (A3 + A4 * t2));
}
function project(lon, lat) {
  projXY(lon, lat);
  return [PXY[0], PXY[1]];
}
// theta is project's auxiliary angle for a projected y, by Newton's method (y only depends on it), and lonPer the
// degrees of longitude per projected x on that line; unproject is project backwards, null off the map.
function theta(y) {
  let t = Math.max(-1.0471, Math.min(1.0471, -y / 100 / A1));
  for (let i = 0; i < 12; i++) {
    const t2 = t * t, t6 = t2 * t2 * t2, d = (-100 * t * (A1 + A2 * t2 + t6 * (A3 + A4 * t2)) - y) / (-100 * (A1 + 3 * A2 * t2 + t6 * (7 * A3 + 9 * A4 * t2)));
    t = Math.max(-1.0472, Math.min(1.0472, t - d));
    if (Math.abs(d) < 1e-9) break;
  }
  return t;
}
const lonPer = t => { const t2 = t * t, t6 = t2 * t2 * t2; return M * (A1 + 3 * A2 * t2 + t6 * (7 * A3 + 9 * A4 * t2)) / (100 * D * Math.cos(t)); };
const latOf = t => Math.asin(Math.max(-1, Math.min(1, Math.sin(t) / M))) / D;
const LL = new Float64Array(2), YMAX = project(0, -90)[1]; // unprojLL's answer, so the particles allocate nothing
const CALM = matchMedia('(prefers-reduced-motion: reduce)'); // still(), read each frame without making a query each time
function unprojLL(x, y) {
  const t = theta(y);
  LL[0] = x * lonPer(t);
  LL[1] = latOf(t);
  return Math.abs(LL[0]) <= 180 && Math.abs(y) <= YMAX;
}
const unproject = (x, y) => unprojLL(x, y) ? [LL[0], LL[1]] : null;

// ---- weather fields: a grid of values, { lat: [rows], lon: [columns], times: [Unix seconds], units: { key: unit },
// place: { name, lat, lon }, <key>: [[a value for each point, row by row] for each hour] }, the weather module's map.

// FIELDS are the layers ui.worldMap knows, by the grid's keys: their name, digits, and colors at values in their
// unit (values in others are converted), as meteorologists draw them. Any other key gets the accent, low to high. A
// color is #rrggbb, #rrggbbaa, or "text" (the theme's text color) with an alpha; alpha says the colors are
// see-through where they should be, else the layer is a little see-through all over; lines draws a line every so
// much (isobars). It's JSON, so reports read the same table (report_map.go).
const FIELDS = JSON.parse(`{
  "temp": { "name": "Temperature", "unit": "°C", "digits": 0, "stops": [[-40, "#3b2a7a"], [-28, "#4a3fae"], [-18, "#3a63c9"], [-8, "#3f8fd8"],
    [0, "#6fc3e0"], [6, "#8fd3b0"], [12, "#c6e07a"], [18, "#f2d85a"], [24, "#f5a443"], [30, "#e8603a"], [38, "#c22f45"], [46, "#7e1640"]] },
  "precip": { "name": "Rain and snow", "unit": "mm", "digits": 1, "alpha": true, "stops": [[0, "#4aa3e000"], [0.1, "#4aa3e050"], [0.5, "#3d8fe0a8"],
    [1.5, "#2f6fd6e0"], [4, "#5b45c9"], [8, "#a13fb5"], [16, "#e0479a"], [30, "#ff7a7a"]] },
  "clouds": { "name": "Cloud cover", "unit": "%", "digits": 0, "alpha": true, "stops": [[0, "text", 0], [20, "text", 0.05], [50, "text", 0.2],
    [80, "text", 0.4], [100, "text", 0.55]] },
  "pressure": { "name": "Pressure", "unit": "hPa", "digits": 0, "lines": 4, "stops": [[960, "#4b2c8f"], [980, "#3c63c4"], [995, "#4aa0d8"],
    [1005, "#8fd0d8"], [1013, "#e6e2c6"], [1020, "#f2c36b"], [1030, "#e8803e"], [1045, "#c33b3b"]] },
  "wind": { "name": "Wind", "unit": "m/s", "digits": 0, "stops": [[0, "#3f4a9a"], [2, "#3d78c8"], [4, "#3aa6c9"], [7, "#41bf8f"], [10, "#97cf4f"],
    [13, "#e7d442"], [17, "#f29c38"], [21, "#e45a3a"], [26, "#c4305e"], [33, "#8e2a8e"], [45, "#5e1f6b"]] },
  "wave": { "name": "Waves", "unit": "m", "digits": 1, "stops": [[0, "#2b4c8c"], [0.5, "#2f6fb5"], [1, "#3a96cc"], [1.5, "#45b8c8"], [2.5, "#6fd0a8"],
    [3.5, "#d8d860"], [5, "#f0a040"], [7, "#e05a46"], [10, "#b8306a"], [14, "#7a2380"]] }
}`);
// TO converts a value in a unit to the one FIELDS' colors are given in.
const TO = { '°F': v => (v - 32) / 1.8, in: v => v * 25.4, ft: v => v * 0.3048, 'km/h': v => v / 3.6, mph: v => v * 0.44704, kn: v => v * 0.514444 };

// readGrid checks a grid and adds what sampling it needs: its steps, and whether its columns go all the way round.
// Its values at an hour are read once, as numbers (NaN where there's none).
function readGrid(g) {
  if (!g || typeof g !== 'object' || !Array.isArray(g.lat) || !Array.isArray(g.lon) || g.lat.length < 2 || g.lon.length < 2) return null;
  const ny = g.lat.length, nx = g.lon.length, lat0 = +g.lat[0], dlat = (g.lat[ny - 1] - lat0) / (ny - 1);
  const lon0 = +g.lon[0], dlon = ((g.lon[nx - 1] - lon0) % 360 + 360) % 360 / (nx - 1);
  if (!(Math.abs(dlat) > 0 && dlon > 0)) return null;
  const G = { g, ny, nx, lat0, dlat, lon0, dlon, round: dlon * nx > 359.9, times: Array.isArray(g.times) ? g.times : [], cache: new Map() };
  G.vals = (key, hour) => {
    const id = key + ':' + hour;
    if (!G.cache.has(id)) {
      const list = Array.isArray(g[key]) ? g[key][hour] : null;
      G.cache.set(id, Array.isArray(list) ? Float32Array.from({ length: ny * nx }, (_, i) => list[i] == null || list[i] === '' ? NaN : +list[i]) : null);
    }
    return G.cache.get(id);
  };
  return G;
}

// cell is where lon, lat falls in grid G, as fractional row and column (into CELL); false outside it. Up to a
// cell beyond its edge counts as the edge, since the projection bends the grid's sides and its box has corners.
const CELL = new Float64Array(2), W4 = new Float64Array(8); // scratch, so sampling allocates nothing
function cell(G, lon, lat) {
  const fy = (lat - G.lat0) / G.dlat, span = G.dlon * (G.nx - 1);
  let dx = ((lon - G.lon0) % 360 + 360) % 360;
  if (!G.round && dx > span + (360 - span) / 2) dx -= 360; // west of the grid rather than far east
  const fx = dx / G.dlon;
  if (!(fy >= -1 && fy <= G.ny) || !(G.round || fx >= -1 && fx <= G.nx)) return false;
  CELL[0] = Math.max(0, Math.min(G.ny - 1, fy));
  CELL[1] = G.round ? fx : Math.max(0, Math.min(G.nx - 1, fx));
  return true;
}
const colAt = (G, j) => G.round ? (j % G.nx + G.nx) % G.nx : Math.max(0, Math.min(G.nx - 1, j));
const rowAt = (G, i) => Math.max(0, Math.min(G.ny - 1, i));

// bilinear is the value at lon, lat between the four points around it, those with a value weighed alone, so a coast
// keeps the sea's waves; NaN outside the grid or with none.
function bilinear(G, a, lon, lat) {
  if (!a || !cell(G, lon, lat)) return NaN;
  const i = Math.min(Math.floor(CELL[0]), G.ny - 2), j = Math.floor(CELL[1]), ty = CELL[0] - i, tx = CELL[1] - j;
  const r0 = i * G.nx, r1 = r0 + G.nx, j0 = colAt(G, j), j1 = colAt(G, j + 1);
  const v0 = a[r0 + j0], v1 = a[r0 + j1], v2 = a[r1 + j0], v3 = a[r1 + j1];
  if (v0 === v0 && v1 === v1 && v2 === v2 && v3 === v3) return (v0 * (1 - tx) + v1 * tx) * (1 - ty) + (v2 * (1 - tx) + v3 * tx) * ty;
  let s = 0, w = 0, k; // v === v: not NaN
  if (v0 === v0) s += v0 * (k = (1 - ty) * (1 - tx)), w += k;
  if (v1 === v1) s += v1 * (k = (1 - ty) * tx), w += k;
  if (v2 === v2) s += v2 * (k = ty * (1 - tx)), w += k;
  if (v3 === v3) s += v3 * (k = ty * tx), w += k;
  return w > 1e-6 ? s / w : NaN;
}

const weights = (o, t) => { // Catmull-Rom's, for the four points around t
  W4[o] = ((-t + 2) * t - 1) * t / 2;
  W4[o + 1] = ((3 * t - 5) * t * t + 2) / 2;
  W4[o + 2] = ((-3 * t + 4) * t + 1) * t / 2;
  W4[o + 3] = (t - 1) * t * t / 2;
};

// cubic is the value at lon, lat by Catmull-Rom between the 16 points around it, which hides the grid's lines;
// bilinear next to points without a value.
function cubic(G, a, lon, lat) {
  if (!a || !cell(G, lon, lat)) return NaN;
  const i = Math.floor(CELL[0]), j = Math.floor(CELL[1]);
  weights(0, CELL[0] - i);
  weights(4, CELL[1] - j);
  let s = 0;
  for (let k = 0; k < 4; k++) {
    const r = rowAt(G, i + k - 1) * G.nx;
    for (let m = 0; m < 4; m++) {
      const v = a[r + colAt(G, j + m - 1)];
      if (v !== v) return bilinear(G, a, lon, lat);
      s += W4[k] * W4[4 + m] * v;
    }
  }
  return s;
}

// palette is a layer's colors as a table of 256 RGBA entries from its lowest stop to its highest, and pos the entry
// for a value (in the layer's own unit, converted). ink holds the theme's text and accent colors as [r, g, b]; a
// layer FIELDS doesn't know goes from faint to full accent over lo to hi.
function palette(key, ink, lo, hi) {
  const stops = FIELDS[key]?.stops ?? [[lo, 'accent', 0.12], [hi, 'accent', 0.9]];
  const rgba = s => ink[s[1]] ? [...ink[s[1]], s[2] * 255] : [1, 3, 5, 7].map(k => k < s[1].length ? parseInt(s[1].slice(k, k + 2), 16) : 255);
  const cols = stops.map(rgba), lut = new Uint8ClampedArray(1024), n = stops.length - 1;
  for (let e = 0; e < 256; e++) {
    const t = e / 255 * n, k = Math.min(Math.floor(t), n - 1), p = t - k;
    for (let c = 0; c < 4; c++) lut[e * 4 + c] = cols[k][c] + (cols[k + 1][c] - cols[k][c]) * p;
  }
  const vs = stops.map(s => s[0]);
  const pos = v => {
    if (!(v === v)) return -1;
    if (v <= vs[0]) return 0;
    if (v >= vs[n]) return 255;
    let k = 0;
    while (v > vs[k + 1]) k++;
    return Math.round((k + (v - vs[k]) / (vs[k + 1] - vs[k] || 1)) / n * 255);
  };
  return { lut, pos };
}

const bounds = pts => pts.reduce((b, p) => [Math.min(b[0], p[0]), Math.min(b[1], p[1]), Math.max(b[2], p[0]), Math.max(b[3], p[1])],
  [Infinity, Infinity, -Infinity, -Infinity]);
const union = list => list.reduce((a, b) => [Math.min(a[0], b[0]), Math.min(a[1], b[1]), Math.max(a[2], b[2]), Math.max(a[3], b[3])]);

// topoRegions reads a TopoJSON topology, following the TopoJSON specification: arcs are lists of positions, quantized
// and delta-encoded when there's a transform; a ring joins arcs by index, ~i meaning arc i backwards, each arc starting
// where the one before ended.
function topoRegions(topo) {
  const tf = topo.transform, obj = topo.objects.countries || Object.values(topo.objects)[0];
  const arcs = topo.arcs.map(arc => {
    let x = 0, y = 0;
    return tf ? arc.map(p => [(x += p[0]) * tf.scale[0] + tf.translate[0], (y += p[1]) * tf.scale[1] + tf.translate[1]]) : arc;
  });
  const ring = ids => {
    const out = [];
    for (const i of ids) {
      const a = i < 0 ? arcs[~i].slice().reverse() : arcs[i];
      for (let j = out.length ? 1 : 0; j < a.length; j++) out.push(a[j]);
    }
    return out;
  };
  return (obj.type === 'GeometryCollection' ? obj.geometries : [obj]).map(g => ({
    id: g.id, name: g.properties?.name, rings: g.type === 'Polygon' ? g.arcs.map(ring) : g.type === 'MultiPolygon' ? g.arcs.flat().map(ring) : [],
  }));
}

function geoRegions(fc) {
  return (fc.features || []).map(f => {
    const g = f.geometry || {}, p = f.properties || {};
    return {
      id: f.id ?? p.iso_n3 ?? p.ISO_N3 ?? p.iso_a2 ?? p.ISO_A2 ?? p.id, name: p.name ?? p.NAME ?? p.ADMIN,
      rings: g.type === 'Polygon' ? g.coordinates : g.type === 'MultiPolygon' ? g.coordinates.flat() : [],
    };
  });
}

// cut splits a ring that wraps across the date line (±180°) into a piece on each side, each closed along the edge, so
// the flat map doesn't draw a band across the world. Natural Earth cuts most rings there, but in world-atlas a few,
// like Russia's and Fiji's, still wrap. A ring crossing an odd number of times goes round a pole and stays as it is.
function cut(ring) {
  const jump = i => Math.abs(ring[i + 1][0] - ring[i][0]) > 180;
  let n = 0;
  for (let i = 0; i < ring.length - 1; i++) n += jump(i);
  if (!n || n % 2) return [ring];
  const pieces = [];
  let cur = [];
  for (let i = 0; i < ring.length - 1; i++) {
    const p = ring[i], q = ring[i + 1];
    cur.push(p);
    if (!jump(i)) continue;
    const e = p[0] > 0 ? 180 : -180, dx = q[0] + 2 * e - p[0], lat = dx ? p[1] + (e - p[0]) / dx * (q[1] - p[1]) : p[1]; // dx 0: both on the edge
    cur.push([e, lat]);
    pieces.push(cur);
    cur = [[-e, lat]];
  }
  pieces[0] = [...cur, ...pieces[0]]; // the last stretch runs on into the first
  return pieces.map(g => { // back along the edge to where the piece started, following its curve
    const e = g[0][0], a = g.at(-1)[1], b = g[0][1], steps = Math.ceil(Math.abs(b - a) / 2);
    return [...g, ...Array.from({ length: steps }, (_, k) => [e, a + (b - a) * (k + 1) / steps])];
  });
}

// prepare projects regions once for every map: their path, boxes and middle, in projected units.
function prepare(list, lite) {
  return {
    lite, regions: list.map(r => {
      const c = lite ? null : country(r.id) ?? country(r.name);
      const P = r.rings.filter(g => g.length > 2).flatMap(cut).map(g => g.map(p => project(p[0], p[1]))), boxes = P.map(bounds);
      const big = boxes.reduce((a, b) => (b[2] - b[0]) * (b[3] - b[1]) > (a[2] - a[0]) * (a[3] - a[1]) ? b : a, [0, 0, 0, 0]);
      return {
        key: lite ? r.id : c?.a2 ?? String(r.id ?? r.name), name: lite ? CONTINENTS[r.id][0] : c?.name ?? r.name ?? String(r.id),
        continent: lite ? r.id : c?.continent, boxes, mid: c ? project(c.lon, c.lat) : [(big[0] + big[2]) / 2, (big[1] + big[3]) / 2],
        d: P.map(g => 'M' + g.map(p => p[0].toFixed(2) + ' ' + p[1].toFixed(2)).join('L') + 'Z').join(''),
      };
    }),
  };
}

// loadShapes gets the borders at url once for all maps, or the simplified world when there's no file (or no url).
const shapes = new Map();
function loadShapes(url) {
  if (!shapes.has(url)) shapes.set(url, (async () => {
    try {
      const r = url && await fetch(url);
      if (r?.ok) {
        const j = await r.json();
        return prepare(j.type === 'Topology' ? topoRegions(j) : geoRegions(j), false);
      }
    } catch (e) {
      console.warn('worldMap: could not read ' + url + ', using the simplified map', e);
    }
    const { LAND } = await import('./ui-map-lite.js'), by = {};
    for (const [id, flat] of LAND) (by[id] ||= []).push(Array.from({ length: flat.length / 2 }, (_, i) => [flat[2 * i], flat[2 * i + 1]]));
    return prepare(Object.entries(by).map(([id, rings]) => ({ id, rings })), true);
  })());
  return shapes.get(url);
}

let uid = 0;

// worldMap is a world map that lights up countries by value, glows at places and runs arcs between them, like a
// traffic or attack map.
//   ui.worldMap({ IT: 120, US: 900, DE: 310 }, { unit: 'req', links: [{ from: 'IT', to: 'US', value: 40 }] })
//   ui.worldMap([{ lat: 45.46, lon: 9.19, value: 30, label: 'Milan' }, …], { view: 'europe' })
// data is regions, { IT: 120 } or [{ id: 'IT', value: 120, label }] (ISO alpha-2 or numeric codes; on the simplified map
// also continents like europe), shaded on the scale, or points, [{ lat, lon, value, label, set, color, glow }] (or at: 'IT'
// or at: [lat, lon] in place of lat and lon), glowing brighter and wider by value. el.mode says which: 'regions' or
// 'points'. Colors are any CSS color or a tone (accent, good, warn, bad, neutral); left out, they follow the theme.
// Options:
//   links    [{ from, to, value, color, label }]: arcs from a country code or [lat, lon] to another, thicker and
//            stronger by value, with something running from → to (still when the system asks for less motion)
//   linkColor  the links' color (default the second chart color, --s2)
//   flow     what runs along the links: 'dashes' (default), 'comet' (a streak with a fading tail), 'pulse' (a dot) or
//            'none'; flowColor its color (default a lighter link color), flowSpeed how fast (1 normal, 2 twice as fast)
//   pointColor  the points' color (default tone, or the accent); glow how strong their glow is, 0 (only the dots) to 1
//   sets     colors for sets of points, { Servers: 'good', Attackers: 'bad' }: a point's set (its set key) colors it
//            (else the chart colors, in turn), names it in the readout, and has a button in the legend that hides or
//            shows its points
//   scale    { min, max } of the colors; by default 0 to the highest value
//   colors   [low, high], any CSS colors, for the scale; or tone, its high end. Default: faint to full accent
//   view     where it starts, and where ⌂ goes back to: a continent (europe, asia, africa, north-america,
//            south-america, oceania), a country code, a box [lon0, lat0, lon1, lat1], or { lat, lon, zoom } (zoom 1
//            shows the whole world, up to 64); el.zoomTo(target) flies to one later
//   zoom     false makes it static: no zooming or dragging, and no buttons (zoomTo still works)
//   highlight  a continent or country code, or a list of them: everything else is grayed out (the theme's
//            --land-dim), and it starts there unless view says otherwise
//   detail   a button that opens a larger map of the same data
//   legend   false hides it; { points: 'Cities', links: 'Traffic' } names those keys (links in several tones are
//            named by their first label)
//   shapes   where the country borders load from (default /static/world.json). Without that file, or with false,
//            it's a simplified world where regions are continents: data by country adds up into its continent's
//   note     false hides the small note saying the map is simplified
//   credit   a line in its corner saying where its data came from, like 'IP geolocation by DB-IP'; creditLink its
//            http(s) link, opened in a new tab
//   antarctica  shows it (default false)
//   onclick(item) runs on a click or Enter with { kind: 'region', id, name, value }, or the point or link with its kind
//   unit, digits (values as in format), height (px; default about half the width), label (for screen readers and
//   the larger view)
// The wheel or a pinch zooms, dragging pans, and + − ⌂ zoom in, out and back to the start. Hovering (or the arrow keys once it's
// focused, going through the regions or points with data) shows a value. set(data, { links }) redraws it.
export function worldMap(data, o = {}) {
  const { svg, clamp, num, TONES, still, wheelSteps } = _;
  const id = 'ui-map-' + ++uid, MAXK = 64;
  const X1 = project(180, 0)[0], X0 = -X1, Y0 = project(0, 84)[1], Y1 = project(0, o.antarctica ? -90 : -57)[1];
  const tc = c => TONES[c] || c;
  const [cLo, cHi] = o.colors ? o.colors.map(tc) : [null, tc(o.tone) || 'var(--accent)'];
  const pHi = tc(o.pointColor) || cHi, fixed = o.zoom === false, flow = still() ? 'none' : o.flow || 'dashes', speed = +o.flowSpeed || 1;
  const lit = [].concat(o.highlight ?? []).map(String), one = lit.length === 1 ? lit[0] : null;
  const ramp = s => cLo ? `color-mix(in srgb, ${cHi} ${Math.round(s * 100)}%, ${cLo})`
    : `color-mix(in srgb, ${cHi} ${Math.round(12 + 88 * s)}%, var(--panel))`;
  const fv = v => format(v, { unit: o.unit ?? '', digits: o.digits });
  const set = (e, a) => Object.entries(a).forEach(([k, v]) => e.setAttribute(k, typeof v === 'number' ? v.toFixed(1) : v));

  const blur = svg('filter', { id: id + '-blur', filterUnits: 'userSpaceOnUse' }), defs = svg('defs');
  blur.append(svg('feGaussianBlur', { stdDeviation: 5 }));
  defs.append(blur);
  const land = svg('g'), hovW = svg('g', { class: 'hov' }), world = svg('g');
  const glows = svg('g', { class: 'glows', filter: `url(#${id}-blur)` }), arcs = svg('g'), dots = svg('g', { class: 'dots' });
  const hovS = svg('g', { class: 'hov' });
  const plot = svg('svg', { class: 'plot', role: 'img' });
  const fimg = svg('image', { preserveAspectRatio: 'none', style: 'display: none' }), mark = svg('g', { style: 'pointer-events: none' }); // a field's colors; its place
  world.append(fimg, land, hovW);
  plot.append(defs, world, glows, arcs, dots, mark, hovS);
  const flow2 = h('canvas', { style: 'position: absolute; inset: 0; width: 100%; height: 100%; pointer-events: none' }); // a field's particles
  const tip = h('div', { class: 'ui-tip', hidden: true, 'aria-live': 'polite' });
  const note = h('div', { class: 'note', hidden: true }, 'Simplified map: add world.json for country borders');
  const credit = o.credit ? /^https?:\/\//.test(o.creditLink ?? '') ? h('a', { class: 'credit', href: o.creditLink, target: '_blank', rel: 'noopener' }, o.credit)
    : h('span', { class: 'credit' }, o.credit) : '';
  const tools = !fixed && h('div', { class: 'tools' },
    button('', () => zoomAt(1.6, W / 2, H / 2, true), { icon: 'plus', title: 'Zoom in', small: true }),
    button('', () => zoomAt(1 / 1.6, W / 2, H / 2, true), { icon: 'minus', title: 'Zoom out', small: true }),
    button('', () => (moved = false, go(start())), { icon: 'home', title: o.view ?? one ? 'Back to the start' : 'Whole world', small: true }));
  const box = h('div', { class: 'box' + (fixed ? ' static' : ''), tabIndex: 0, style: o.height ? null : `aspect-ratio: ${((X1 - X0) / (Y1 - Y0)).toFixed(3)}` },
    plot, flow2, tip, tools || '', note, credit);
  if (o.height) _.tall(box, o.height, 300);
  const keys = h('div', { class: 'ui-legend', hidden: true });
  const probe = h('i', { hidden: true }); // reads the theme's colors for the canvases
  const el = h('div', { class: 'ui-map' }, box, keys, probe);

  const off = new Set(); // sets of points hidden from the legend
  let S = null, mode = 'regions', R = [], P = [], sets = [], L = [], vals = new Map(), labels = new Map(), parts = new Map(), links = o.links || [];
  let lo = 0, hi = 1, over = false, total = 0, order = [], cur = null, shownAt = [], first = o.view ?? one, mouse = null;
  let W = 0, H = 0, f = 1, view = null, goal = null, anim = 0, moved = false; // moved: the viewer zoomed or dragged it
  const hits = new WeakMap(); // region and link elements → their item

  // ---- view: the projected point at the middle and the zoom (1 shows the whole world)
  const home = () => ({ x: 0, y: (Y0 + Y1) / 2, k: 1 });
  const start = () => target(o.view ?? one ?? (G && !G.round ? 'field' : null)) || home();
  const opening = () => target(first ?? (G && !G.round ? 'field' : null)) || home();
  const fix = v => {
    const k = clamp(v.k, 1, MAXK), hw = W / 2 / (f * k), hh = H / 2 / (f * k);
    return { k, x: 2 * hw >= X1 - X0 ? 0 : clamp(v.x, X0 + hw, X1 - hw), y: 2 * hh >= Y1 - Y0 ? (Y0 + Y1) / 2 : clamp(v.y, Y0 + hh, Y1 - hh) };
  };
  const screen = p => [W / 2 + (p[0] - view.x) * f * view.k, H / 2 + (p[1] - view.y) * f * view.k];
  const fitXY = ([x0, y0, x1, y1]) => fix({ x: (x0 + x1) / 2, y: (y0 + y1) / 2,
    k: 0.85 * Math.min(W / ((x1 - x0) * f || 1e-9), H / ((y1 - y0) * f || 1e-9)) });
  const boxXY = ([lon0, lat0, lon1, lat1]) => {
    const pts = [];
    for (let i = 0; i <= 8; i++) {
      const lon = lon0 + (lon1 - lon0) * i / 8, lat = lat0 + (lat1 - lat0) * i / 8;
      pts.push(project(lon, lat0), project(lon, lat1), project(lon0, lat), project(lon1, lat));
    }
    return bounds(pts);
  };
  // target is the view showing a continent, a country (its land near the center, so not French Guiana for France) or a box.
  const target = t => {
    if (t === 'field' && G?.box) { // a field's region, filling the box
      const [x0, y0, x1, y1] = G.box;
      return fix({ x: (x0 + x1) / 2, y: (y0 + y1) / 2, k: Math.max(W / ((x1 - x0) * f), H / ((y1 - y0) * f)) });
    }
    if (t == null || t === 'world' || t === 'field') return home();
    if (Array.isArray(t)) return fitXY(boxXY(t.map(Number)));
    if (typeof t === 'object') {
      const [x, y] = project(+t.lon || 0, +t.lat || 0);
      return fix({ x, y, k: +t.zoom || 1 });
    }
    const k = CONTINENTS[String(t).toLowerCase()], c = !k && country(t);
    if (k) return fitXY(boxXY(k[1]));
    if (!c) return null;
    const cos = Math.max(0.2, Math.cos(c.lat * D)), s = Math.max(c.size, 0.5);
    const near = boxXY([c.lon - s / cos, Math.max(-90, c.lat - s), c.lon + s / cos, Math.min(90, c.lat + s)]);
    const r = S && !S.lite && S.regions.find(r => r.key === c.a2);
    const inside = (r?.boxes || []).filter(([x0, y0, x1, y1]) => clamp((x0 + x1) / 2, near[0], near[2]) === (x0 + x1) / 2
      && clamp((y0 + y1) / 2, near[1], near[3]) === (y0 + y1) / 2);
    return fitXY(inside.length ? union(inside) : near);
  };

  // go flies to view v. The middle moves with 1 / zoom, which keeps a point steady on screen while zooming around it.
  const go = (v, ms = 700) => {
    cancelAnimationFrame(anim);
    goal = v;
    const a = view, t0 = performance.now(), r = a && Math.log(v.k / a.k);
    if (!a || still()) return void ((view = v), place());
    const step = now => {
      const t = Math.min(1, (now - t0) / ms), e = t < 0.5 ? 4 * t ** 3 : 1 - (2 - 2 * t) ** 3 / 2, k = a.k * Math.exp(r * e);
      const u = Math.abs(r) > 1e-3 ? (1 / k - 1 / a.k) / (1 / v.k - 1 / a.k) : e;
      view = { k, x: a.x + (v.x - a.x) * u, y: a.y + (v.y - a.y) * u };
      place();
      if (t < 1) anim = requestAnimationFrame(step);
    };
    anim = requestAnimationFrame(step);
  };
  // zoomAt zooms by fac around the screen point x, y, keeping it in place.
  const zoomAt = (fac, x, y, smooth) => {
    const b = goal || view;
    if (!b) return;
    const k = clamp(b.k * fac, 1, MAXK), d = 1 / (f * b.k) - 1 / (f * k);
    const v = fix({ k, x: b.x + (x - W / 2) * d, y: b.y + (y - H / 2) * d });
    moved = true;
    if (smooth) return go(v, 260);
    cancelAnimationFrame(anim);
    view = goal = v;
    place();
  };
  el.zoomTo = t => {
    moved = !!view;
    if (!view) first = t;
    else (t = target(t)) && go(t);
    return el;
  };

  // arc is a curve bowing upwards from a to b, and its middle.
  const arc = ([x0, y0], [x1, y1]) => {
    const dx = x1 - x0, dy = y1 - y0, d = Math.hypot(dx, dy) || 1, bend = Math.min(d * 0.3, 140) * (dx < 0 ? -1 : 1);
    const cx = (x0 + x1) / 2 + dy / d * bend, cy = (y0 + y1) / 2 - dx / d * bend, q = n => n.toFixed(1);
    return [`M${q(x0)} ${q(y0)}Q${q(cx)} ${q(cy)} ${q(x1)} ${q(y1)}`, [(x0 + 2 * cx + x1) / 4, (y0 + 2 * cy + y1) / 4]];
  };

  // place puts everything where the view says: the land by a transform, points and links by their screen positions.
  const place = () => {
    if (!view || !W) return;
    const s = f * view.k;
    world.setAttribute('transform', `translate(${(W / 2 - view.x * s).toFixed(2)} ${(H / 2 - view.y * s).toFixed(2)}) scale(${s.toFixed(5)})`);
    box.classList.toggle('zoomed', !fixed && view.k > 1.01);
    for (const p of P) {
      [p.sx, p.sy] = screen(p.xy);
      p.r = 5 + 13 * Math.sqrt(p.s); // screen pixels: zooming in pulls nearby places apart instead of growing them
      set(p.glow, { cx: p.sx, cy: p.sy, r: p.r });
      set(p.dot, { cx: p.sx, cy: p.sy, r: 1.5 + 1.5 * p.s });
    }
    for (const l of L) {
      const a = screen(l.pa), b = screen(l.pb);
      [l.d, l.mid] = arc(a, b);
      for (const e of l.els) e.setAttribute('d', l.d);
      set(l.ends[0], { cx: a[0], cy: a[1] });
      set(l.ends[1], { cx: b[0], cy: b[1] });
    }
    if (G?.g.place && Number.isFinite(+G.g.place.lat) && Number.isFinite(+G.g.place.lon)) {
      const [x, y] = screen(project(+G.g.place.lon, +G.g.place.lat));
      mark.setAttribute('transform', `translate(${x.toFixed(1)} ${y.toFixed(1)})`);
    }
    if (still()) drawLater();
    if (cur) box.matches(':focus-visible') ? show(cur) : show(null);
  };

  // runners are what moves along link l, from → to. The comet's layers and the pulse use a path length of 100, so a trip
  // takes as long on a short link as on a long one; links start at different times so they don't run in step.
  const runners = (l, s, style, i) => {
    if (flow === 'none') return [];
    if (flow === 'dashes') return [svg('path', { class: 'flow', style: `${style}; animation-duration: ${((2.6 - s) / speed).toFixed(2)}s` })];
    const layers = flow === 'pulse' ? [[0.01, l.w + 7, 0.3], [0.01, l.w + 3, 1]] : [[34, l.w, 0.15], [20, l.w + 0.5, 0.3], [10, l.w + 1, 0.55], [4, l.w + 1.5, 1]];
    const tail = Math.max(...layers.map(a => a[0])), ms = (3.4 - s) / speed * 1000;
    return layers.map(([len, w, op]) => {
      const e = svg('path', { class: 'flow run', pathLength: 100, style: `${style}; stroke-width: ${w.toFixed(2)}; opacity: ${op}; stroke-dasharray: ${len} 300` });
      e.animate([{ strokeDashoffset: len }, { strokeDashoffset: len - 100 - tail }], { duration: ms, iterations: Infinity, delay: -ms * (i * 0.37 % 1) });
      return e;
    });
  };

  // ---- data
  const isPt = x => x && typeof x === 'object' && (x.lat != null && x.lon != null || x.at != null);
  const ident = n => n.kind === 'region' ? n.r.key : n.kind === 'field' ? 'field' : n.kind + JSON.stringify(['label', 'lat', 'lon', 'at', 'from', 'to'].map(k => n.src[k]));
  const build = () => {
    if (!S) return;
    const was = cur && ident(cur);
    const list = Array.isArray(data) ? data : data && typeof data === 'object' ? Object.entries(data).map(([id, value]) => ({ id, value })) : [];
    vals = new Map();
    labels = new Map();
    parts = new Map();
    P = [];
    if (mode === 'points') {
      const named = list.filter(isPt).map(p => p.set ?? '').map(String).filter(Boolean);
      let auto = 0; // the chart colors go in turn to the sets without one of their own, as report_map.go's
      sets = [...new Set(named)].map(name => ({ name, c: tc(o.sets?.[name]) || `var(--s${auto++ % 8 + 1})` }));
      for (const p of list.filter(isPt)) {
        const ll = p.at != null ? where(p.at) : [+p.lon, +p.lat], set = String(p.set ?? '');
        if (off.has(set)) continue;
        if (ll && Number.isFinite(ll[0]) && Number.isFinite(ll[1])) P.push({ kind: 'point', src: p, xy: project(...ll), value: num(p.value), set,
          label: p.label ?? (typeof p.at === 'string' ? placeName(p.at) : null) });
      }
    } else {
      for (const x of list) {
        const v = num(x?.value), ref = String(x?.id ?? ''), c = country(ref);
        if (!Number.isFinite(v)) continue;
        const key = S.lite ? c?.continent ?? ref.toLowerCase() : c?.a2 ?? ref;
        vals.set(key, (vals.get(key) || 0) + v);
        if (S.lite && c) parts.set(key, [...parts.get(key) || [], [x.label ?? c.name, v]]);
        else if (x.label != null) labels.set(key, x.label);
      }
    }
    L = links.map(l => ({ kind: 'link', src: l, a: where(l.from), b: where(l.to), value: num(l.value) })).filter(l => l.a && l.b);

    const fin = (mode === 'points' ? P.map(p => p.value) : [...vals.values()]).filter(Number.isFinite);
    lo = o.scale?.min ?? 0;
    hi = o.scale?.max ?? Math.max(lo, ...fin);
    if (!(hi > lo)) hi = lo + 1;
    total = fin.reduce((a, b) => a + b, 0);
    const share = v => Number.isFinite(v) ? clamp((v - lo) / (hi - lo), 0, 1) : 0.5;

    for (const it of R) {
      it.value = vals.get(it.r.key);
      it.path.classList.toggle('v', it.value != null);
      it.path.style.setProperty('--c', it.value != null ? ramp(share(it.value)) : '');
    }
    glows.replaceChildren();
    dots.replaceChildren();
    arcs.replaceChildren();
    P.sort((a, b) => (a.value || 0) - (b.value || 0)); // the strongest on top
    for (const p of P) {
      p.s = share(p.value);
      p.c = tc(p.src.color ?? p.src.tone) || sets.find(x => x.name === p.set)?.c || pHi;
      const g = clamp(num(p.src.glow ?? o.glow ?? 1) || 0, 0, 1);
      glows.append(p.glow = svg('circle', { class: 'glow', style: `--c: ${p.c}; opacity: ${((0.3 + 0.7 * p.s) * g).toFixed(2)}` }));
      dots.append(p.dot = svg('circle', { class: 'dot', style: `--c: ${p.c}` }));
    }
    const most = Math.max(0, ...L.map(l => l.value).filter(Number.isFinite)) || 1;
    for (const [i, l] of L.entries()) {
      const s = Number.isFinite(l.value) ? clamp(l.value / most, 0, 1) : 0.5;
      l.c = tc(l.src.color ?? l.src.tone) || tc(o.linkColor) || 'var(--s2)';
      l.w = 1 + 2.5 * s;
      l.pa = project(...l.a);
      l.pb = project(...l.b);
      const style = `--c: ${l.c}; stroke-width: ${l.w.toFixed(2)}` + (o.flowColor ? `; --f: ${tc(o.flowColor)}` : ''), hit = svg('path', { class: 'hit' });
      l.els = [svg('path', { class: 'arc', style: `${style}; opacity: ${(0.3 + 0.5 * s).toFixed(2)}` }), ...runners(l, s, style, i), hit];
      l.ends = [0, 1].map(() => svg('circle', { class: 'end', r: 2.5, style: `--c: ${l.c}` }));
      arcs.append(...l.els, ...l.ends);
      hits.set(hit, l);
    }
    order = (mode === 'points' ? [...P] : R.filter(it => it.value != null)).sort((a, b) => (b.value || 0) - (a.value || 0));
    legend(over = fin.some(v => v > hi));
    const name = it => it.kind === 'region' ? labels.get(it.r.key) ?? it.r.name : it.label ?? '';
    const top = order.slice(0, 5).map(it => `${name(it)} ${fv(it.value)}`).join(', ') || 'no data yet';
    plot.setAttribute('aria-label', `${o.label ?? 'World map'}: ${top}` + (L.length ? `; ${L.length} links` : ''));
    cur = null;
    place();
    const again = was && [...R, ...P, ...L].find(n => ident(n) === was); // the readout stays through live updates
    again ? show(again, ...(again.kind === 'point' ? [] : shownAt)) : show(null);
  };

  const legend = over => {
    const names = o.legend || {}, items = [], tones = new Map();
    if (o.legend !== false) {
      if (mode === 'points' ? P.length : vals.size) {
        const bar = h('i', { style: `background: linear-gradient(90deg, ${ramp(0)}, ${ramp(1)})` });
        items.push(h('span', { class: 'scale' }, fv(lo), bar, fv(hi) + (over ? '+' : '')));
      }
      if (P.some(p => !p.set)) items.push(h('span', { class: 'pts' }, h('i', { style: `--c: ${pHi}` }), names.points ?? 'Points'));
      for (const { name, c } of sets) { // a button per set: hides its points, or shows them again
        items.push(h('button', { type: 'button', class: 'pts set', 'aria-pressed': String(!off.has(name)), title: (off.has(name) ? 'Show ' : 'Hide ') + name,
          onclick: () => { off.has(name) ? off.delete(name) : off.add(name); build(); } }, h('i', { style: `--c: ${c}` }), name));
      }
      for (const l of L) if (!tones.has(l.c)) tones.set(l.c, l.src.label);
      for (const [c, t] of tones) {
        items.push(h('span', { class: 'lns' }, h('i', { style: `--c: ${c}` }), (tones.size > 1 && t) || names.links || 'Links'));
      }
      if (G && flo === flo) { // the field's colors over the values it has now
        const stops = Array.from({ length: 7 }, (_, k) => rgba(flo + (fhi - flo) * k / 6)).join(', ');
        items.push(h('span', { class: 'scale' }, h('b', {}, FIELDS[layer]?.name ?? layer), ff(flo, false),
          h('i', { style: `background: linear-gradient(90deg, ${stops})` }), ff(fhi)));
      } else if (G && view) items.push(h('span', {}, `No ${(FIELDS[layer]?.name ?? layer ?? 'values').toLowerCase()} in this area`)); // waves inland
    }
    if (G?.times.length > 1) items.push(when);
    keys.replaceChildren(...items);
    keys.hidden = !items.length;
  };

  // ---- weather fields (o.field, a grid as readGrid reads it): one of its values (o.layer) as smooth colors under the
  // borders, the wind moving over it as particles (on the waves layer, the waves), and a slider through its hours.
  let G = null, layer = o.layer, hour = 0, ink = null, pal = null, conv = v => v, flo = NaN, fhi = NaN;
  const FW = 720; // the colors' width in pixels, whatever the map's size: the grid is far coarser
  const fcan = document.createElement('canvas'), dot = document.createElement('canvas').getContext('2d', { willReadFrequently: true });
  const slide = h('input', { type: 'range', min: 0, step: 1, value: 0, 'aria-label': 'Hour shown' }), at0 = h('output');
  const when = h('span', { class: 'ui-slider', style: 'flex: 1 1 180px' }, slide, at0);
  const unitOf = k => String(G?.g.units?.[k] ?? (k === layer ? o.unit ?? '' : ''));
  const ff = (v, unit = true) => format(v, { unit: unit ? unitOf(layer) : '', digits: FIELDS[layer]?.digits ?? o.digits });
  const inkOf = v => { // a CSS color as [r, g, b], resolved where the map is
    probe.style.color = v;
    dot.clearRect(0, 0, 1, 1);
    dot.fillStyle = '#000';
    dot.fillStyle = getComputedStyle(probe).color;
    dot.fillRect(0, 0, 1, 1);
    return [...dot.getImageData(0, 0, 1, 1).data.slice(0, 3)];
  };
  const rgba = v => {
    const e = pal.pos(conv(v)) * 4, c = pal.lut;
    return `rgb(${c[e]} ${c[e + 1]} ${c[e + 2]} / ${(c[e + 3] / 255).toFixed(2)})`;
  };
  const stamp = i => {
    const t = +G.times[i] * 1000;
    return i === 0 && t <= Date.now() ? 'Now' : new Date(t).toLocaleString(undefined, { weekday: 'short', hour: '2-digit', minute: '2-digit' });
  };
  slide.addEventListener('input', () => {
    hour = +slide.value;
    refresh();
  });

  // setField reads a new grid, keeping the hour picked if it has it.
  const setField = g => {
    const t = hour > 0 ? G?.times[hour] : null;
    G = readGrid(g);
    if (!G) return;
    hour = Math.max(0, G.times.indexOf(t));
    const lats = [G.lat0, G.lat0 + G.dlat * (G.ny - 1)], n = Math.max(...lats), s = Math.min(...lats);
    G.box = G.round ? [X0, project(0, n)[1], X1, project(0, s)[1]] : boxXY([G.lon0, s, G.lon0 + G.dlon * (G.nx - 1), n]);
    G.box[0] = Math.max(G.box[0], X0); // shortcut: a region across the date line shows its side of it; draw the rest at the other edge if one's needed
    G.box[2] = Math.min(G.box[2], X1);
    slide.max = G.times.length - 1;
    slide.value = hour;
    if (tools) tools.lastChild.title = tools.lastChild.ariaLabel = o.view ?? one ?? !G.round ? 'Back to the start' : 'Whole world'; // ⌂ goes back to a region's grid
  };

  // paintField draws the layer's colors into an image the land's transform carries, so zooming and dragging cost
  // nothing; pressure gets its isobars, every 4 hPa.
  const paintField = () => {
    const a = G && G.vals(layer, hour);
    fimg.style.display = a ? '' : 'none';
    flo = fhi = NaN;
    if (!a) return;
    let lo = Infinity, hi = -Infinity;
    for (const v of a) if (v === v) [lo, hi] = [Math.min(lo, v), Math.max(hi, v)];
    if (lo > hi) return;
    [flo, fhi] = [lo, hi];
    conv = FIELDS[layer] && TO[unitOf(layer)] || (v => v);
    pal = palette(layer, ink, lo, hi);
    const [x0, y0, x1, y1] = G.box, cw = FW, ch = clamp(Math.round(FW * (y1 - y0) / (x1 - x0)), 2, FW), step = FIELDS[layer]?.lines;
    [fcan.width, fcan.height] = [cw, ch];
    const ctx = fcan.getContext('2d'), img = ctx.createImageData(cw, ch), px = img.data, lut = pal.lut, above = new Float32Array(cw).fill(NaN);
    for (let r = 0; r < ch; r++) {
      const t = theta(y0 + (r + 0.5) / ch * (y1 - y0)), lat = latOf(t), k = lonPer(t);
      let left = NaN;
      for (let c = 0; c < cw; c++) {
        const lon = (x0 + (c + 0.5) / cw * (x1 - x0)) * k, v = Math.abs(lon) <= 180 ? cubic(G, a, lon, lat) : NaN, e = pal.pos(conv(v)) * 4, q = (r * cw + c) * 4;
        if (e < 0) {
          left = above[c] = NaN;
          continue;
        }
        px[q] = lut[e];
        px[q + 1] = lut[e + 1];
        px[q + 2] = lut[e + 2];
        px[q + 3] = lut[e + 3];
        if (!step) continue;
        const b = Math.floor(v / step);
        if (b !== left && left === left || b !== above[c] && above[c] === above[c]) { // a line between bands
          for (let j = 0; j < 3; j++) px[q + j] += (ink.text[j] - px[q + j]) * 0.7; // stronger than the borders, to tell them apart
          px[q + 3] = 255;
        }
        left = above[c] = b;
      }
    }
    ctx.putImageData(img, 0, 0);
    fimg.setAttribute('href', fcan.toDataURL());
    for (const [k, v] of [['x', x0], ['y', y0], ['width', x1 - x0], ['height', y1 - y0]]) fimg.setAttribute(k, v.toFixed(4));
    fimg.style.opacity = FIELDS[layer]?.alpha ? 1 : 0.86;
  };

  // The particles: where each is (lon, lat), how long it has left, and its trail, the last TRAIL places it was in
  // projected units (so moving the view leaves it where it was on the map). Typed arrays, so a frame allocates
  // nothing.
  const MAXP = 1600, TRAIL = 16;
  const pLon = new Float32Array(MAXP), pLat = new Float32Array(MAXP), pAge = new Float32Array(MAXP);
  const TX = new Float32Array(MAXP * TRAIL), TY = new Float32Array(MAXP * TRAIL);
  let nP = 0, U = null, V = null, head = 0, raf = 0, lastT = 0, onScreen = false, stillQ = 0, wctx = null;

  // vectors are the wind's (or the waves') parts east and north, in m/s, at each point for the hour shown. Waves
  // move by their period: longer swells run faster.
  const vectors = () => {
    U = V = null;
    const waves = layer === 'wave', sp = G && o.particles !== false && G.vals(waves ? 'wavePeriod' : 'wind', hour), dir = sp && G.vals(waves ? 'waveDir' : 'windDir', hour);
    if (!dir) return;
    const k = waves ? v => v * 0.8 : TO[unitOf('wind')] || (v => v);
    U = new Float32Array(sp.length);
    V = new Float32Array(sp.length);
    for (let i = 0; i < sp.length; i++) { // the direction is where it comes from
      U[i] = -k(sp[i]) * Math.sin(dir[i] * D);
      V[i] = -k(sp[i]) * Math.cos(dir[i] * D);
    }
  };
  // inField says whether a projected point is where the colors are, so particles and the readout stay there too.
  const inField = (x, y) => x >= G.box[0] && x <= G.box[2] && y >= G.box[1] && y <= G.box[3];
  // onLand says whether a projected point is on land, from the borders drawn once into a mask, so the waves'
  // particles stay at sea though the grid is coarser than the coasts.
  let landA = null, landK = 0, landY = 0, landW = 1024, landH = 0;
  const onLand = (x, y) => {
    if (!landA && S) {
      const yA = project(0, 90)[1], c = document.createElement('canvas'), ctx = c.getContext('2d', { willReadFrequently: true });
      [landK, landY] = [landW / (X1 - X0), yA];
      [c.width, c.height] = [landW, landH = Math.ceil((project(0, -90)[1] - yA) * landK)];
      ctx.setTransform(landK, 0, 0, landK, -X0 * landK, -yA * landK);
      ctx.fill(new Path2D(S.regions.map(r => r.d).join('')), 'evenodd');
      landA = ctx.getImageData(0, 0, landW, landH).data.filter((_, k) => k % 4 === 3);
    }
    const i = Math.floor((x - X0) * landK), j = Math.floor((y - landY) * landK);
    return !!landA && i >= 0 && j >= 0 && i < landW && j < landH && landA[j * landW + i] > 127;
  };
  // spawn puts particle i somewhere in view with a wind (or at sea with waves), false when a few tries find none.
  const spawn = i => {
    const s = f * view.k;
    for (let n = 0; n < 6; n++) {
      const x = view.x + (Math.random() - 0.5) * W / s, y = view.y + (Math.random() - 0.5) * H / s;
      if (!inField(x, y) || !unprojLL(x, y) || layer === 'wave' && onLand(x, y)) continue;
      const u = bilinear(G, U, LL[0], LL[1]);
      if (u !== u) continue;
      pLon[i] = LL[0];
      pLat[i] = LL[1];
      pAge[i] = 30 + Math.random() * 70;
      for (let k = 0; k < TRAIL; k++) TX[i * TRAIL + k] = TY[i * TRAIL + k] = NaN;
      TX[i * TRAIL + head] = x;
      TY[i * TRAIL + head] = y;
      return true;
    }
    pAge[i] = 0;
    return false;
  };
  // advance moves every particle one step of px pixels per m/s, as the view is now.
  const advance = px => {
    const s = f * view.k, deg = px / (s * 115 * D), next = (head + 1) % TRAIL, sea = layer === 'wave'; // 115: projected units per radian, about
    for (let i = 0; i < nP; i++) {
      const at = i * TRAIL;
      if (pAge[i]-- <= 0 && !spawn(i)) {
        TX[at + next] = NaN;
        continue;
      }
      const lon = pLon[i], lat = pLat[i], u = bilinear(G, U, lon, lat), v = bilinear(G, V, lon, lat);
      let nlon = lon + u * deg / Math.max(0.15, Math.cos(lat * D)), nlat = Math.max(-89, Math.min(89, lat + v * deg));
      if (nlon > 180 || nlon < -180) nlon -= Math.sign(nlon) * 360;
      projXY(nlon, nlat);
      const x = W / 2 + (PXY[0] - view.x) * s, y = H / 2 + (PXY[1] - view.y) * s;
      if (!(u === u && v === v) || x < -10 || y < -10 || x > W + 10 || y > H + 10 || !inField(PXY[0], PXY[1]) || sea && onLand(PXY[0], PXY[1])) pAge[i] = 0; // gone: a new one next step
      if (Math.abs(nlon - lon) > 180) TX[at + head] = NaN; // round the back of the world: no line across it
      pLon[i] = nlon;
      pLat[i] = nlat;
      TX[at + next] = PXY[0];
      TY[at + next] = PXY[1];
    }
    head = next;
  };
  // drawTrails draws every trail, older parts fainter, in the theme's text color.
  const ALPHAS = [0.18, 0.4, 0.7, 0.95];
  const drawTrails = () => {
    if (!wctx) return;
    wctx.clearRect(0, 0, W, H);
    if (!U) return;
    wctx.strokeStyle = ink.css; // set each time: resizing the canvas forgets it
    wctx.lineWidth = 1;
    const s = f * view.k, ox = W / 2 - view.x * s, oy = H / 2 - view.y * s, per = (TRAIL - 1) / ALPHAS.length;
    for (let g = 0; g < ALPHAS.length; g++) {
      wctx.beginPath();
      for (let i = 0; i < nP; i++) {
        const at = i * TRAIL;
        for (let k = Math.ceil(g * per); k < (g + 1) * per; k++) { // k steps from the oldest
          const a = at + (head + 1 + k) % TRAIL, b = at + (head + 2 + k) % TRAIL;
          if (TX[a] === TX[a] && TX[b] === TX[b]) {
            wctx.moveTo(ox + TX[a] * s, oy + TY[a] * s);
            wctx.lineTo(ox + TX[b] * s, oy + TY[b] * s);
          }
        }
      }
      wctx.globalAlpha = ALPHAS[g];
      wctx.stroke();
    }
  };
  // seed scatters the particles over the view, as many as its size calls for.
  const seed = () => {
    nP = U && W ? Math.min(MAXP, Math.round(W * H / 420)) : 0;
    for (let i = 0; i < nP; i++) spawn(i);
  };
  // stillPicture is the particles' trails at one moment, for those who asked for less motion: drawn again as the
  // view or the data changes.
  const stillPicture = () => {
    seed();
    for (let i = 0; i < TRAIL; i++) advance(0.3);
    drawTrails();
  };
  const drawLater = () => stillQ ||= requestAnimationFrame(() => (stillQ = 0, view && stillPicture()));
  const frame = now => {
    raf = 0;
    if (!el.isConnected || !onScreen || !U || CALM.matches) return;
    raf = requestAnimationFrame(frame);
    if (now - lastT < 33) return; // about 30 a second is smooth enough, at half the work
    lastT = now;
    advance(0.2);
    drawTrails();
  };
  const animate = () => {
    if (!view || !U) return void drawTrails();
    if (still()) return drawLater();
    if (!raf && onScreen) raf = requestAnimationFrame(frame);
  };
  new IntersectionObserver(([e]) => (onScreen = e.isIntersecting) && animate()).observe(box); // stops off screen; a hidden tab gets no frames

  // refresh draws the field again: its colors, the land over them, its particles, its legend and readout.
  const refresh = () => {
    if (!view) return;
    ink = { text: inkOf('var(--text)'), accent: inkOf('var(--accent)') };
    ink.css = `rgb(${ink.text.join(' ')})`;
    wctx ||= flow2.getContext('2d');
    paintField();
    // Borders over the colors; on the waves layer the land hides them, as the sea has the waves. See-through colors
    // (rain, clouds) go over the land instead, so where there's none the map still shows land and sea.
    const thin = FIELDS[layer]?.alpha;
    world.insertBefore(fimg, thin ? hovW : land);
    for (const it of R) {
      it.path.style.fill = !G || thin ? '' : layer === 'wave' ? 'color-mix(in srgb, var(--text) 10%, var(--panel))' : 'transparent';
      it.path.style.stroke = G ? 'color-mix(in srgb, var(--text) 42%, transparent)' : '';
    }
    mark.replaceChildren();
    const p = G?.g.place;
    if (p && Number.isFinite(+p.lat) && Number.isFinite(+p.lon)) {
      mark.append(svg('circle', { r: 3.5, style: 'fill: var(--text); stroke: var(--panel); stroke-width: 1.5' }),
        svg('text', { x: 7, y: 4, style: 'font-size: 11px; font-weight: 600; fill: var(--text); stroke: var(--panel); stroke-width: 3px; paint-order: stroke' }));
      mark.lastChild.textContent = p.name ?? '';
    }
    at0.textContent = G?.times.length ? stamp(hour) : '';
    vectors();
    seed();
    legend(over);
    plot.setAttribute('aria-label', `${o.label ?? 'Weather map'}` + (flo === flo ? `: ${FIELDS[layer]?.name ?? layer} ${ff(flo, false)} to ${ff(fhi)}` : '')
      + (G?.times.length ? `, ${stamp(hour)}` : ''));
    place();
    animate();
  };

  // ---- hover, keyboard and clicks
  const pct = v => {
    const p = v / total * 100;
    return (p > 0 && p < 1 ? '<1' : Math.round(p)) + '% of the total';
  };
  const show = (it, x, y) => {
    cur = it;
    hovW.replaceChildren();
    hovS.replaceChildren();
    if (!it) return void (tip.hidden = true);
    let title, lines;
    if (it.kind === 'region') {
      const v = it.value;
      hovW.append(svg('path', { class: 'lift', d: it.r.d }));
      title = labels.get(it.r.key) ?? it.r.name;
      lines = v == null ? [[null, null, 'No data']] : [[it.path.style.getPropertyValue('--c'), fv(v), total > 0 && pct(v)],
        ...(parts.get(it.r.key) || []).sort((a, b) => b[1] - a[1]).slice(0, 4).map(([n, pv]) => [null, fv(pv), n])];
      if (x == null) [x, y] = screen(it.r.mid);
    } else if (it.kind === 'field') {
      const { lon, lat } = it, v = cubic(G, G.vals(layer, hour), lon, lat), name = FIELDS[layer]?.name ?? layer;
      cell(G, lon, lat);
      const near = k => G.vals(k, hour)?.[Math.round(CELL[0]) * G.nx + colAt(G, Math.round(CELL[1]))] ?? NaN; // directions aren't averaged
      const from = k => { const d = near(k); return d === d ? ' from ' + ['N', 'NE', 'E', 'SE', 'S', 'SW', 'W', 'NW'][Math.round(d / 45) & 7] : ''; };
      const ws = bilinear(G, G.vals('wind', hour), lon, lat), wp = near('wavePeriod');
      title = `${Math.abs(lat).toFixed(1)}°${lat < 0 ? 'S' : 'N'}, ${Math.abs(lon).toFixed(1)}°${lon < 0 ? 'W' : 'E'} · ${stamp(hour)}`;
      lines = [v === v ? [rgba(v), ff(v), name + (layer === 'wind' ? from('windDir') : layer === 'wave' ? from('waveDir') : '')] : [null, null, 'No ' + name.toLowerCase()]];
      if (ws === ws && layer !== 'wind') lines.push([null, format(ws, { unit: unitOf('wind'), digits: 0 }), 'wind' + from('windDir')]);
      if (layer === 'wave' && wp === wp) lines.push([null, format(wp, { unit: unitOf('wavePeriod'), digits: 0 }), 'between waves']);
      [x, y] = shownAt.length && x == null ? shownAt : [x, y];
    } else if (it.kind === 'point') {
      hovS.append(svg('circle', { class: 'ring', cx: it.sx, cy: it.sy, r: 6 }));
      title = it.label;
      lines = [[it.c, fv(it.value), it.set || null]];
      [x, y] = [it.sx, it.sy];
    } else {
      hovS.append(svg('path', { class: 'halo', d: it.d, style: `stroke-width: ${it.w + 4}` }));
      title = `${placeName(it.src.from)} → ${placeName(it.src.to)}`;
      lines = [[it.c, fv(it.value), it.src.label]];
      if (x == null) [x, y] = it.mid;
    }
    tip.replaceChildren(...[title && h('small', {}, title),
      ...lines.map(([c, v, t]) => h('div', { style: c ? `--c: ${c}` : null }, c && h('i'), v != null && h('b', {}, v), t && h('span', {}, t))),
    ].filter(Boolean));
    tip.hidden = false;
    shownAt = [x, y];
    const w = tip.offsetWidth, th = tip.offsetHeight;
    tip.style.left = Math.max(0, x + 14 + w > W ? x - 14 - w : x + 14) + 'px';
    tip.style.top = clamp(y - th / 2, 0, Math.max(0, H - th)) + 'px';
  };
  const at = e => {
    const b = box.getBoundingClientRect();
    return [e.clientX - b.left, e.clientY - b.top];
  };
  // pick is the point nearest x, y (within its glow), else the link or (with regions) the region under the pointer.
  const pick = (e, [x, y]) => {
    let best = null, bd = Infinity;
    for (const p of P) {
      const d = Math.hypot(p.sx - x, p.sy - y);
      if (d < Math.max(10, p.r * 0.7) && d < bd) [best, bd] = [p, d];
    }
    const it = best || hits.get(document.elementFromPoint(e.clientX, e.clientY));
    if (G && (!it || it.kind === 'region')) { // over a field, the weather there
      const s = f * view.k, px = view.x + (x - W / 2) / s, py = view.y + (y - H / 2) / s, ll = inField(px, py) && unproject(px, py);
      return ll && cell(G, ll[0], ll[1]) ? { kind: 'field', lon: ll[0], lat: ll[1] } : null;
    }
    return it && !(it.kind === 'region' && mode === 'points') ? it : null; // in points mode the land is only a backdrop
  };
  const out = it => it.kind === 'region' ? { kind: 'region', id: it.r.key, name: labels.get(it.r.key) ?? it.r.name, value: it.value }
    : it.kind === 'field' ? { kind: 'field', lat: it.lat, lon: it.lon, value: cubic(G, G.vals(layer, hour), it.lon, it.lat) }
    : { ...it.src, kind: it.kind };

  // One pointer drags the map; two pinch it. Either way the map point under the pointers' middle stays under it.
  const ptrs = new Map();
  let press = null;
  plot.addEventListener('pointerdown', e => {
    if (e.button || !view) return;
    plot.setPointerCapture(e.pointerId);
    ptrs.set(e.pointerId, at(e));
    press = { from: at(e), moved: ptrs.size > 1 };
  });
  plot.addEventListener('pointermove', e => {
    const p = mouse = at(e);
    if (!ptrs.has(e.pointerId) || fixed) return void show(pick(e, p), ...p);
    const before = [...ptrs.values()];
    ptrs.set(e.pointerId, p);
    if (!press.moved && Math.hypot(p[0] - press.from[0], p[1] - press.from[1]) < 4) return;
    press.moved = true;
    box.classList.add('drag');
    const after = [...ptrs.values()], mid = q => q.length > 1 ? [(q[0][0] + q[1][0]) / 2, (q[0][1] + q[1][1]) / 2] : q[0];
    const span = q => q.length > 1 ? Math.hypot(q[0][0] - q[1][0], q[0][1] - q[1][1]) : 1;
    const m0 = mid(before), m1 = mid(after), k = clamp(view.k * span(after) / (span(before) || 1), 1, MAXK);
    const wx = view.x + (m0[0] - W / 2) / (f * view.k), wy = view.y + (m0[1] - H / 2) / (f * view.k);
    cancelAnimationFrame(anim);
    view = goal = fix({ k, x: wx - (m1[0] - W / 2) / (f * k), y: wy - (m1[1] - H / 2) / (f * k) });
    moved = true;
    place();
  });
  const up = e => {
    if (!ptrs.delete(e.pointerId)) return;
    if (ptrs.size) return void (press.moved = true);
    box.classList.remove('drag');
    if (e.type !== 'pointerup' || press.moved) return;
    const it = pick(e, at(e));
    show(it, ...at(e));
    if (it) o.onclick?.(out(it));
  };
  plot.addEventListener('pointerup', up);
  plot.addEventListener('pointercancel', up);
  plot.addEventListener('pointerleave', e => e.pointerType === 'mouse' && !ptrs.size && !box.matches(':focus-visible') && show(null));
  if (!fixed) wheelSteps(box, d => zoomAt(d > 0 ? 1.5 : 1 / 1.5, ...(mouse || [W / 2, H / 2]), true));
  box.addEventListener('wheel', e => { // a touchpad pinch comes as the wheel with ctrl
    if (!e.ctrlKey || fixed) return;
    e.preventDefault();
    zoomAt(Math.exp(-e.deltaY / 100), ...at(e));
  }, { passive: false });

  box.addEventListener('focus', () => box.matches(':focus-visible') && order.length && show(order[0]));
  box.addEventListener('blur', () => show(null));
  box.addEventListener('keydown', e => {
    const n = order.length, i = order.indexOf(cur), d = { ArrowRight: 1, ArrowDown: 1, ArrowLeft: -1, ArrowUp: -1 }[e.key];
    if (d && n) show(order[i < 0 ? (d > 0 ? 0 : n - 1) : (i + d + n) % n]);
    else if ((e.key === 'Home' || e.key === 'End') && n) show(order[e.key === 'Home' ? 0 : n - 1]);
    else if ((e.key === '+' || e.key === '=') && !fixed) zoomAt(1.6, W / 2, H / 2, true);
    else if (e.key === '-' && !fixed) zoomAt(1 / 1.6, W / 2, H / 2, true);
    else if (e.key === '0' && !fixed) moved = false, go(start());
    else if ((e.key === 'Enter' || e.key === ' ') && cur) o.onclick?.(out(cur));
    else if (e.key === 'Escape' && cur) show(null);
    else return;
    e.preventDefault();
  });

  if (o.detail) {
    box.append(moreButton(() => expand(o.label ?? 'World map',
      worldMap(data, { ...o, links, detail: false, height: null }))));
  }

  new ResizeObserver(() => {
    const w = box.clientWidth, hh = box.clientHeight;
    if (!w || !hh || w === W && hh === H) return;
    [W, H] = [w, hh];
    f = Math.min(W / (X1 - X0), H / (Y1 - Y0));
    set(blur, { x: -40, y: -40, width: W + 80, height: H + 80 });
    if (view) view = goal = moved ? fix(view) : opening(); // until the viewer moves it, it keeps showing what it opened on
    [flow2.width, flow2.height] = [W, H];
    ready();
    if (G && view) seed(), animate();
  }).observe(box);
  // ready shows the first view once both the size and the shapes are known.
  const ready = () => {
    if (!S || !W) return;
    if (view) return place();
    view = goal = opening();
    G ? refresh() : place();
  };
  loadShapes(o.shapes === undefined ? '/static/world.json' : o.shapes).then(s => {
    S = s;
    const on = r => lit.some(t => { // the simplified map's regions are continents: a country lights up its own
      const c = !CONTINENTS[t.toLowerCase()] && country(t), k = c ? c.continent : t.toLowerCase();
      return c && !s.lite ? r.key === c.a2 : r.continent === k;
    });
    R = s.regions.filter(r => o.antarctica || r.continent !== 'antarctica').map(r => {
      const it = { kind: 'region', r, path: svg('path', { class: 'rg' + (lit.length ? on(r) ? ' lit' : ' dim' : ''), d: r.d }) };
      hits.set(it.path, it);
      land.append(it.path);
      return it;
    });
    note.hidden = !s.lite || o.note === false;
    build();
    ready();
  });

  el.set = (d, { links: l, field, layer: k } = {}) => {
    data = d;
    if (l !== undefined) links = l || [];
    if (k !== undefined) layer = o.layer = k;
    const had = !!G;
    if (field !== undefined) setField(o.field = field);
    const list = Array.isArray(d) ? d : [];
    mode = list.some(isPt) ? 'points' : 'regions';
    build();
    if (G && !had && view && !moved) go(opening()); // a region's field arrived after the map opened
    if (G || had) refresh();
    return el;
  };
  Object.defineProperty(el, 'mode', { get: () => mode });
  return el.set(data, { field: o.field });
}
