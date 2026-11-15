# Organizations and limits

One UniDash server can be shared by teams, departments or customers that shouldn't see each other's things:
each gets an **organization** of its own. And every organization, and every user, can have **limits**: how many log
lines it takes in, how much it keeps, how hard it queries, how many dashboards and agents it has.

- [What an organization has](#what-an-organization-has)
- [Turning them on](#turning-them-on)
- [Members and roles](#members-and-roles)
- [Switching](#switching)
- [Programs and Grafana](#programs-and-grafana)
- [Limits](#limits)
- [In a cluster](#in-a-cluster)

## What an organization has

Each organization has its own dashboards (with their folders, versions and snapshots), playlists, library widgets,
groups, agents, server sources, tokens, recording rules, annotations, audit entries, and log lines. Nobody sees
another organization's: they aren't listed, and asking for one by name answers *not found*. The live data of its
agents and sources only reaches its own dashboards, and a `*/<module>` widget merges its own machines only.

Some things stay the server's, for its administrators: users and how they log in (passwords, single sign-on, a
logging-in proxy), signed-in devices, the server's rules and log store limits, history settings, backups, object
storage, audit settings, the cluster, and organizations themselves.

Names stay unique across the server: an agent, source, group or dashboard name used in one organization can't be
used in another. Making one with a name that's in use says *that name is taken*, without saying where.

The server's own log feeds come one per organization: each has its own `server/push` (logs pushed with its tokens),
`server/recorded` (its recording rules) and `server/audit` (what its users did). The server's own monitoring,
`server/unidash`, is organization 1's.

## Turning them on

Organizations are off until a server admin turns them on in *Server settings → Organizations*. While they're off
everything works as before there were any. Organization 1, *Main* (rename it there), is everything the server had,
so turning them on changes nothing until a second organization is made. *Add organization* makes one; *Edit* renames
it and sets its [limits](#limits); *Delete* deletes it with everything in it, after saying what goes. Organization 1
can't be deleted, and organizations can only be turned off again once it's the only one.

A deleted organization's number is never given again, so nothing of it can turn up in a new one.

## Members and roles

Users are the server's. Each user is a **member** of some organizations, with a role and permissions in each:

- **Administrator of the server** (*Server settings → Users*): everything, everywhere. They act as administrators in
  every organization, member or not, and switch to any.
- **Administrator of an organization**: in that organization, what an admin did before: its sources, agents, groups,
  tokens, recording rules, every dashboard, and its members. Their settings are *Organization settings* in the menu.
- **Members**: what their permissions there say: creating dashboards, which dashboards, modules and buttons, and
  their groups. Stars and the home dashboard are per organization too.

An organization's administrators manage its members under *Organization settings → Members*: *Add member* adds an
existing user (only the server's administrators make users), *Edit* sets their role and permissions, *Remove* takes
them out (their tokens there stop working; they stay a user). A user can be in no organization 1 at all: remove them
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
A server source's key acts in the source's organization.

A request may also name an organization:

- `X-Unidash-Org: 2`, its number;
- `X-Scope-OrgID`, Loki's tenant header, with its number or its name (`X-Scope-OrgID: Customers`).

For Grafana, add a Loki data source per organization: URL `https://dash.example.com`, basic auth with any user name
and a token of that organization as the password, and, if the token's user is in several, a custom HTTP header
`X-Scope-OrgID` with the organization's name. A request naming an organization its user isn't a member of, or
another than its token's, gets *403 not a member of that organization*.

## Limits

Each organization has limits (*Server settings → Organizations → Edit*), and each user (*Server settings → Users →
Limits*). Empty or 0 is no limit. Each is shown with what's used now; an organization's administrators see their own
under *Organization settings*. Limits work with organizations off too: organization 1's, and each user's.

| Limit | Organization | User | When it's reached |
|---|---|---|---|
| Log lines a second | ✓ | ✓ (their pushes) | Agents' and sources' lines wait, as for the feed limit under *Rules*; pushes get *429 Too Many Requests* |
| Log bytes a second | ✓ | ✓ (their pushes) | The same |
| Log streams | ✓ | | Lines with new label combinations are saved with their labels as fields; the feed says so |
| Stored log bytes | ✓ | | The oldest lines go first |
| Longest retention | ✓ | | Older lines are deleted, whatever the history settings say |
| Queries at once | ✓ | ✓ | *429* |
| Queries a minute | ✓ | ✓ | *429* |
| Longest query range | ✓ | ✓ | *400* |
| Dashboards | ✓ | ✓ (those they own) | *429* when making one |
| Users | ✓ | | *429* when adding a member (or, for organization 1, making a user) |
| Agents | ✓ | | *429* when adding one |
| Alert rules | ✓ | | *429* when saving a scheduler source with more: the rules of all its scheduler sources count |

The answer always says which limit was hit, like *over the organization's limit of 120 queries a minute*. Queries are
`/api/query` and its volume, patterns and fields, and Loki's `query`, `query_range` and `volume_range`; label lists
and live tails don't count.

## In a cluster

Every instance applies the same organizations (they're in the shared state), and a request passed on to another
instance keeps its organization (`X-Unidash-Org`, signed along with `X-Unidash-As`). Log streams carry their
organization to the ingesters that keep them, and into shared storage. Rate limits and running queries are counted
by each instance on its own, and an organization's streams and stored bytes are counted where they're kept, so in a
cluster they hold per instance rather than in total. See [Running several instances](cluster.md).
