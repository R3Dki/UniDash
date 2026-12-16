# Organizations and limits

One UniDash server can be shared by teams, departments or customers that shouldn't see each other's things:
each gets an **organization** of its own. And every organization, and every user, can have **limits**: how many log
lines it takes in, how much it keeps, how hard it queries, how many dashboards and agents it has.

- [What an organization has](#what-an-organization-has)
- [Turning them on](#turning-them-on)
- [Members and roles](#members-and-roles)
- [Switching](#switching)
- [Programs and Grafana](#programs-and-grafana)
- [History and deleting log lines](#history-and-deleting-log-lines)
- [Limits](#limits)
- [In a cluster](#in-a-cluster)

## What an organization has

Each organization has its own dashboards (with their folders, versions and snapshots), playlists, library widgets,
groups, agents, server sources, tokens, recording rules, [SLOs](slo.md), [incidents](incidents.md), annotations, audit entries, log lines, and, if it wants,
[history settings](#history-and-deleting-log-lines). Nobody sees
another organization's: they aren't listed, and asking for one by name answers *not found*. The live data of its
agents and sources only reaches its own dashboards, and a `*/<module>` widget merges its own machines only.

Some things stay the server's, for its administrators: users and how they log in (passwords, single sign-on, a
logging-in proxy), signed-in devices, the server's rules and log store limits, the server's history settings,
backups, object storage, audit settings, the cluster, and organizations themselves.

Server sources run on the server, as its own user, with the settings an organization's administrator picks. So an
organization other than 1 may only have sources of the modules a server admin allowed under *Server settings →
Organizations → Modules organizations may use for server sources* (none at first). A source of another module there
doesn't run: its widget and status say why, and turning the module on starts it. Organization 1's administrators
who aren't the server's may set up and change only those modules' sources too. Allow only modules that can't read
the server's files or reach what they shouldn't ([Security](security.md#9-organizations-and-limits-built)).

Names stay unique across the server: an agent, source, group or dashboard name used in one organization can't be
used in another. Making one with a name that's in use says *that name is taken*, without saying where.

The server's own log feeds come one per organization: each has its own `server/push` (logs pushed with its tokens),
`server/recorded` (its recording rules) and `server/audit` (what its users did). The server's own monitoring,
`server/unidash`, is organization 1's.

## Turning them on

Organizations are off until a server admin turns them on in *Server settings → Organizations*. While they're off
everything works as before there were any. Organization 1, *Main* (rename it there), is everything the server had,
so turning them on changes nothing until a second organization is made. *Add organization* makes one; *Edit* renames
it, sets its [limits](#limits) and whether its administrators or all its members must use
[two-factor login](security.md#14-two-factor-login-built) (`require2fa`: `"admins"` or `"all"`, in orgs files too;
a user must when any organization they're in says so); *Delete* deletes it with everything in it, after saying what goes. Organization 1
can't be deleted, and organizations can only be turned off again once it's the only one.

A deleted organization's number is never given again, also after restoring an older backup, so nothing of it can
turn up in a new one. The history of a deleted agent or server source (or of one whose organization was deleted)
stays until its retention is up, but belongs to no organization: nobody sees it. The server remembers which
organization it was deleted from. Made again under the same name in that organization (as when an agent is deleted
and added again for a new token), it has its history back. Made again in another organization, it shows nothing from
before: not in charts, the history API or LogQL over history, and the messages its feed kept are dropped. Its log
lines stay the old organization's, as they always were.

## Members and roles

Users are the server's. Each user is a **member** of some organizations, with a role and permissions in each:

- **Administrator of the server** (*Server settings → Users*): everything, everywhere. They act as administrators in
  every organization, member or not, and switch to any. An organization's members list shows them only where
  they're members, and only a server admin can make a token, a source's *Runs as* or a report's owner one of them.
- **Administrator of an organization**: in that organization, what an admin did before: its sources, agents, groups,
  tokens, recording rules, every dashboard, its history settings, its log lines, and its members. Their settings are
  *Organization settings* in the menu.
- **Members**: what their permissions there say: creating dashboards, which dashboards, modules and buttons, and
  their groups. Stars and the home dashboard are per organization too.

An organization's administrators manage its members under *Organization settings → Members*: *Invite* invites a
user by name (an email address, for accounts single sign-on names by email), with the role and permissions they'll
have; *Edit* sets a member's role and permissions, *Remove* takes them out (their tokens there stop working; they
stay a user). An invited user becomes a member only once they accept: a bar says so after they log in, and *Your
account* lists their invitations to accept or decline. The answer to inviting is the same whether or not the name
exists (an invitation for a name nobody has yet waits for a user of that name), and *Invited* lists the open ones,
to take back. Invitations last 30 days; the users limit is checked when one is accepted. The server's
administrators make users, and can also *Add member* directly. A user can be in no organization 1 at all: remove them
from its members. A user in no organization at all can log in but sees nothing.

A user's permissions in organization 1 are also what *Server settings → Users* edits, as before organizations.
Single sign-on and a logging-in proxy that send groups put the user in each group's organization, with only the
group's permissions until an administrator gives them more.

## Switching

Someone in more than one organization gets an *Organization* picker at the top of the menu. Picking one opens its
dashboards; the browser remembers it (the `org` cookie), and so does the server, for the next device they log in on.
The account at the bottom of the menu shows the organization and the role in it.

## Programs and Grafana

A token belongs to the organization it was made in (*Settings → Tokens*), and acts there only, as its user is there.
A server source's key acts in the source's organization. Both are for members of it: a server admin who isn't a
member acts there through a token or source as the organization's administrator, not as the server's.

A request may also name an organization:

- `X-Unidash-Org: 2`, its number;
- `X-Scope-OrgID`, Loki's tenant header, with its number or its name (`X-Scope-OrgID: Customers`).

For Grafana, add a Loki data source per organization: URL `https://dash.example.com`, basic auth with any user name
and a token of that organization as the password, and, if the token's user is in several, a custom HTTP header
`X-Scope-OrgID` with the organization's name. A request naming an organization its user isn't a member of, or
another than its token's, gets *403 not a member of that organization*.

## History and deleting log lines

How long history and log lines are kept, and how history is compressed as it ages, is the server's (*Server
settings → History*, see the [README](../README.md#history-and-backups)) until an organization has settings of its
own. Its administrators give it some under *Organization settings → History* by ticking *Settings of its own*; its
feeds follow them from then on, and the rest the server's. Unticking goes back to the server's. The server's
administrators find the server's settings under *Server settings → History*, and below them the own settings of the
organization they're switched into. An exception for a module covers the organization's feeds of that module; one for a feed must name one of its own
feeds (a [provisioning file](provisioning.md#organizations)'s others are left out). Its label rules (*Keep log lines by label*) only ever match its own streams, and an organization with settings of its
own doesn't get the server's. The same goes for how long its [spans and profiles](traces.md#storage-and-retention) are kept; settings
saved before UniDash kept them, or a provisioning file that leaves those times out, take the server's. The longest
retention among its [limits](#limits) still caps how long its log lines, spans and profiles are kept.

An organization's administrators can also delete its log lines, for a secret logged by mistake (`POST
/api/query/delete`, see the [README](../README.md)): only its own, the lines pushed with its tokens included. The
server's administrators delete in every organization. The audit entry says whose: *Deleted log lines in
organization Customers*, or *in every organization*.

## Limits

Each organization has limits (*Server settings → Organizations → Edit*), and each user (*Server settings → Users →
Limits*). Empty or 0 is no limit. Each is shown with what's used now; an organization's administrators see their own
under *Organization settings*. Limits work with organizations off too: organization 1's, and each user's.

| Limit | Organization | User | When it's reached |
|---|---|---|---|
| Log lines a second | ✓ | ✓ (their pushes) | Agents' and sources' lines wait, as for the feed limit under *Rules*; pushes get *429 Too Many Requests* |
| Log bytes a second | ✓ | ✓ (their pushes) | The same; a pushed line counts all it's stored as: its text, labels and fields |
| Spans a second | ✓ | ✓ (their pushes) | The same, for [spans](traces.md) |
| Profile bytes a second | ✓ | ✓ (their pushes) | The same, for profiles' bytes as they came |
| Log streams | ✓ | | Lines with new label combinations are saved with their labels as fields; the feed says so |
| Stored log bytes | ✓ | | The oldest lines go first; spans and profiles count, and go too |
| Longest retention | ✓ | | Older lines, spans and profiles are deleted, whatever the history settings say |
| Queries at once | ✓ | ✓ | *429* |
| Queries a minute | ✓ | ✓ | *429* |
| Longest query range | ✓ | ✓ | *400* |
| Dashboards | ✓ | ✓ (those they own) | *429* when making one |
| Users | ✓ | | *429* when adding a member (or, for organization 1, making a user) |
| Agents | ✓ | | *429* when adding one |
| Alert rules | ✓ | | *429* when saving a scheduler source or an [SLO](slo.md) with more: the rules of all its scheduler sources count, and 3 for each SLO with burn-rate alerts |
| Assistant tokens a day | ✓ | ✓ | The [assistant](assistant.md#limits) stops and says so; it takes the place of *Server settings → Assistant*'s daily limit |

The answer always says which limit was hit, like *over the organization's limit of 120 queries a minute*. Queries are
`/api/query` and its volume, patterns and fields, and Loki's `query`, `query_range` and `volume_range`; trace searches,
TraceQL metrics and the service graph (`/api/spans/…`, Tempo's `/api/search` and `/api/metrics/…`, its streaming
ones); and profile merges, series and diffs (`/api/profiles/merge`, `series`, `diff`, and Pyroscope's
`SelectMergeStacktraces`, `SelectMergeProfile`, `SelectMergeSpanProfile`, `SelectSeries` and `Diff`). Label lists,
trace lookups and live tails don't count.

## In a cluster

Every instance applies the same organizations (they're in the shared state), and a request passed on to another
instance keeps its organization (`X-Unidash-Org`, signed along with `X-Unidash-As`). Log streams carry their
organization to the ingesters that keep them, and into shared storage.

Limits hold for the cluster as a whole, with these differences:

- **Lines, bytes and queries.** Each instance counts what comes to it and passes its counts on in the gossip it
  sends every second, and adds the other live instances' latest counts to its own before it checks a limit. So a
  limit can be overshot by about a second's worth. Each instance may always take an equal part of a lines or bytes
  limit (the limit divided by the live instances), so one busy instance can't hold the others up. A query passed on
  to another instance counts where it runs.
- **Usage** shows the cluster's numbers. With local log storage, each ingester's streams and stored bytes are added
  up and divided by the copies of each stream, as each line is kept that many times: that's exact while every stream
  has all its copies, and a little off for a while after an ingester joins or is lost for good. With shared storage,
  they're what the index in PostgreSQL holds.
- **Longest retention and stored bytes.** With local storage, each ingester applies them to what it keeps, holding
  its part of the stored bytes: what it has, cut back as far as the cluster's total is over. With shared storage,
  the holder of the *compact* lease applies them to the chunks in the bucket.
- **Log streams** count the whole cluster's, as last counted (at most about 5 seconds ago), so lines coming in on
  several instances at once can make a few more new streams than the limit for those seconds. Near the limit, each
  instance checks the cluster's list of streams, so lines of streams that already exist keep their labels when their
  agent moves to another instance.

Each instance compacts the history it keeps as each feed's organization's settings say, and with shared storage the
one holding the lease does, and lines in shared storage are kept as their organization's settings say. A delete by
an organization's administrator reaches its lines on every ingester, and in shared storage. See
[Running several instances](cluster.md).
