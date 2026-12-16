# Module catalogs and the fleet

A **catalog** is a git repository of modules that UniDash fetches and lists, so you can install a module on the server
with a click and **roll it out** to agents, a few first and then the rest. Each module version is **signed** by its
publisher, and each machine decides for itself, in its root-owned local policy, which publishers it trusts. Agents can
also **update themselves** to the version the server has, when their policy allows it.

- [Catalogs](#catalogs)
- [Publishing a catalog](#publishing-a-catalog)
- [Signatures](#signatures)
- [Trusting publishers](#trusting-publishers)
- [The fleet page](#the-fleet-page)
- [Rolling out a module](#rolling-out-a-module)
- [Uninstalling a module](#uninstalling-a-module)
- [Agent updates](#agent-updates)
- [In a cluster](#in-a-cluster)
- [Provisioning](#provisioning)
- [The API](#the-api)

## Catalogs

*Server settings → Modules* lists the catalogs: a name, a git URL (`https://`, `ssh://`, `git://`, `file://` or
`user@host:path`), a branch (empty: the repository's default) and, optionally, the **publisher key** to pin. The server
fetches each one when it's added, every hour, and on *Pull now*, into `data/catalogs/<name>`: a shallow copy of the
branch's last commit, nothing else. It runs the `git` program for that, on the server only; without git the section
says so, and nothing is fetched. A private repository needs its credentials set up for the server's user, as for any
`git fetch` (an SSH key, or a credential helper).

Each module shows its name, version, description and:

- **Signature**: *valid* (signed with the pinned key, or the key the catalog's own `catalog.json` names), *unsigned*,
  *wrong key* (signed, but with another key) or *invalid* (its files changed since it was signed). Without a pinned
  key, *valid* only means the module matches the repository's own say-so: pin the key you got from the publisher.
- **Trusted here**: this server's local policy trusts the key it's signed with.
- **Installed**: the version on this server, and whether the catalog has a newer one (versions compare as dotted
  numbers: 1.10 is newer than 1.9).
- **Won't run on this server**, with why, for modules that run on the server and that its policy would block.

A module whose signature doesn't hold, *invalid* or the *wrong key*, isn't installed: its button says *Install
anyway…*, which asks again and is recorded in the audit log as installed anyway, for when you know why (a module you
changed yourself, a publisher who changed keys). An *unsigned* module installs as before, after a confirmation that
says nobody vouches for its files, and stays marked *unsigned*.

*Install* (or *Update*) copies the module into `data/installed/<module>` on the server and loads it there while the
server keeps running: its history table and log streams are set up, and its sources restart on the new version, one
by one; nothing else stops. Only if that can't be done safely (its history table can't change while the server runs)
does the server restart instead, and the page says why. Installing doesn't make it run anywhere by itself: the server
runs it only if its local policy allows it (below), and agents get it only through a
[roll-out](#rolling-out-a-module), checked against their own policy.

A module that only runs on agents isn't run on the server, but the server serves its `widget.js` and report layouts,
so its widgets show. An installed copy that the server's local policy doesn't let run gets neither: nobody on that
machine approved its code, so browsers don't get it either.

An installed copy takes the place of one root installed in `/usr/local/lib/unidash/modules` only if the machine's policy
lets it run; otherwise root's copy keeps running, and the log says why. Removing a catalog keeps the modules installed
from it.

## Publishing a catalog

A catalog is a repository with a `catalog.json` at its top and a folder per module:

```json
{
  "publisher": "Tony",
  "key": "amuDr1pmv9mO…= (the public key, from unidash catalog keygen)",
  "modules": "modules"
}
```

`modules` is the folder holding the module folders (the UniDash-Modules repository keeps them in `modules/`); leave it
out when they're at the top. Folder names are the modules' ids, as always.

To publish, once:

```bash
unidash catalog keygen -out ~/unidash-publisher.key
```

It writes the **private key** (keep it secret, back it up, and never commit it; anyone with it can sign modules as
you) and prints the **public key**: put that in `catalog.json`, and give it to the people who'll trust you. Then, after
each change, bump the module's `version` and sign:

```bash
unidash catalog sign -key ~/unidash-publisher.key .
git add -A && git commit -m "probe 1.3" && git push
```

`sign` takes a catalog folder (every module in it; the key must be the one `catalog.json` names) or module folders
(then `-publisher NAME` names you). It writes `module.sig` into each module. Sign a clean checkout: files git doesn't
have, like `__pycache__`, would be signed too, and their absence from the catalog's copy then shows as *invalid*. Only
UniDash itself is needed to sign, no other tools.

## Signatures

`module.sig` is JSON: `{"publisher": "...", "key": "<base64 ed25519 public key>", "sig": "<base64 signature>"}`. The
signature is ed25519 over this text:

```
unidash module signature v1
name <module id: its folder name>
version <version from module.json>
<sha256 of the file>  <its path, with />
...
```

with one line for every file in the module but `module.sig`, sorted by path. Folders, symlinks and devices can't be
signed (a module with a symlink can't be signed at all). Renaming the folder, changing the version, or adding,
removing or changing a file breaks the signature. Nothing in it depends on git, so a catalog can later come from
anywhere else (an HTTPS address, a USB stick) with the same signatures.

## Trusting publishers

The local policy, `/etc/unidash/policy.json`, belongs to root on each machine. Besides root's approvals of single
modules, it can trust publishers' keys:

```bash
sudo unidash policy trust -publisher Tony amuDr1pmv9mO…=
sudo unidash policy untrust amuDr1pmv9mO…=
```

```json
{
  "enforce": true,
  "modules": { "system": { "version": "1.1.0", "capabilities": ["read"], "sha256": "…" } },
  "trust": [{ "publisher": "Tony", "key": "amuDr1pmv9mO…=" },
            { "publisher": "UniDash", "key": "RiPxr/y1ucWi…=", "releases": true }],
  "updates": "signed"
}
```

`-releases` (`"releases": true`) trusts a key for [agent versions](#agent-updates) instead of modules; a key can hold
both roles only as two entries. `untrust` drops a key in both.

A module runs on that machine when its signature by a trusted key holds, **or** root approved its files as they are
(`unidash module install`, as before). Everything else is blocked with the reason: not approved, signed by a key the
policy doesn't trust, or its files don't match its signature. Approvals made before are unchanged. Like the other
policy commands, these restart UniDash on the machine so the change applies.

Trusting a key means: whatever that publisher signs runs here, with the capabilities it declares, without asking
again. Trust only publishers you'd let install software on the machine.

## The fleet page

*Fleet* in the menu (server admins) shows:

- **Agents**: online or not, their version and platform, their modules with versions (and *blocked* or *crashed*), their
  local policy (enforced or off, the publishers it trusts, whether it takes updates) and their **tags**. Type tags
  (separated by spaces) to group agents for roll-outs, like `lab` or `living-room`.
- **Roll-outs**, newest first, with each agent's state.
- **Modules on the server** that can be rolled out: those that run on agents, from root's modules folder or installed
  from a catalog, with their signature.

The page refreshes every 5 seconds.

## Rolling out a module

*Roll out a module* picks a module (the server's copy, at its version), the agents (all, those with a tag, or chosen
ones; the list is fixed when it starts) and the **first stage**: a number of agents, or a percentage of them (0: all at
once). The first stage's agents get it; the rest only once every one of those is **healthy**, that is, connected again
with the module at the new version and not blocked. If any agent refuses or fails, in either stage, the roll-out
**pauses**: *Resume* goes on (with the rest, if it was the first stage), *Roll back* undoes it. Once every agent is
through it is **done**, or **failed** if no agent installed it.

On each agent:

1. The server sends `{"install": "<module>", "version": "<v>"}` over the agent's connection.
2. The agent fetches the module's files from the server, as a tar, over the same (pinned) connection, which must be
   **HTTPS**: an agent on plain HTTP refuses, since anyone on the way could send it a module.
3. It checks them against **its own** local policy: a trusted publisher's valid signature, or root's approval of
   exactly those files. It also refuses modules that don't run on agents or need modules it doesn't have, and a
   version older than the one it runs, even a signed one, unless root allows that (`sudo unidash policy downgrades
   allow`): an old version may have a bug fixed since. *Roll back* is the way back.
4. It puts the module in its state folder, `/var/lib/unidash-agent/installed/<module>`, keeping the copy it replaces
   in `installed/.prev`, and restarts to load it. It checks the policy again when loading, every time it starts.

Each agent's state: *waiting* (not asked yet: offline, or in the next stage), *sent* (it took the module and is
restarting), *installed*, *refused* (by its policy, with why), *failed* (with why, also when it didn't come back with
the new version within 3 minutes), *rolled back* and *rollback failed*. An offline agent gets it when it connects.

*Pause* stops asking more agents; *Roll back* tells every agent that got it to put back the copy it had before (root's
copy, an earlier installed one, or none), and restarts them. A finished roll-out can still be rolled back; *Remove*
forgets one that's over. Only one roll-out of a module runs at a time.

An agent that doesn't run as the systemd service (no state folder) can't install modules this way: use
`unidash module install` there.

**An agent whose local policy is off (`unidash policy off`) or missing checks nothing in step 3**: it installs and runs
any module the server sends, signed or not, as its own user. That trusts the server, and every server admin, with code
execution on the machine; keep the policy on wherever roll-outs reach. A rolled-out module that needs the shutdown rule
(the `power` capability) or the journal (`requires: journalctl`) gets them once root runs `sudo unidash policy
privileges` on the agent.

The server's widget for a module counts as high risk whatever its capabilities: `widget.js` runs in the browser of
everyone who views it, with their permissions. The install question on *Server settings → Modules* says so.

## Uninstalling a module

*Uninstall…* next to an installed module on *Server settings → Modules* takes the catalog's copy off the server
(`data/installed/<module>`), and off every instance of a cluster. While something still uses it, the server refuses
and says what: its own sources of that module, agents that run it (their widgets come from the server's copy) or
modules that depend on it. The page then asks whether to remove those too: the sources are deleted (as on *Sources*;
provisioned ones can't be), and an **uninstall roll-out** takes the module off those agents. Modules that depend on it
are never removed with it: uninstall them first.

What root put on a machine is root's. If root installed the module in `/usr/local/lib/unidash/modules` (`sudo unidash
module install`, approved in the local policy) and that's the only copy, the server refuses: only root removes it.
If root's copy is there under the catalog's, only the catalog's goes; root's runs again, and its sources keep running
on it.

To take a module off agents only, *Remove a module from agents* on the fleet page starts an uninstall roll-out (it
needs no copy on the server). Each agent removes the copy the fleet installed in its state folder, and the copy it
kept for a roll-back, and restarts without it; it **refuses** if root installed the module there, and says it isn't
installed if it isn't. Its state is then *removed*. Like any roll-out it can go in stages and pause, but it can't be
rolled back: roll the module out again instead.

## Agent updates

The server keeps the release bundle's binaries for every CPU: `install.sh server` copies `bin/unidash-amd64`,
`unidash-arm64`, `unidash-arm` and the bundle's `VERSION` into `/usr/local/lib/unidash/bin` (`serve -release DIR`
points elsewhere). *Roll out agent 2026.12.01* offers that version to agents, in stages like a module.

An agent takes it only if root said so on that machine. The recommended way takes only **signed** versions:

```bash
sudo unidash policy trust -releases -publisher UniDash KEY   # the release signer's public key
sudo unidash policy updates signed                            # or: server (any version the server offers), off (the default)
```

**Signing a release**: make a release key once with `unidash catalog keygen -out release.key` (keep it off the server),
and build with `UNIDASH_RELEASE_KEY=release.key ./build.sh` (`UNIDASH_RELEASE_PUBLISHER` names the signer, default
`UniDash`). It writes `bin/unidash-<arch>.sig` next to each binary: an ed25519 signature over the CPU, the version and
the binary's sha256 (`unidash catalog sign-release -key FILE -version V BINARY...` does the same by hand). Without the
variable it builds unsigned and says so. `install.sh server` copies the signatures with the binaries; the server checks
each one, puts the valid ones in the roll-out and hands them to agents with the offer. The fleet page says whether the
server's version is signed and by whom, and marks each agent roll-out *signed* or *unsigned*.

Then:

1. The server sends `{"update": "<version>"}`.
2. With `"updates": "signed"`, the agent (or the root updater) checks the offer's signature before fetching anything:
   it must hold for this CPU, the offered version and sha256, by a key the policy trusts with `-releases` (a module
   publisher's key doesn't count), and the version mustn't be older than the running one unless the policy allows
   downgrades. Otherwise it refuses, and the roll-out shows why.
3. The binary for the agent's CPU is fetched from the server over the **pinned HTTPS** connection; the server says its
   size and sha256 over that same connection, and the download must match both. An agent on plain HTTP refuses.
4. The new binary must run on the machine and say it's the offered version (`unidash version`).
5. It replaces `/usr/local/bin/unidash` in one step, keeping the old one as `unidash.old`, and the agent restarts.
6. If the new version hasn't connected to the server within a minute, the old binary goes back and the agent restarts
   on it; the roll-out shows the agent as failed, with why, and pauses.

On connecting, each agent tells the server its binary's sha256; the roll-out records it, with the version, for each
agent it updates (*from* on the fleet page). **Roll back** then sends `{"revert": "<that version>", "sha256": "<that
sha256>"}`: the agent (or the root updater) checks the policy again (`signed` or `server`; the kept binary needs no
signature, it passed the checks when it came), checks that the kept `unidash.old` has that
sha256 and runs as that version, swaps the two binaries (so the new one is kept in turn), restarts, and goes forward
again if the old version doesn't connect within a minute. Agents that already had the version before the roll-out
are left as they are. Each shows *reverting*, then *rolled back* or *rollback failed* with why.

The agent's own user can't replace `/usr/local/bin/unidash`, so `install.sh agent` adds a small **root updater**:
`unidash-agent-update.path` watches a file in the agent's state folder, and when the agent touches it,
`unidash-agent-update.service` runs `unidash update` as root. The updater trusts nothing the agent wrote: it reads the
server's address, the token and the pin from root's `/etc/unidash/agent.env`, checks the policy, asks the server
itself what it offers, and does steps 2 to 6. Its log: `journalctl -u unidash-agent-update`. So:

- The agent's `agent.env` needs the server's `https://` address and pin. An agent installed with a plain `http://`
  address that later moved to HTTPS by itself keeps that move in its own state folder, which root doesn't trust: run
  `install.sh agent https://SERVER:8080 PIN` again on it (it asks for the token).
- On a machine that runs the server too (they share the binary), the updater refuses: update both with the bundle's
  `install.sh`.
- An agent that runs as root, or from a binary its user may write, updates itself without the updater (and restarts by
  re-executing itself).

## In a cluster

Installing from a catalog on one instance installs on all of them: the shared state names the module and the sum of
its files (its id, version and every file's sha256), and each instance puts exactly that copy in its own installed
folder, from its own clone of the catalog (pulled if need be) or, if the catalog has moved on or git isn't there,
from another instance. Each one's own local policy decides whether it runs there, and it's loaded without a restart.
Until an instance has its copy, the catalog page says why, and it tries again every minute.

Each instance asks the agents connected to it. A roll-out records the module's sum, or each binary's sha256, when it
starts; whichever instance an agent is connected to serves the files, from its own disk when it has the same ones, or
else from another instance that has them. So a module root installed on one instance only, or the release bundle on
one only, still reaches every agent. Catalogs are fetched by every instance into its own data folder; roll-outs and
their states are shared.

## Provisioning

A settings file may set the catalogs (`"catalogs": [{"name", "url", "branch", "key"}]`), and an agents file each
agent's `"tags"`; see [provisioning.md](provisioning.md). Trust and updates are each machine's policy, which belongs to
root there: set them with `unidash policy` or your configuration management, never through the server.

## The API

For server admins (also through their API tokens with full access):

- `GET /api/catalogs`: `{"git", "catalogs": [{name, url, branch, key, publisher, catalogKey, pulled, commit, error,
  modules: [{id, name, version, description, capabilities, runs, signature, sigError, signer, trusted, installed,
  update, blocked}]}]}`; `PUT /api/catalogs` with the whole list; `POST /api/catalogs/<name>/pull`;
  `POST /api/catalogs/<name>/modules/<id>/install` (answers `{"version", "restarting", "why"}`: why it needs a restart, if it does;
  *409* for a module whose signature is invalid or by another key than the catalog's, unless `?anyway=1`);
  `DELETE /api/modules/<id>` (answers `{"sources", "rollout", "rootCopy", "restarting", "why"}`; *409* naming the
  sources, agents or modules that use it, unless `?remove=1`, and for a module only root installed). Each module in
  the list says `removable` when a catalog's copy is installed.
- `GET /api/fleet`: `{"agents", "modules", "release": {version, arches, error}, "rollouts"}`;
  `PUT /api/fleet/agents/<name>/tags` with `{"tags": [...]}`.
- `POST /api/fleet/rollouts` with `{"kind": "module" | "agent" | "uninstall", "module", "agents": [...] | "tag" | "all": true,
  "first" | "percent"}`; `POST /api/fleet/rollouts/<id>/pause | resume | rollback`; `DELETE /api/fleet/rollouts/<id>`.

Agents use `GET /api/agent/fleet/modules/<id>`, `GET /api/agent/fleet/release?arch=` (the offer, `"revert": true`
when going back, and the version the agent is connected with), `GET /api/agent/fleet/release/binary?arch=` and
`POST /api/agent/fleet/report` (the root updater's failures), with their token; each answers only for what a roll-out
has offered that agent. A cluster's instances ask each other, signed, for `GET /api/cluster/fleet/module/<id>?sum=`
and `GET /api/cluster/fleet/binary?arch=&sha256=`.
