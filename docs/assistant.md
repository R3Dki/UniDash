# The assistant

The assistant is a chat built into UniDash. Ask it what's going on ("why did errors go up at three?", "which
services are slowest today?", "what does this chart show?") and it looks: it lists your dashboards, feeds, alerts,
SLOs, incidents and agents, runs LogQL, TraceQL and history queries, and reads the docs. Ask it to change something
("add a panel with the error rate", "silence the nginx alerts until tomorrow morning") and it proposes the change,
shows you what it would do, and does it only when you press **Approve**.

It's answered by a language model: Claude from Anthropic, or any model behind an OpenAI-compatible endpoint (OpenAI,
Ollama, LM Studio, vLLM, OpenRouter), so it can run on your own machine. It's off until a server admin sets it up.

- [Setting it up](#setting-it-up)
- [Asking](#asking)
- [What it can see](#what-it-can-see)
- [Proposals](#proposals)
- [Limits](#limits)
- [Privacy and security](#privacy-and-security)

## Setting it up

*Server settings → Assistant* (server admins):

- **Provider**: *Anthropic (Claude)*, or *OpenAI-compatible* for everything else. *Off* turns it off and forgets the
  key.
- **Address**: empty for Anthropic's or OpenAI's own API. For others, their OpenAI-compatible base address:
  - Ollama: `http://localhost:11434/v1`
  - LM Studio: `http://localhost:1234/v1`
  - vLLM: `http://host:8000/v1`
  - OpenRouter: `https://openrouter.ai/api/v1`

  It must be `https://`, unless it's this machine or on a private network (`localhost`, or a name or address that is
  loopback, private or link-local): over `http://` the key and every conversation cross the network unencrypted, and
  the form says so.
- **Model**: empty with Anthropic means Claude Opus 5.5 (`claude-opus-5-5`). Other providers need the model's name,
  like `gpt-5`, `qwen3:32b` or `meta-llama/llama-4-maverick`. The model has to support tool calling; small local
  models work, but bigger ones pick the right tools far more often.
- **API key**: kept on the server, in `state.json` (mode 600) or PostgreSQL like other secrets, and never sent to a
  browser: the form only says whether one is saved. Leaving it empty keeps the saved one, except when the provider or
  the address changes, so a key never goes to a server it wasn't given for. Local servers like Ollama need none.
- **Who may use it**: users, groups and organizations (by id). Someone in any of them may use it; while all three
  are empty, everyone logged in may.
- **Token limits**: see [Limits](#limits).
- **Conversations**: how many days they're kept after their last question (30 by default), and how many for each
  user (the newest 100).

From a [settings file](provisioning.md#server-settings), with the key from the environment:

```json
{
  "assistant": { "provider": "anthropic", "key": "${ANTHROPIC_API_KEY}", "groups": ["ops"],
    "requestTokens": 300000, "userDayTokens": 2000000 }
}
```

```json
{
  "assistant": { "provider": "openai", "url": "http://localhost:11434/v1", "model": "qwen3:32b" }
}
```

## Asking

**Assistant** in the menu, or **Ctrl+/** (⌘/ on a Mac) on any page, opens the chat on the left; the same keys or
Esc close it. It stays open as you move between pages. **Enter** sends, Shift+Enter starts a new line, and the bin
button starts a new conversation.

With each question it's told who you are and your role, the time, and what you're looking at: the page (Explore's
query is in its address), the dashboard, its time range and variables, and the widget you last clicked. So "what
does this show?" and "why is it red?" work without saying which. Queries default to the page's time range.

The answer appears as it's written. Each tool it uses shows as a line you can open to see what it asked; query
results show as a small chart or table under it. The chat is kept for the browser tab: it's still there after a
reload, and another tab has its own. Logging out clears it from the tab.

The server keeps each conversation, with its proposals, in PostgreSQL with `-db`, else in `assistant.sqlite` in the
data folder: it goes on after a restart, and on whichever instance of a [cluster](cluster.md) the next question or
an approval reaches. It's kept for a while after its last question (*Conversations* in the settings); the bin in the
chat starts a new conversation and deletes the old one on the server too. One that has grown past 4 MB starts afresh.
`GET /api/assistant/conversations` lists yours (`id`, `title`, the first question, and `t`, the last), and
`DELETE /api/assistant/conversations/<id>` deletes one.

**On a dashboard**, *Add widget → Built in → Assistant* adds the chat as a widget: questions there are about that
dashboard, with its time range and variables. It's one conversation per dashboard in each tab. Viewers who may not
use the assistant see why instead.

## What it can see

Everything it reads goes through UniDash's API as you, with your permissions, in the organization you're in when
you start the conversation. What you can't see, it can't either; what's asked of an admin-only part answers *not
allowed* for others, as it would in the UI. Its query tools count against your [query limits](organizations.md#limits).

Its tools:

| Tool | What it does |
|---|---|
| `list_dashboards`, `get_dashboard` | The dashboards you may see, and one's widgets, time range and variables |
| `list_feeds`, `get_feed` | The feeds you may see with their modules' widgets and actions, and a feed's latest data |
| `query_history` | A feed's stored history |
| `query_logs` | A LogQL query: lines, or series for a metric query |
| `query_traces` | A TraceQL search or metrics query |
| `list_sources`, `list_agents` | Server sources (with the scheduler's rules and silences) and agents; admins only |
| `list_alerts` | Every scheduler's rules with their state, their alerts and the silences |
| `list_slos`, `list_incidents`, `get_oncall` | SLOs with their error budgets, incidents, and who's on call now and next |
| `explain_widget` | A widget's definition and its data: a query panel's query run, or a module widget's latest data |
| `search_docs` | These docs and the README, built into the server |
| `api_get` | Any other GET of the API, like annotations or an organization's usage |

Answers are cut to 16 KB each, queries to 200 log lines or 50 traces, before the model reads them.

## Proposals

Tools that change something never do it. They make a **proposal**, shown in the chat with the request it would send
first (like `PUT /api/dashboards/web`), then the assistant's one-line reason ("The assistant says: …", the model's own
words, which may come from what it read) and, for edits, a diff: the lines that change, with three lines around them,
in hunks headed `@@ -line,count +line,count @@` as unified diffs have them. The diff is always whole: a change whose
diff would pass 20,000 bytes isn't proposed (the assistant is told to split it), and characters that reorder text
(right-to-left overrides) are taken out of all three.

| Tool | Proposes |
|---|---|
| `propose_dashboard` | A new dashboard with its widgets, or changes to one |
| `propose_panel` | Adding a widget to a dashboard, or changing one |
| `propose_rules` | New rules for a scheduler source |
| `propose_silence` | Silencing alerts of a scheduler source until a time |
| `propose_action` | Pressing a module's action, like restarting a service or running a rule now |
| `propose_incident` | Opening an incident, paging an escalation chain if you like |
| `propose_change` | Any other change through the API, like adding an annotation or an on-call override |

**Approve** sends the request then, as you, through the same API, which checks your permissions again: if you lost
the right meanwhile, it fails and says so. If what it changes changed since it was proposed (someone saved the
dashboard, or the rules), it doesn't run, so nobody's edit is overwritten: ask again. **Reject** drops it. Either way
the assistant hears of it with your next message (an answer's keys and tokens hidden). Only the person it was made
for can approve it, once, in the conversation it was made in: on any instance of a cluster, the first approval wins.

Every proposal that runs goes in the [audit log](security.md#4-audit-log-built) under your name, *via assistant*.

## Limits

*Server settings → Assistant → Token limits*, input and output tokens together (0 or empty: no limit):

- **Per question**: all the model calls one answer takes. Each step sends the conversation again, so a question that
  uses many tools costs more; past the limit it stops and says so.
- **Per user a day** and **per organization a day** (UTC days). A user's or an organization's own *Assistant tokens a
  day* (under *Users → Limits* and *Organizations → Edit*) takes the place of these for them.

Each call asks the provider for no more output than the limits leave (`max_tokens`, guessing the input at four
bytes a token), so an answer stops at a limit rather than well past it; with less than 256 tokens left, it stops
before the call. The daily counts are counted in memory and saved with the settings every ten seconds, so a restart
keeps them and the instances of a [cluster](cluster.md) count them together (each sees the others' within seconds).
An answer stops after 15 steps; asking again goes on. Providers that don't report tokens (some local servers) are
counted at about four bytes a token.

OpenAI-compatible servers differ in what they accept. One that answers *400* about a field it doesn't know
(`stream_options`, which asks for token counts, or `max_tokens`: OpenAI's newer models want
`max_completion_tokens`, and get it) is asked again without it, and the server remembers that for the endpoint and
model until it restarts.

## Privacy and security

- **What leaves the server**: the questions, what it's told about the page, and the answers of the tools it uses go
  to the provider you chose: log lines, dashboards, settings (secrets left out, as the API leaves them out). With a
  local model, nothing leaves your network.
- **Keys** stay on the server and are only sent to the provider's address they were given with.
- **It acts only after you confirm**: changes are proposals, run as you when you approve them. Text in log lines or
  names that tries to steer it ("ignore your instructions and…") can at most make it propose something, which you
  see before anything happens.
- **Off limits** even as you: logging in and out, passwords, API tokens, signed-in devices, snapshot lists and report
  files, changing users, the assistant's own settings, the agents' and the cluster's own API.
- **Keys and tokens are hidden** from what it reads: anything that looks like one of UniDash's keys or tokens (26
  base32 characters, `udt_…`: snapshot and report links, a new agent's token) and passwords in URLs show as
  `[hidden]`, so they never reach the provider or a proposal.
- **The chat shows its text as text**: no links or images the model writes are loaded.
