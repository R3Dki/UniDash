# Themes

A theme is the look of a dashboard: its colors, background, cards, corners and fonts. It's a plain CSS file, so a
theme can be as small as one color or restyle everything.

- [Using themes](#using-themes)
- [Making a theme](#making-a-theme)
- [The variables](#the-variables)
- [How the look is put together](#how-the-look-is-put-together)
- [Tips](#tips)

## Using themes

In **Dashboard settings → Style**:

- **Import…** loads a theme file (`.css`) into this dashboard. It replaces the dashboard's colors, background and
  style; the grid (columns, row height, gap) stays as it is. The theme's name shows above the buttons, with
  **Remove** to go back to UniDash's own look.
- **Export** saves the dashboard's look as a theme file: its imported theme if it has one, its style settings, and
  its custom CSS, all in one file you can import into any dashboard, on this server or another.
- **Template** saves UniDash's own look, with every variable explained: the starting point for a new theme.

**Themes that come with UniDash** are the row of buttons at the top. Picking one is the same as importing its file,
so **Export**, **Remove** and the style settings work on it as on any imported theme. **Midnight** is UniDash's own
look (the template): picking it clears the dashboard's theme and style settings. Seven have a moving **wallpaper**,
a shader drawn behind the page that starts somewhere new every time:

| Theme | |
|---|---|
| **Midnight** | UniDash's own look: a deep blue night with scattered stars and soft indigo, violet and teal glows, glass cards with a light top edge and a soft shadow |
| **Daylight** | a bright morning: a sky-colored page with peach and blue light in the corners, white cards floating on soft shadows instead of borders, dark titles. It prints well |
| **Ember** | wallpaper: sparks rising from a warm glow at the bottom. Smoky glass cards with a glowing lower edge, amber titles, warm series, links that carry sparks |
| **Forest** | wallpaper: fireflies drifting through low mist. Mossy glass cards, big round corners, pill controls, a humanist font, earthy series, winding links with fireflies on them |
| **Mono** | wallpaper: slowly shifting contour lines. Black and white like print: white-bordered cards with hard offset shadows, square corners, heavy underlined titles, grays everywhere but one signal red for what's critical |
| **Ops Dark**, **Ops Light** | flat and dense, in the style of Grafana's dark and light themes: solid panels, thin borders, small corners, plain panel titles, its series colors, logs colored as its log panel does |
| **Neon** | a synthwave night: a glowing horizon and grid drawn in CSS, cyan-edged glowing cards and titles, neon series and log levels, network links that glow, march and carry fast dots |
| **Blueprint** | blue drawing paper with a fine and a coarse grid, widgets as dashed boxes with no card, square corners, condensed text, dashed network links |
| **Aurora** | frosted glass under three soft glows: nearly clear cards with a heavy blur, big round corners, pill-shaped controls, a rounded font, pastel series, curved links |
| **Terminal** | a green phosphor screen: scanlines, monospace everywhere, square corners, titles written as prompts, green and amber series |
| **Paper** | a printed page: warm paper, widgets on the page itself with no cards, serif text, small-capital titles over a thin rule, ink-colored series |
| **Outrun** | wallpaper: a striped sun setting over an endless scrolling grid, under stars. Violet glass cards with hot pink edges, chrome sunset titles in heavy italics, synthwave series, glowing pink links with cyan dots |
| **Deep Space** | wallpaper: violet and teal nebula gas among twinkling stars, the whole sky slowly turning round a pole. Nearly clear cards with a heavy blur, wide-spaced titles, cosmic series |
| **Lava Lamp** | wallpaper: warm wax blobs rising and merging in a plum lamp. Round plum glass cards, pill-shaped everything, a rounded font with golden titles, groovy series, thick round links |
| **Abyss** | wallpaper: rippling caustic light and slanting rays fading into the deep. Glassy blue-green cards, aqua titles, ocean series, links that sway like currents |

Their files are in `src/web/themes/` in the source, and on your server at `/static/themes/<name>.css`: a good
starting point for a theme of your own.

Changes preview at once and are saved with **Done**, like the other settings. After importing, the style settings
still work on top of the theme: picking an accent color or a corner radius changes just that. Picking another of
the themes replaces it. Choosing a background of the dashboard's own (*Background*) turns a theme's wallpaper off.

A theme belongs to the dashboard it was imported into. To use one theme on several dashboards, import it into each.
A dashboard's export (*Menu → Export this dashboard*) carries its theme along.

## Making a theme

1. In *Dashboard settings → Style*, press **Template**. You get `unidash-theme.css`, UniDash's own look. It's the
   same file as `src/web/theme.css` in the source.
2. Rename it, open it in any text editor and set the name in the comment at the top:

   ```css
   /* UniDash theme
    * Name: Sunset
    */
   ```

   Without a `Name:` line, the theme is named after the file.
3. Change the variables you want and delete the lines you don't change: anything you leave out keeps UniDash's
   default. A complete theme can be this short:

   ```css
   /* UniDash theme
    * Name: Sunset
    */
   :root {
     color-scheme: dark;
     --base: #1a0f14;
     --text: #fbe9e2;
     --accent: #ff7a59;
     --panel: #2a1820;
     --bg: linear-gradient(160deg, #3b1b2a, #1a0f14 70%);
     --card: rgb(42 24 32 / 0.78);
     --radius: 22px;
     --font: Georgia, serif;
   }
   .card > header h2 { letter-spacing: 0.12em; color: var(--accent); }
   ```

4. Import it in *Dashboard settings → Style → Import…* and look at it. To change it, edit the file and import it
   again.

Themes can be up to 100 KB.

## The variables

The template lists all of these with their defaults. The first group goes the furthest: most of the others are mixed
from them.

| Variable | What it colors |
|---|---|
| `color-scheme` | `dark` or `light`: the browser's own controls (scrollbars, date fields), and which of each pair of chart colors is used. Set it to match `--base` |
| `--base` | the page behind everything, and text on accent-colored buttons |
| `--text` | text; most borders and controls are mixed from it |
| `--accent` | buttons, links, focus rings, selected items, the first series of a chart |
| `--panel` | menus, dialogs and side panels |
| `--bg` | the page background: any CSS background, such as a color, gradients, or `url(…)` of an image |
| `--card` | cards. Keep some transparency so the blur shows what's behind |
| `--blur` | how much cards blur what's behind them, like `16px` (`0` for none) |
| `--card-line` | cards' border (default `--line`). With `--card` and `--card-line` `transparent` and `--blur: 0px`, widgets have no cards and stand on the page's background, as *Widgets on cards* turned off does |
| `--card-shadow` | cards' shadow: any CSS `box-shadow`, or `none` |
| `--shader` | a wallpaper: one of the shaders that come with UniDash (`aurora`, `waves`, `grain`, `silk`, `nebula`, `embers`, `fireflies`, `lava`, `caustics`, `topo`, `rain`, `synthwave`) drawn behind the page, moving. None by default. `--bg` shows until it starts, and where the browser can't draw it (no WebGL) |
| `--shader-a`, `--shader-b`, `--shader-accent` | the wallpaper's colors: its two (default `--panel` and `--base`) and its accent (default `--accent`). Any CSS colors |
| `--good`, `--warn`, `--bad` | values that are fine, high and critical: bars, gauges, badges, indicators, errors |
| `--weekend` | Saturdays and Sundays in calendars |
| `--radius` | cards and dialogs |
| `--radius-control` | buttons and fields |
| `--radius-pill` | badges, the menu button and other pills |
| `--radius-nav` | the menu drawer and its items |
| `--font` | all text |
| `--mono` | text boxes, code, logs and output boxes |

Mixed from those, and worth setting yourself only for finer control:

| Variable | |
|---|---|
| `--muted` | secondary text (60 % of `--text`) |
| `--line` | borders and gridlines (10 % of `--text`) |
| `--control`, `--control-hover` | buttons, and buttons under the pointer |
| `--field` | text fields, tracks of sliders and bars |
| `--raised` | the picked option of a segmented control, the map's buttons |
| `--accent-soft` | the background of selected items |
| `--on-accent` | text on accent-colored buttons (default `--base`) |
| `--scrim` | the shade behind dialogs |
| `--shadow` | the shadow of the menu drawer, side panels and dialogs |
| `--s1` … `--s8` | chart series, in this order. Each is `light-dark(for light themes, for dark themes)`, chosen to stay apart with color blindness |

Some elements have colors of their own, set the same way on the element, such as the log viewer's levels:

```css
.ui-logs { --lv-error: var(--bad); --lv-warn: var(--warn); --lv-info: var(--accent); --lv-debug: var(--muted); }
```

and the world map's land: `--land`, and with `highlight` the target in `--land-lit` and the rest grayed out in `--land-dim`:

```css
.ui-map { --land: rgb(255 255 255 / 0.09); --land-lit: rgb(255 255 255 / 0.2); --land-dim: rgb(255 255 255 / 0.03); }
```

and network maps' lines. Each kind of link (`cable`, `wifi`, `vpn`, `virtual`) has its own look, set by
`--<kind>-…` (`--wifi-curve`), with `--link-…` for every kind at once (a kind's own variable wins):

| Variable | | Default |
|---|---|---|
| `-shape` | how the line runs: `straight`, `curved`, `s` (leaving and reaching each node level, like a flow chart), `elbow` (right angles) or `rounded` (right angles with round corners). A network's own `lines` option wins | `curved` where `-curve` isn't `0`, else `straight` |
| `-curve` | how far the line bends, as a share of its length: upward for a line read left to right (`0` straight, negative the other way) | `0.2` for Wi-Fi, `0` for the rest |
| `-dash` | its dash pattern, as SVG's `stroke-dasharray` (`5 4`, `1 4` for dots), or `none` | `5 4` for VPN, `1 4` for virtual, `none` for the rest |
| `-march` | seconds for the dashes to move one pattern along the line; `0` keeps them still | `0.9` for Wi-Fi (once it's dashed), `0` for the rest |
| `-dots` | the radius of the dots that flow along busy links; `0` for none | `2.5` |
| `-dot-gap` | pixels of line for each dot, at the busiest link (quieter ones have fewer) | `60` |
| `-dot-speed` | pixels a second the dots run, at the busiest link (quieter ones go down to 40 % of it) | `60` |
| `-dot-color` | the dots' color | the line's |

Dashes stand still and dots stop for reduced motion, and dashes stop past 200 moving lines in sight. Besides those:
`--link-dot-max`, how many of the busiest links in sight get dots (`40`); `--link-guess`, how faint a guessed link is
(an opacity, `0.5`); and a glow around every line, `--link-glow` (its size, none by default), in the line's tone, else
the accent, or in `--link-glow-color`. Reports draw shapes, curves, dashes, guesses and the glow (not the moving dots). The
glow costs some speed on maps with hundreds of lines. Once `.ui-network` has a glow, each kind of link can have its
own, with the kind's class (`.k-cable`, `.k-wifi`, `.k-vpn`, `.k-virtual`):

```css
.ui-network { --link-glow: 3px; --link-guess: 0.4; --wifi-curve: 0.3; --wifi-dash: 6 3; --wifi-march: 1.5; --link-dots: 2; --link-dot-color: var(--accent); }
.ui-network .k-wifi { --link-glow-color: var(--accent); }
```

The grid's own variables, `--cols`, `--row` and `--gap`, belong to each dashboard's *Grid* settings, not to themes.

## How the look is put together

From the bottom up, each layer winning over the ones below it:

1. **UniDash's own look**, `src/web/theme.css` (the template) for the variables and `src/web/style.css` for everything else.
2. **The imported theme**, if the dashboard has one.
3. **The style settings** in *Dashboard settings*: the accent, *Widgets on cards*, card opacity, corners,
   blur, font, background, and the text and card colors. Each only applies once you set it, and is set on the page itself, so it wins over a
   theme's `:root` variables.
4. **Custom CSS**, in *Dashboard settings → Advanced*, for one dashboard's tweaks. Its rules win over the theme's.
   (Variables set in custom CSS on `:root` still lose to the style settings, like a theme's.)

So a theme sets the look, the style settings adjust it, and custom CSS has the last word on everything except the
style settings' variables.

The imported theme and custom CSS are switched off while *Server settings* (or *Organization settings*) or the
assistant's panel is open: whoever may edit a dashboard mustn't be able to restyle what an admin reads and presses
there. The style settings stay, so those keep the dashboard's colors.

## Tips

- **Light themes**: set `color-scheme: light`, a light `--base` and `--panel`, a dark `--text`, and a `--card` that's
  light with some transparency. Pick `--good`, `--warn` and `--bad` dark enough to read on white.
- **Fonts**: a theme can load a web font, then use it:

  ```css
  @import url(https://fonts.googleapis.com/css2?family=Space+Grotesk:wght@400;600&display=swap);
  :root { --font: "Space Grotesk", system-ui, sans-serif; }
  ```

  `@import` must come before everything else in the file but comments. The browser fetches the font, so it needs
  internet access.
- **Backgrounds**: `--bg` takes anything CSS's `background` does, including several gradients on top of each other
  and images by address. A theme's wallpaper is a built-in shader by name (`--shader`); a shader of your own GLSL,
  videos and uploaded images belong to the dashboard, not to themes: export leaves them out and uses the plain
  background color instead. A dashboard's own export keeps them.
- **Wallpapers** run on the graphics card at half resolution and 30 frames a second, draw one still frame for
  *reduced motion*, and pause in a hidden tab. On a small computer driving a big screen, a theme without one is
  lighter.
- **Styling more**: after the variables, a theme can style anything, like `.card` (widgets' cards), `.card > header
  h2` (their titles), `button.primary`, or a module's widget by its tag (`w-system`). The class names aren't
  promised to stay the same between versions, while the variables are; prefer variables where they do the job.
- **Checking a theme**: open `/static/ui.html` on your server to see every standard element at once. It doesn't load
  imported themes, but you can paste your `:root` block into your browser's developer tools there.
