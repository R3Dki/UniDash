# Plan: making modules

How module authors write, try and test modules, refined on 2026-11-17 before more modules are written.

- [Decisions](#decisions)
- [One layout for screen and report](#one-layout-for-screen-and-report)
- [module.json versions](#modulejson-versions)
- [unidash module new](#unidash-module-new)
- [unidash module check](#unidash-module-check)
- [unidash module test](#unidash-module-test)
- [unidash module dev](#unidash-module-dev)
- [Docs and the modules repository](#docs-and-the-modules-repository)
- [Building it](#building-it)

## Decisions

Asked on 2026-11-17:

- **One layout for both**: the browser draws a module's widget from the same JSON layout reports use, so most
  modules need no JavaScript. `widget.js` stays for interactive widgets (the scheduler's editor, say).
- **The dev loop runs its own throwaway instance**: `unidash module dev ./folder` never touches the real server or
  its root approval.
- **Tests split by kind**: unit tests next to the code in `src/`, real-program tests in `test/` driving the built
  binary.

Decided without asking: `module.json` gets an `"api"` version; `unidash module new`, `check` and `test` join `dev`.

## One layout for screen and report

- **The format** is today's report layout (docs/modules.md, *Report layouts*): `"report"` becomes `"layout"` (the old
  name still read), at module level or per widget kind. Element names and options are ui.js's.
- **The browser** draws it with ui.js elements, live: the latest message refreshes values; history-backed elements
  (`chart`, `sparkline`, `statusHistory`, `histogram`) follow the dashboard's range; tables and lists of kept messages
  update as they come.
- **Buttons**: a `button` element runs one of the module's actions (`{"element": "button", "label", "action",
  "args", "confirm"}`, args may take `{path}` values), shown only to viewers who may press it; reports leave buttons
  out. `select` and `input` elements may feed an action's args.
- **The same meaning everywhere**: paths, formats, `map`, `tones`, `when`, `rows`, `unique`, history ranges — one
  definition, two renderers (Go for reports, JavaScript for screens). A shared conformance suite (layout + data →
  the expected element tree, as JSON fixtures) runs in Go tests and in node, so the two never drift.
- **widget.js** may still exist; it can draw parts declaratively with `ui.layout(spec, data)`. A module with both uses
  widget.js on screen and the layout for reports.

## module.json versions

- `"api": 1` marks this format. A module without it is read as before (api 0); `check` says to add it.
- Later formats raise the number; UniDash keeps reading the older ones it knows and refuses newer ones with a clear
  "this module needs UniDash version X" message.

## unidash module new

`unidash module new NAME [-kind data|log|action|source] [-dir PATH]` writes a working module: `module.json` (api 1,
a setting, a history table, a layout), `run` (a small shell script that prints a message every few seconds, or log
lines, or answers an action), `README.md`, and a `test.json` with one case. It passes `check` and `test` as written.

## unidash module check

`unidash module check DIR` checks a module without running it, the same checks the server makes when it loads one,
plus an author's: `module.json` against the schema (unknown keys, types, limits), settings/actions/widgets, history
tables and keys, logs/traces/profiles declarations, layout elements and options (known names, paths that point at
declared fields where it can tell), `run` present and executable, files referenced present, `widget.js` only when a
widget needs it, the signature when `module.sig` is there. Errors and warnings with the file and key; exit status for
scripts.

## unidash module test

`unidash module test DIR [-settings k=v,...] [-for 10s] [-action NAME -args k=v]` runs the module as the server would
(environment, `SETTING_*`, `ARG_*`, role), collects what it prints, and checks it against its own `module.json`:
messages parse, fields fit the history tables, log lines/spans/profiles are well formed, actions answer. It renders the
layout to `preview.png` with the report renderer, so authors see the widget. `test.json` holds cases (settings, an
action, expected fields or values); every case runs, and the exit status tells CI.

## unidash module dev

`unidash module dev DIR [-port N] [-settings k=v,...]` starts a throwaway UniDash: a temporary data folder, a free port,
approval off for this instance only, the module loaded from DIR, a dashboard with its widgets, and a one-time login
link printed in the terminal. When a file in DIR changes, the module is reloaded and the open page refreshes. Ctrl-C
removes everything.

## Docs and the modules repository

- **docs/modules.md** becomes a guide (a first module with `new`, `dev`, `test`) followed by the reference (module.json,
  layouts, messages, history, logs, traces, profiles, actions, installing and publishing).
- **UniDash-Modules** is left as it is: the user will rewrite every module with these tools (2026-11-17), so none are
  converted here. They may still be used to test the server.

## Building it

1. **Screen renderer and conformance suite**: the browser's layout renderer, buttons and inputs, live updates, the
   shared fixtures in Go and node.
2. **check and test**: schema checks shared with the server's loader, `api` versions, running modules, test.json,
   preview.png.
3. **new and dev**: the scaffold and the throwaway instance with reload.
4. **Docs**: docs/modules.md rewritten as guide and reference (the modules themselves are the user's to rewrite).
