# Plan: operations (phase 11)

Phase 11 of [logs-and-grafana.md](logs-and-grafana.md), items 79, 80, 88, 89 and 91–95: what Grafana's synthetic
monitoring, OnCall, Incident, SLO, k6, reporting and assistant do, and a module catalog with fleet roll-outs, in
UniDash, from a Raspberry Pi to a cluster. Started on 2026-11-16.

- [Decisions](#decisions)
- [Synthetic checks](#synthetic-checks)
- [Load tests](#load-tests)
- [SLOs](#slos)
- [On-call](#on-call)
- [Incidents](#incidents)
- [Reports](#reports)
- [Assistant](#assistant)
- [Module catalog](#module-catalog)
- [Fleet](#fleet)
- [Building it](#building-it)

## Decisions

Asked on 2026-11-16:

- **The assistant acts after you confirm**: it reads and queries freely; anything that changes something is a proposal
  the viewer approves, carried out with the viewer's own permissions.
- **Reports are drawn by UniDash itself**, with no browser: Go drawing for each ui element type, and each module
  declares what its widget shows. PDF and PNG; PNG text uses `golang.org/x/image` (the Go team's), the one new
  dependency of this phase.
- **Catalogs are git repositories for now.** Signed catalogs over HTTPS stay an open option: module signatures don't
  depend on git, so the transport can change later.
- **No SMS or phone channels** (item 90 is dropped). On-call notifies through the notify module's channels.

Decided without asking:

- **No external programs**: probes, load tests, PDF and PNG are UniDash's own code (`unidash probe`, `unidash load`),
  not curl, k6 or Chromium. git is the one program the catalog needs, on the server only.
- **On-call, incidents, SLOs and the assistant are part of the server**, since they need users, permissions and the
  rules engine; probes and load tests run as modules on agents.
- **Module signatures**: a publisher signs each module version (ed25519 over its files' hashes); machines trust chosen
  publisher keys in their root-owned policy.

## Synthetic checks

- **`unidash probe`** (the `probe` module in UniDash-Modules, on any agent or the server) runs checks on a schedule:
  - **HTTP**: method, headers, body, expected status and body match (text or regex), redirects, TLS verification,
    timing phases (DNS, connect, TLS, first byte, total).
  - **TCP** (connect, optional send/expect), **ping** (ICMP, unprivileged where the kernel allows, else a TCP or UDP
    fallback with a note), **DNS** (record type, expected answers, chosen resolver), **certificate expiry** (days
    left, chain checks).
  - **Multi-step HTTP**: steps in order, values taken from one answer (JSON path, regex, header) into the next.
- **Results are feeds** with history: `up`, `duration` and its phases, status code, days left, per check. So charts,
  alerts and SLOs use them like any feed. Failures carry their reason as text.
- **From several places**: the same checks on several agents give one feed each; a widget shows them side by side.

## Load tests

- **`unidash load`** (the `load` module) runs a scenario from chosen agents: virtual users and stages (ramp to N over
  a time, hold, ramp down), HTTP requests with checks, think time, values from answers into later requests, and
  thresholds (p95 under a time, errors under a share) that make the run pass or fail.
- **Results stream as feeds** while it runs (requests a second, errors, latency quantiles, users), and end with a
  summary; runs are started by a module action, from the widget or a rule, and stopped the same way.
- Limits under the module's settings keep a Pi from flattening itself: most users, longest run.

## SLOs

- **An SLO** is an objective (99.9 % over 30 days) on a *good* and a *total*: queries (LogQL, TraceQL metrics, a
  recording rule) or a feed's field with a condition (`up = 1`, `duration < 0.5`).
- UniDash makes the **recording rules** (good and total per 5 minutes), the **error budget** (left, spent, burn rate)
  and **multi-window burn-rate alerts** (1 h and 5 min at 14.4×, 6 h and 30 min at 6×, 3 days and 6 h at 1×, as the
  SRE workbook suggests), routed like other alerts (on-call included).
- An SLO page lists them with their budget; an SLO widget shows one; organizations each have their own.

## On-call

- **Schedules**: layers of rotations (people in order, a hand-over time, daily, weekly or every N days), restricted
  to hours or days, and overrides (someone covers a span). Who's on call now and next is shown, and a calendar of the
  coming weeks.
- **Escalation chains**: steps like "notify who's on call for *Platform*", "after 10 minutes, the team lead", "after
  30, everyone in *Ops*", repeating or not, until someone acknowledges.
- **Routing**: an alert route (the scheduler's routes) may send to an escalation chain instead of a notify source.
- **Acknowledge and resolve** from the notification: a signed link back to UniDash (works with every channel), and
  buttons where the channel has them (Telegram, ntfy actions, Slack/Discord interactions when set up). An
  acknowledged alert stops escalating; a resolved one closes.
- **People** are UniDash users with contact routes (which notify channel and address reaches them), set by
  themselves or an admin.

## Incidents

- **Opened** by hand, by a rule step (`"incident": {...}`), or from an alert; closed by hand.
- **A timeline** gathers the alerts that joined it, notes, annotations in its range, status changes (investigating,
  identified, monitoring, resolved), actions run, and who did each; severity and roles (commander, others).
- On-call: an incident may page an escalation chain; its people are shown.
- **A summary** (Markdown) at the end, for a postmortem; incidents are searchable, and annotate charts.

## Reports

- **What**: a dashboard (with its variables and range), on a schedule (daily, weekly, monthly, a time zone), as PDF
  and/or PNG, sent through notify (attachments where the channel takes them, else a link to a snapshot).
- **How**: the report takes the dashboard's data as a snapshot does (`takeSnapshot`), then draws each widget in Go:
  - query panels, text, stat, gauge, bar gauge, tables, charts (lines, areas, bars, stacked), pie, heatmap, state
    timeline, status history, histogram, sparklines, lists, maps — one Go drawer per ui element type;
  - **module widgets** declare in `module.json` what they show: `"report": [{"element": "chart", "fields": […],
    …}]`, the same element names and options as ui.js. A module without one shows its latest values as a table.
  - The seven module widgets drawn with plain HTML (docker, files, logs, loki, power, syslog, weather) move onto ui
    elements, and every module in UniDash-Modules gets a report layout.
- **Output**: PDF written by UniDash (vector, the Go fonts embedded as subsets, installed fonts for other scripts), PNG drawn with
  `golang.org/x/image` (text) onto Go's image packages; the dashboard's theme colors.
- *Report now* and a preview in the UI; reports are per organization.

## Assistant

- **Where**: a chat panel in the UI (any page) and a dashboard widget; settings under *Server settings → Assistant*:
  provider (Anthropic, or any OpenAI-compatible endpoint: OpenAI, Ollama, LM Studio, vLLM, OpenRouter), model, key,
  and which organizations and users may use it. Off until set up.
- **What it can do**: tools over UniDash's API with the viewer's permissions: list feeds, dashboards, rules, alerts
  and agents; run LogQL, TraceQL and history queries; read docs; explain a chart. **Proposals** for changes (create
  or edit a dashboard or rule, silence an alert, run a module's action, open an incident) are shown with what they'd
  do and run only when the viewer approves.
- **Limits**: tokens per request and per day per organization/user; tool results capped; every proposal carried out
  goes to the audit log.

## Module catalog

- **A catalog** is a git repository (URL and branch) of modules, one folder each with `module.json` and its files, and
  a `catalog.json` naming its publisher and public key. The server clones and pulls it (git on the server only).
- **Signatures**: each module version has `module.sig`: the publisher's ed25519 signature over the module's name,
  version and its files' sha256 hashes. Catalogs are trusted by publisher key, not by where they're fetched from.
- **Browse, search, install, update** under *Server settings → Modules*: installing puts the module on the server and
  makes it available to agents (fleet); root approval stays on each machine, unless its policy trusts the publisher.
- **Policy** (root-owned `/etc/unidash/policy.json`) gains `"trust": [{"publisher": "...", "key": "..."}]`: modules
  signed by those keys run without per-module approval.

## Fleet

- **Modules**: roll a module (version) out to chosen agents, a group or all, in stages (a few, then the rest), with
  pause and roll-back; each agent installs it only if its policy allows (approved hash or trusted publisher).
- **Agent versions**: the server keeps the agent binaries of the release bundle (amd64, arm64, arm) and offers them to
  agents; an agent updates itself only when its policy says `"updates": "server"`, checks the binary's hash against
  what the server signed over its pinned TLS connection, swaps it and restarts (systemd), and rolls back if the new
  one doesn't connect.
- A fleet page shows agents with their versions, modules and roll-outs in progress.

## Building it

1. **Probes and load tests**: `unidash probe`, `unidash load`, the probe and load modules and widgets. *Built
   (2026-11-16)*: [docs/checks.md](../checks.md); history keeps each check (and load scenario) apart, secrets never
   show in errors.
2. **SLOs and incidents**: the SLO engine, recording rules and burn-rate alerts, the incident timeline, their pages
   and widgets. *Built (2026-11-16)*: [docs/slo.md](../slo.md) and [docs/incidents.md](../incidents.md); SLOs fill in
   their past at once, incidents have a table of their own, both widgets go into snapshots, and the scheduler's editor
   and Alerts widget open incidents.
3. **On-call**: schedules, escalation chains, routing, acknowledge links and buttons. *Built (2026-11-16)*:
   [docs/oncall.md](../oncall.md); no SMS or phone; people leaving are taken out of rotations and chains.
4. **Reports**: the Go renderer, PDF and PNG, module report layouts, the seven widgets on ui elements, schedules.
   *Built (2026-11-16)*: [docs/reports.md](../reports.md); every module has a report layout, notify attaches files
   (email, Telegram, Discord, ntfy, Slack with a bot token), installed fonts fill in the scripts the Go fonts lack,
   Hebrew and Arabic are shaped and ordered right to left, and PDFs open in pdfinfo, pdftotext and Ghostscript.
5. **Assistant**: providers, tools, proposals, the chat panel and widget. *Built (2026-11-16)*:
   [docs/assistant.md](../assistant.md); conversations are kept in the database, so a restart or another instance
   carries on. Tested with stand-in models only, as the user decided.
6. **Catalog and fleet**: git catalogs, signatures, policy trust, roll-outs, agent self-updates. *Built
   (2026-11-16)*: [docs/catalog.md](../catalog.md); agents install the fleet's modules in their state folder, a root
   updater (install.sh) swaps the binary for agents that run unprivileged, agents keep their previous binary for a
   roll-back, any failure pauses a roll-out, installs load without restarting the server, a cluster's instances all
   install what one installs and serve each other's files, and the server serves agent-only modules' widgets.
7. **Real programs**: probes and load tests against real servers, reports opened by PDF readers, the assistant with
   a local model, a catalog from a real git repository, an agent updating itself. *Done (2026-11-16)*:
   `UNIDASH_TEST_OPS=1` (test/ops_real_test.go) runs all of it but the local model (left out by the user's choice) and
   the root updater under systemd (no systemd here); agents updating themselves by re-executing are covered, a
   crashing new version included.
