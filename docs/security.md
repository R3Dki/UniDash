# Security design

Status: partly built. It's meant to be complete before any module that can run commands or control a
machine remotely (SSH, terminal, remote desktop) exists.

| Part | State |
|---|---|
| Capabilities and requirements in module manifests | built |
| Local policy, rebuilt when a module is installed or updated, with an off switch | built |
| Built-in HTTPS, agents pinning the server's key, plain-HTTP agents moved over | built |
| Audit log of what users and server sources do | built |
| A key per server source, limited to a user's permissions (Runs as) | built |
| Groups, single sign-on (OpenID Connect) and login through a trusted proxy | built |
| An assistant that reads as the viewer and changes things only once they approve | built |
| Signed modules and agent binaries, publishers and release signers trusted in the local policy, roll-outs and agent updates checked on each machine | built |
| Second key for remote sessions (password choice) | decided, built with the first remote module |
| Remote session protections, each one optional | decided, built with the first remote module |
| Network limits, per-machine grants, panic button, token rotation | planned |

## Before this work

- Logins with per-user module and action permissions; passwords hashed with PBKDF2; login attempts throttled.
- Cross-site request protection; session cookies are HttpOnly and SameSite=Strict (and Secure over HTTPS).
- Agents authenticate with their own revocable token. They can push data and read feeds (if the rules allow
  it), but never run actions on other machines.
- The server sends agents action *names* and settings values, never scripts. A module only runs if someone
  with root on that machine installed it. The web interface can't add or change scripts.
- Services run as dedicated system users; the server's unit is sandboxed by systemd.

That is enough for showing data and pressing Wake-on-LAN. It isn't enough for a remote shell: there, one
stolen login, a compromised server, or a fake server on the network would mean full control of every machine.

## Who we defend against

1. Someone on the network without credentials.
2. Someone with a stolen login, or holding a device with automatic login.
3. A compromised server, or someone with admin access to it.
4. A compromised agent.
5. A malicious or buggy community module.
6. Someone between agent and server who can read or change traffic.

## Principles

1. **The machine's owner has the last word.** Only root on a machine decides which modules run there. The
   server can turn modules off and change their settings, never add one or widen what one can do.
2. **Two keys for dangerous powers.** Opening a remote session needs the UniDash user's permission *and* a
   password: either the user's own (the server then fills in the machine account's stored password), or the
   machine account's password. Which one is a setting.
3. **Off by default.** Every critical capability starts disabled everywhere.
4. **Everything dangerous leaves a trace** on both the server and the agent, so a compromised server can't
   erase what happened on a machine.
5. **Fail closed.** If a check can't be made (unreadable policy, certificate mismatch), the dangerous thing
   doesn't happen.

## Building blocks

### 1. Capabilities and requirements (built)

Modules declare what they can do, from a fixed list, and the programs they need:

| capability | meaning | risk |
|---|---|---|
| `read` | only reports data | normal |
| `network` | contacts other hosts (like the weather module) | normal |
| `power` | wakes, shuts down or restarts machines | high |
| `control` | changes the machine: services, files, settings | high |
| `shell` | runs any command or opens a terminal | critical |
| `remote-desktop` | sees the screen or sends keyboard and mouse input | critical |

```json
{ "name": "Terminal", "capabilities": ["shell"], "requires": ["script"] }
```

- An unknown capability makes the module fail to load. A module without the field counts as `read`, or as
  `control` if it has actions.
- `requires` lists programs that must be on the PATH. If one is missing, the module is **blocked** and says
  which, instead of crashing over and over.
- The installer shows both before installing, and the settings show them next to every module, colored by
  risk.
- **A `widget.js` counts as a high-risk capability**, whatever the module declares: it runs in the page, in every
  viewer's browser, with that viewer's permissions, so a `read` module's widget opened by an admin can do anything
  the admin can. The installer (`can: widget.js high`, flagged `NEW` when an update adds one), the catalog's install
  question and the settings show it. Install widgets only from publishers you'd let use your admins' sessions.

### 2. Local policy (built)

A root-owned file, `/etc/unidash/policy.json`, lists the modules approved on that machine, each with its
version, capabilities and a SHA-256 hash of all its files. It applies to whatever runs there: server, agent,
or both.

- **Nobody edits it by hand.** `sudo unidash module install FOLDER` shows what the module can do and what it
  needs, flagging new capabilities on an update, asks, installs it and rebuilds its entry. `install.sh`
  does the same for module folders put next to it, and turns the policy on on a fresh install.
  `sudo unidash policy update` approves everything installed as it is now.
- **What's approved is what runs.** The install copies each folder first, into a folder only root may enter, and
  loads, shows, approves and moves into place that copy, so whoever can write the source can't swap files after the
  question. Only folders and plain files are copied: a symlink is refused, and a module that has one anyway (put
  there by hand) fails its check, since the hash would pin only the link, not the file someone else may change.
- **A module that isn't approved, or whose files changed since, is blocked**: it doesn't run, its actions
  fail, and its widgets and the agent's settings say why. "blocked" is a module status alongside active,
  idle, crashed and disabled. Browsers don't get its `widget.js` either.
- **Off switch:** `sudo unidash policy off` (and `on`). Off, nothing is checked: every installed module runs, and
  that includes what the server sends. **An agent whose policy is off installs and runs any module a roll-out
  sends it**, signed or not (over HTTPS only), and a server whose policy is off runs whatever a server admin
  installs from a catalog. So off means trusting the server, and everyone who can log in to it as an admin, with
  code execution as the service's user on that machine. Use it to debug, then turn it on again.
- No policy file at all (running from a source folder, say) means no checks. An unreadable one blocks every
  module.

What it protects against: a module changed or dropped in by anything other than root's install command, and
a server or module trying to make a machine run something its owner never approved. It can't protect against
root installing a malicious module, which is what signing (7) is for.

- **Trusted publishers** (`"trust"`, `sudo unidash policy trust -publisher NAME KEY`): a module whose signature by one
  of those keys holds runs without its own approval. See 7.
- **Agent updates** (`"updates"`, off by default): whether the agent takes new versions of itself that the server
  offers. **`signed` is the recommended setting** (`sudo unidash policy updates signed`): only a binary with a valid
  signature by a release key root trusts (`sudo unidash policy trust -releases -publisher NAME KEY`) over its CPU,
  version and sha256, checked before the binary is fetched or run, and not older than the running one unless root
  allows downgrades. `server` takes whatever the server offers, so a compromised server, or one of its admins, is
  root on the agent. Release keys and module keys are separate trust entries: a module publisher can't sign agent
  versions, nor a release signer modules, unless root trusts the key for both. See 7.
- **Downgrades** (`"downgrades": true`, `sudo unidash policy downgrades allow`; off by default): whether a roll-out may
  replace a module with an older version than the one running. Off, an older version is refused even when it's
  signed by a trusted publisher or was approved once, since it may have a bug fixed since; going back is the
  fleet's roll-back, which restores the copy the agent kept.
- **Privileges follow modules.** The agent's sudo rule (`systemctl poweroff` and `reboot`, nothing else) exists only
  while a module with the `power` capability that runs on agents is installed and allowed, and the service users are
  in the `systemd-journal` group only while a module that requires `journalctl` runs on that side.
  `unidash module install`, every `unidash policy` change and `install.sh` set them (`sudo unidash policy
  privileges` on its own); a module that a roll-out or a catalog installs later, as the service's user, can't
  give itself either, so root runs `sudo unidash policy privileges` after one that needs them.

### 3. Server security settings (planned)

- **Second key for remote sessions** (decided). Per machine, one of:
  - **UniDash password**: the user types their own UniDash password; the server then uses the machine
    account's password stored in the agent's settings. Convenient, but the server holds those passwords, so
    a compromised server leaks them.
  - **Machine password**: the user types the machine account's password each time. The server never stores
    it; it travels to the agent for that session only.
  Either way, the machine checks the password itself by logging in as that account, so the session runs with
  that account's rights.
- **Networks** from which risky actions are allowed, for example only private addresses or the VPN.
- **Locks that follow risk.** While a critical module is enabled, "turn off login" stops working, and
  automatic-login devices can only view.
- **Per-machine grants** for critical capabilities: "may use the terminal on desk", not on every machine.
- **Panic button.** One click logs out every device, disconnects every agent, and turns off every critical
  module.

Two-factor login was dropped from the plan; it can be added on top later.

### 4. Audit log (built)

Built as *Server settings → Audit*: logins and failed logins, every button pressed, every settings change, by
whom (a user, or a server source "through" its key), from which device. It lives in `audit.sqlite` in the data
folder, outside the log database, so restoring a backup never rolls it back. Both database files are readable
only by the server's own user. Each entry is also a line of the log feed `server/audit`, which only admins can
read (not users allowed every module, and not agents), and can be forwarded to a SIEM as RFC 5424 syslog (UDP,
TCP or TLS, checked against the system's authorities) or as JSON to a webhook, whose `Authorization` header is
never sent to browsers (nor a password in its address), and has to be given again when the address changes. Planned on top: entries in each agent's own journal, and remote session starts and ends.

Each server source's module gets its own API key. With *Runs as* set to a user, the key has exactly that
user's permissions, so a scheduler can be limited to "Power: Shut down"; without it, it has full access, as
every server module had before.

The original plan:

Recorded with who, from which device and address, what, on which machine, and the result:
- every action
- every configuration change
- every login and failed login
- every permission change
- every remote session start and end

It's stored in the log database, so it's included in backups, and shown under Server settings → Audit. Each agent
also writes its own entries to the local journal, where the server can't erase them.

### 5. Transport (built)

- **Built-in HTTPS** with a self-generated key and certificate, made on first start in the data folder. No
  reverse proxy needed. Browsers warn once per device, because no authority signed it.
- **Agents pin the server's key.** *Add agent* puts the pin (`sha256/…`) in the install command; the agent
  refuses any server whose key doesn't match, even on a hostile network. The pin is of the key, not the
  certificate, so the server can reissue the certificate when it gains a name or address without breaking
  agents.
- **Modules don't need the certificate.** The server's modules reach it over plain HTTP on loopback; an
  agent's modules go through a small loopback proxy in the agent, which uses the pinned connection.
- **Several server addresses** each have their own pin and their own move to HTTPS; an agent failing over
  never trusts one address's key for another.
- **Agents on plain HTTP move over.** The port also accepts plain HTTP, but only for the agent API;
  browsers are redirected. An agent connecting that way is sent the pin, checks that the same address
  answers over HTTPS with that key, saves the move in its state folder and restarts on HTTPS. The pin
  arrives over the unencrypted connection, so this trusts the network once, as plain HTTP already did;
  install with the pin to avoid even that.
- **Off switch:** `-tls=false` (`TLS=off ./install.sh server`) for setups behind an HTTPS reverse proxy.
- **Cost**, measured on an x86 desktop with one agent streaming as fast as it can: throughput unchanged
  (469 vs 465 MB/s); the server uses about 40% more of one core at full speed (it encrypts the agent's
  stream and the browser's); at a 20 MB/s limit (1.2 GB per minute), 8% of a core instead of 7%, and 4 MB
  more memory. ARM boards without crypto instructions, like the Pi Zero 2 W, pay more; that's not measured.
- **Tokens stay off command lines.** `install.sh agent` asks for the agent's token (or reads it piped in, from
  `UNIDASH_TOKEN_FILE`, or from `UNIDASH_TOKEN` in a root shell) instead of taking it as an argument, which `ps`,
  the shell's history and sudo's log (shipped by the logs module) would keep. Modules call the API with
  `"$UNIDASH_BIN" api METHOD PATH`, which reads `$UNIDASH_TOKEN` from the environment: any local user can read
  another's command line, so `curl -H "Authorization: Bearer $UNIDASH_TOKEN"` gives the key away.
- **API tokens act as their user, and no more** ([the API](api.md)): within their scope (`read`: GET only), their
  organization and their expiry, audited like the web app with the token's name. A token can't change its user's
  own password or switch organization, both kept to a person logged in, and a token made with a token expires no
  later than it. Module approval and trusted keys stay in root's local policy, which no API reaches.
- **Never back to plain HTTP.** In a cluster, an agent on HTTPS takes only `https://` ingesters from the list an
  instance sends it, and one that checks a pin only ingesters with a pin.
- **Requests between a cluster's instances** are signed (HMAC-SHA256, the cluster key) over the method, path, time,
  a nonce, the body's SHA-256, the instance they're for, and the headers that say which user and organization
  they're for (`X-Unidash-As`, `X-Unidash-Org`), that the sender audited them (`X-Unidash-Forwarded`) and where the
  user's request came from (`X-Unidash-Client`). The signature is checked before the body is read, sixteen signed
  bodies are read at once at most, each signature is taken once within its 30-second window, and a body other than
  the signed one is refused: seeing a request on the wire (with `-tls=false`) doesn't let anyone change it or send it
  again. Requests without a login that an instance passes on for a role carry at most 1 MB, sixteen at a time, read
  within 10 seconds. Backups leave the cluster key out, and *Make a new cluster key* replaces it.
- **The PostgreSQL URL stays out of sight.** It holds the database password, and the database holds the cluster key:
  `-db-file` (`UNIDASH_DB_FILE`) reads it from a file only the service's user can read, instead of a command line or
  a systemd `Environment=` line, which every local user can read ([docs/cluster.md](cluster.md#postgresql)).
- **Planned:** critical capabilities refused over plain HTTP; agent tokens rotated from the server.

### 6. Remote sessions (decided, built with the first remote module)

Each protection is a setting the admin can turn on or off, all on by default:

- **Its own connection.** Each session is a separate encrypted stream between browser, server and agent, not
  the data stream, and bound to one user, one machine and one module. (Always on: it's how sessions work.)
- **Time limits:** a maximum duration and an idle timeout.
- **Visible while active:** the session shows in the agent feed and in the audit log for as long as it runs.
- **Recording:** terminal sessions saved to the audit log.
- **No root:** sessions run as the machine account that logged in, never as root unless that account can
  become root itself.
- **Local consent:** someone at the machine has to accept, for example through a desktop notification.

### 7. Module trust (built: signatures, trust, roll-outs, agent updates)

- **Root installs modules**, or trusts publishers. Both live in the root-owned local policy (2).
- **Hash pins** are part of the local policy (built).
- **Signatures**: each module version can carry `module.sig`, its publisher's ed25519 signature over the module's id,
  version and every file's sha256 ([catalog.md](catalog.md#signatures)). Publishers make keys and sign with
  `unidash catalog keygen` and `sign`; the private key never goes near a server.
- **Later:** a per-module sandbox. For example, a `read` module gets no network and a read-only filesystem. Until
  then a module runs as the service's user, with whatever that user has: an agent's modules share its token, the
  journal (when one of them needs it) and the sudo rule (when one has `power`).
- **Signed agent binaries**: `build.sh` with `UNIDASH_RELEASE_KEY` (a key from `unidash catalog keygen`) writes
  `unidash-<arch>.sig` next to each binary, an ed25519 signature over its CPU, version and sha256
  (`unidash catalog sign-release`). The server passes it on with the roll-out; the fleet page shows who signed a
  version. Machines with `"updates": "signed"` take only versions signed by a release key they trust.

**What each machine trusts, and why:**

| Machine | Trusts | Not |
|---|---|---|
| Any machine running modules | its own local policy, which only root writes: root's approval of exact files, and the publishers' keys root chose | where a module came from (a catalog's URL, the server), and a catalog's own `catalog.json` |
| The server, for catalogs | git, to fetch; nothing about the result. A pinned key only decides what the catalog page calls *valid* | the repository: it runs nothing from it but what its own policy allows |
| An agent, for a roll-out | the server, to say which module or version to get and to serve the files over the pinned HTTPS connection | the server, to decide whether it runs: the agent checks the files against its own policy before installing, and again at every start; plain HTTP (refused); a version older than the one running, unless root allows downgrades |
| An agent, for its own update | with `"updates": "signed"`, a release key root trusts, whose signature names the binary's version and sha256; with `"server"`, the server's word on them, over the pinned HTTPS connection (a compromised server is then root on the agent) | plain HTTP (refused), a binary that doesn't run or isn't the offered version, and anything its own user wrote: the root updater reads only root's `agent.env` and policy and asks the server itself |
| An agent, rolling back | the server's word on the version and sha256 it had before (what it said on connecting), and root's `"updates"` (`signed` or `server`; the kept binary passed its checks when it was installed) | a kept binary with another sha256, or that doesn't run as that version: it stays where it is |
| A cluster's instances | each other's signed requests, for a module or binary whose sum the shared state or roll-out names | a copy whose files don't match that sum; and each instance's own local policy still decides what runs there |

So a compromised server can offer agents a module, but they run it only if a publisher they trust signed it or root
approved it there. It can't make an agent take a version of itself unless root allowed updates on that machine; with
`"signed"`, only a version a release signer root trusts signed, and with `"server"`, any binary the server has; which
is why updates are off by default, need the pinned connection, and should be `signed`. The
fleet's installed copies live in the service's own state folder (`/var/lib/unidash-agent/installed`, the server's
`data/installed`), which the service may write, so every load checks them again: a module that changed there stops
matching its signature and is blocked. A module running as the agent's user could still change files there, but
gains nothing by it: it already runs as that user.

A publisher's stolen private key signs anything as them: machines trusting that key should `unidash policy untrust`
it, and the publisher makes a new one.

### 8. Groups, single sign-on and proxy login (built)

Set up under *Server settings → Users* (groups) and *Server settings → Login*; the README shows provider setups.

- **Groups** give their members modules, actions, dashboards and creating dashboards, on top of the user's own:
  the union, per dashboard the best access any of them gives. Being an admin is never given by a group: it stays
  per user, so a provider's group claim or a proxy header can't make anyone an admin, and the "at least one
  admin" rule keeps holding.
- **OpenID Connect** works with any provider that has discovery (`/.well-known/openid-configuration`, cached an
  hour). The flow is the authorization code flow with PKCE (S256), `state` and `nonce`; those three live in a
  cookie for that one path, HttpOnly, SameSite=Lax (the provider's redirect back is a cross-site top-level GET),
  ten minutes long, deleted on the way back. The ID token's signature is checked against the provider's JWKS
  (RS256/384/512, ES256/384, EdDSA; `none`, HMAC and a key of another type are refused; an unknown key id reads
  the JWKS again at most once a minute, for key rotation), then `iss`, `aud`, `azp`, `exp`, `iat` (a minute of
  clock difference) and `nonce`; state and nonce compare in constant time. Nothing from the token but the
  user name, groups and the provider's identity (`iss` and `sub`, below) is kept. The session it ends in is an
  ordinary login: in the logins list with "single sign-on (provider)", in the audit, with failures and their
  reason (the browser gets a page saying why, with a link back to logging in, or to *Your account* when linking;
  a link that worked ends on a page saying so). Where it goes afterwards (`?next=`) must be a path on this server: one starting `//`, or with a
  backslash or a control character (browsers drop tabs and newlines, so `/<tab>/evil.example` would leave), goes
  to `/` instead.
- **The client secret** is kept in `state.json` like the server's other secrets: plain, in a file only the
  server's user can read (mode 600). It's never sent to a browser (the settings say only that one is saved),
  and changing the issuer drops it, so it can't be sent to another provider. Object storage's access and secret
  key are kept and shown the same way; changing the endpoint drops them. They only ever sign requests (AWS
  Signature Version 4): the secret itself is never sent, not even to the bucket.
- **User names** come from the claim set (default `preferred_username`, else `email`), in lowercase, and must
  be a valid UniDash name (letters, digits, `.`, `_`, `-`, `@`); nothing is rewritten, so two provider names can't
  become one account. An email counts only when the provider says `email_verified` is true (a boolean, or the
  string some providers send); left out or anything else, the login is refused, so pick another claim with a
  provider that doesn't send it (Entra: `preferred_username`). A provider name that matches an existing account
  logs in as that account, admins included: **the provider decides who is who**, so use a claim users can't
  choose themselves, and turn off *Make an account on first login* with providers anyone can sign up at (Google,
  a multi-tenant Entra app); then only accounts made beforehand can log in.
- **An account is tied to one identity at the provider**: its first single sign-on keeps the provider's `iss` and
  `sub`, and from then on a login with that name but another `sub` is refused ("belongs to another identity"), so
  someone who later takes the name at the provider (a renamed or recreated user, a name freed and claimed again)
  doesn't get the account. Another issuer (a server admin changed the provider) ties it again at its next login.
- **An account with a password takes single sign-on only once linked**, so a name chosen at the provider can't
  claim a local account (`admin` included): until then the login is refused ("has a password and isn't linked").
  Its user links it under *Your account → Link single sign-on*, logged in with the password: the flow carries
  their name, signed with the server's key for that login's `state` (a flow cookie set by anyone else is refused),
  and the provider must name the same account. Or a server admin lets the account's next single sign-on link it
  (*Users → Edit*; `PUT /api/users/{name}/sso {"link": true}`), and can unlink it. Accounts without a password
  (made by single sign-on, or made for it) are tied at their first login, as before; so is a password account
  again after the provider changes, once relinked.
- **Accounts made on first login** have no permissions of their own, only their groups'. When the provider
  sends a groups claim, the user's groups become those (mapped, unknown ones dropped) at every login. New
  accounts count against organization 1's *Users* limit, and a membership a group would give in a full
  organization isn't made; the same goes for the proxy.
- **Proxy login** believes the user header only from the trusted addresses (CIDRs), straight from the TCP
  connection, never from `X-Forwarded-For`; other requests are treated as if the header weren't there. The same
  list decides whose `X-Forwarded-Host` and `X-Forwarded-Proto` count for the redirect address. A header with
  a name that can't be an account, or no account when making them is off, refuses the request instead of
  falling back to a session. The proxy must overwrite the header on every request (Authelia, Caddy's
  `forward_auth` with `copy_headers`, Traefik's `authResponseHeaders` and oauth2-proxy do), and UniDash's own
  port must not be reachable around it, or the trusted list must not include the addresses that could. Header
  logins carry the proxy's own cookie, so cross-site requests are stopped by the cross-origin protection every
  change already goes through. In a cluster, the instance the client reached judges the header by the client's
  address and passes on only the user, signed; the proxy's headers are taken off what it passes on, and an instance
  never logs anyone in by the header on a request another instance signed, so an instance without the `web` role
  can't be used to make the header come from a trusted address.
- **Passwords for admins only** keeps a way in when the provider is down, while everyone else must use single
  sign-on or the proxy.
- **Password guessing is slowed**, never for everyone, by three counts that each have 5 tries free and then wait
  1, 2, 4 … seconds after their last try before the next, answered *429* with `Retry-After`: a name from one
  address (up to 15 minutes; the main brake), an address (up to 15 minutes, for one guessing many names), and a
  name from anywhere (only up to 30 seconds, for guesses from many addresses), so a stranger guessing at an
  account keeps its owner, logging in from elsewhere, waiting half a minute at most. A try counts as failed until
  the password turns out right; then that name starts over, and an hour without a try forgets the rest. Changing
  one's own password counts the same way. At most 4 passwords are checked at once (hashing is slow on purpose);
  more wait their turn instead of being refused. The address is the connection's, or behind a proxy listed under
  *Trusted proxy addresses* the last one it adds to `X-Forwarded-For`; behind a proxy that isn't listed,
  everyone shares the proxy's address, so list it. Every failed login is in the audit (`kind="login",
  ok="false"`) to alert on.
- **Login turned off** (only while `admin` is the only account) makes every request the admin only when it names
  the server as only its own network can: an IP address, a name without dots or under `.local`, `.lan`, `.home`,
  `.internal`, `.localhost` or `.home.arpa`, the machine's own name, or the *Public address*. A web page elsewhere
  that points a name of its own at the server (DNS rebinding) gets the login form instead; so does anyone using
  another name, who can log in with the password.
- **Not logged:** codes, tokens and the secret never reach the audit or the server log; errors name the step
  that failed and the provider's error code.

### 9. Organizations and limits (built)

Off by default; see [Organizations and limits](organizations.md).

- **One organization per request**: a token's or a server source's own, else the one the request names
  (`X-Unidash-Org`, Loki's `X-Scope-OrgID`), else the `org` cookie, else the user's last or first. Naming one the
  user isn't a member of, or another than the token's, is refused (403) before any handler runs.
- **The user as they are there**: every handler gets the user with that organization's permissions, so the checks
  written before organizations still decide; an organization's administrator is an admin there and nowhere else.
- **Server admins only**: users and logins, login and single sign-on settings, the server's rules and log profiles,
  backups, the server's history settings, object storage settings, audit settings, deleting log lines of every
  organization, the cluster, organizations and limits. Everything
  else an organization's administrator may do, on its own things only: that includes its own history settings, whose
  exceptions may name only its feeds, and deleting its log lines, which reaches only its streams on every instance.
- **Isolation**: every item carries its organization, and another organization's is *not found*; names are unique
  across the server and a taken one says so without saying where. Feeds, live streams, `*/<module>` widgets, log
  streams (their organization is saved with them, also on other ingesters and in shared storage), query results
  and their cache, history, annotations and audit entries are each organization's own. Another instance passing a
  request on says its organization, signed with the user it acts for. The history of a deleted agent or server
  source belongs to no organization until retention removes it, so no user reads it; one made again under its name
  gets it back only in the organization it was deleted from (a tombstone in the state remembers which), and in
  another sees nothing from before it was made. A provisioned dashboard removed from its file takes its snapshots
  with it, so neither turns up in another organization that later uses the name. A restore never gives an organization id out again.
- **Limits** hold each organization, and each user, to its share of what comes in, what's kept and how hard it
  queries, and answer with the limit that was hit.
- **A server admin isn't a member of every organization** when something is tied to a user: a token, a server
  source's *Runs as* and a report's owner must be real members of the organization, and only a server admin may
  tie one to a server admin. So an organization's admin (organization 1's too, who isn't the server's) can't
  make a credential that acts as the server's admin. A token, source or report made in an organization the server
  admin isn't a member of acts there as that organization's admin, never as the server's (one made before this
  rule included). Members lists and an organization admin's user list show only members, so they don't name the
  server's admins either.
- **Invitations, not adding by name**: an organization's admin invites a user name (an email address, for
  accounts single sign-on names by email), and the user becomes a member only by accepting it (a bar after
  logging in, and *Your account*); they can decline. Inviting answers the same whether or not the name exists, and
  so does trying to change someone who isn't a member, so neither tells which accounts the server has. An
  invitation lasts 30 days, an organization has up to 1,000 open, the users limit is checked when it's accepted,
  and a deleted user's go with them. Server admins still add members directly.
- **Server sources of organizations** run on the server as its own user, and an organization's admins choose their
  settings, so they run only modules a server admin allowed for organizations under *Settings → Organizations*
  (`orgModules` in provisioning; none by default). A source of another module in an organization other than 1 is
  stopped, saying why on its widget and in its status, and its buttons answer the same. Organization 1's admins
  who aren't the server's may set up and change only those modules' sources too; the server's admins set up any
  in organization 1. A provisioning file's locked source is the server admin's own and runs anyway. Allow only
  modules that can't read the server's files or reach what they shouldn't: a files, SQLite or journal reader in an
  organization's hands reads `state.json` (every secret) and the other organizations' data.

#### Outbound requests

An organization's admin sets up its server sources, which run on the server's own host and network. So that they
can't use it to reach inside, a server source of an organization other than the main one runs with
`UNIDASH_OUTBOUND=restricted`: the built-in probe (`unidash probe`: http, steps, tcp, cert, dns servers and ping),
load tests (`unidash load`) and the device commands (`unidash receive mqtt -broker`, `unidash mqtt publish`,
`unidash modbus` and `unidash snmp`) then refuse to connect to this server's own addresses, loopback, unspecified and
link-local addresses (`169.254.0.0/16`, `fe80::/10`, which includes the clouds' metadata service at
`169.254.169.254`) and the metadata addresses outside those (`fd00:ec2::254`, `100.100.100.200`). The address is
checked after DNS, as each connection is made, so a name or a redirect can't lead there. Private networks aren't
refused: a server admin who hosts organizations that shouldn't reach the server's network blocks it there (a
firewall). With `HTTP(S)_PROXY` set for the server, requests go through the proxy, which decides.

A server admin allows internal addresses for one source with *May reach internal addresses* in its form; the
organization's admin saving the source again takes that back. Third-party modules get the same variable and must
honour it the same way ([Modules](modules.md)); one that doesn't can reach whatever the server can.

A load test's *Secrets* go only to the *Scenario* setting, which only admins write: a scenario given with the press
(anyone allowed *Start*) runs without them. Saved secrets of any module don't follow changed settings: when another
setting of the source changes (it may be the address the secret goes to), a blank secret no longer keeps the saved
one and must be given again, unless the module marks it `independent`. Passwords in the results cache's,
catalogs' and the audit webhook's URLs are shown as `xxxxx`, and kept when the same URL comes back.

### 10. The assistant (built)

Off until a server admin sets it up; see [The assistant](assistant.md).

- **It sees what the viewer sees**: each tool call is a request through the server's own handler, with the viewer's
  credentials and in the organization the conversation started in, so every check above applies to it as to them.
  What it reads (log lines, dashboards, settings without their secrets) goes to the model's provider, which a local
  model keeps on the network.
- **It acts only after the viewer confirms**: tools that change something only make a proposal, shown with the
  request and what it changes. Approving sends that request as the approver, who must be the one it was made for,
  through the same handler, so their permissions are checked again then; it doesn't run if what it changes changed
  meanwhile. The audit log has it under the approver's name, *via assistant*. Text in data that tries to steer the
  model can at most make it propose something the viewer sees first: the card leads with the request as the server
  will send it, and the model's title follows as "The assistant says". A proposal answers only for the conversation
  it was made in (ids are unique across conversations), its diff is shown whole (a change too big to show, over
  20,000 bytes of diff, is refused, never cut), and characters that reorder text are taken out.
- **Off limits** even as the viewer: logging in and out, passwords, API tokens (which it would see), signed-in
  devices, snapshot lists and report files (keys that open without a login), changing users, its own settings, and
  the agents' and cluster's own API. Whatever else it reads, and an approved proposal's answer it's told about, has
  anything that looks like a key or a token (26 base32 characters, `udt_…`) and URL passwords replaced by
  `[hidden]`, so a snapshot's link or a new agent's token never goes to the provider or into another proposal.
- **The key** is a secret like the others: never sent to browsers (the form says only whether one is saved), from
  `${ENV}` or a file in provisioning, and kept only for the provider and address it was given with. The address is
  `https://`, or `http://` only for this machine or a private network (the form warns that it's unencrypted).
- **In the browser**, conversations are kept in the tab's session storage; logging out clears them.
- **Conversations** (with what the tools answered) are kept in PostgreSQL or in `assistant.sqlite`, readable only by
  the server's user, for as long as the settings say; each is its owner's alone, and they can delete it.
- **Limits**: tokens per question, and a day per user and per organization, counted across a cluster.
- The chat shows the model's text as text, so it can't make the browser load a link or an image.

### 11. Public dashboards and the browser (built)

- **Visitors** of a public dashboard (anyone with its link, without access of their own) see and press no more than
  whoever saved it last: they see the widgets of the modules that person may see (never the audit log), and with
  *Viewers can use its buttons too* press the buttons that person may press. So turning a dashboard public, with
  or without its buttons, gives away only what the editor has; someone else saving it later makes it theirs, and
  if that person may no longer see or press something (or is gone), neither may visitors. A provisioning file's
  dashboard is the server admin's. Visitors press only the buttons a module shows, never its hidden actions (data
  queries, sending a message), and without arguments of their own: a widget that passes choices to its buttons
  works for logged-in users only. An *agent* variable still lets visitors pick any of the organization's agents.
- **Editors** can't put a widget of a feed they may not see on a dashboard, by saving, importing or a library
  widget; widgets they aren't shown stay as they were.
- **Names**: visitors, snapshot links and public playlists don't say who owns or saved a dashboard or took a
  snapshot (those who may see the dashboard still find the taker in its snapshot list), and an export holds only
  the widgets its viewer is shown.
- **Custom CSS and theme sheets** are the dashboard's editors': they're switched off while *Server settings* or the
  assistant's panel is open, so they can't relabel or hide what an admin reads and presses there.
- **API answers** are sent `Cache-Control: no-store`, so the next person at a shared screen doesn't find them in
  the browser's cache; pages and static files are `no-cache`.
- **The audit** skips only refreshes (`…/widgets/{id}/refresh`, `/api/feeds/{src}/{name}/refresh`), by their route,
  so a user, dashboard or action named `refresh` is recorded like any other.
- **Deleting a user** passes nothing of theirs to a new user of that name: their API tokens, own dashboards (with
  versions and snapshots), invitations and assistant conversations are deleted; a server source's *Runs as* and a
  report's owner become `deleted:<name>`, which no user can be called, so the source and report stop ("runs as a
  deleted user", its key reads nothing, never full access) until an admin picks someone; playlists and library
  widgets they made become admins'; and the snapshots they took are no longer listed as theirs.

### 12. Pushes from devices (built)

Devices that can't run an agent push to a server source at `/api/push/<source>` on the main port
([docs/modules.md](modules.md#pushes-from-devices)), with that source's push key:

- **One key, one source.** A push key pushes to its own source and does nothing else: it isn't an API token, and
  neither a token nor a source's own key pushes. An organization's source takes only its own key. Keys are made in
  *Server sources* (or `POST /api/instances/<source>/push-key`) by the source's organization's admins, shown once,
  kept as their SHA-256 and compared in constant time, like API tokens. Replacing one stops the old one at once;
  removing the source removes its key. Provisioning files never hold them: a provisioned source keeps the key made
  in the UI when its file changes.
- **Guessing costs time.** A wrong key counts as a failed login try for the sender's address: after 5, it waits 1 s,
  2 s, 4 s … up to 15 minutes, even with the right key, and a right key starts it over.
- **In a URL** (`?key=`, for devices that can only call one), a key can end up in the logs of proxies and of the
  device itself; send it as `Authorization: Bearer` or the basic-auth password when the device can. UniDash writes
  neither keys nor pushes to its own logs or the audit log; making, replacing and removing a key are audited.
- **Limits.** A body is at most *Largest message*; each source takes *Pushes from devices a second per source*, and
  a log module's lines count against its organization's lines and bytes a second, past which a push gets *429*. A
  run script that doesn't read its pushes holds at most 64 of them and 16 MB, then pushes get *503*. Pushes run the
  source's module as it runs anyway, with its *Runs as*, organization and outbound restrictions.

### 13. Module records (built)

Modules' [records](modules.md#records), rows people edit like a network map's devices, are written through
`/api/feeds/<feed>/records/<table>`:

- **The module** writes its own feed's only: a server source's key its source's feed, whoever it runs as, and an
  agent's token its own copies of modules. Neither reads or writes another feed's records.
- **Users** read them when they may read the feed (its module, in its organization; another organization's answers
  *not found*), and write a table only when it names a `write` action and they may press that action, the same
  check as pressing it. Read-only API tokens can't write. Visitors of a public dashboard neither read nor write them,
  and snapshots hold no way to write them.
- **The audit log** records every write by a user, allowed or not: the table, the key and what changed, values over
  40 bytes by their column alone, so a long secret isn't copied there. The module's own writes aren't recorded.
- **Limits**: tables, columns and their types are fixed by `module.json` and checked on every write, unknown columns
  refused; text is at most 1 KB, JSON 8 KB, a key 1 KB, a batch 1000 changes, a body 1 or 16 MB, a page 5000 rows,
  and each feed keeps at most *Records per feed and table* rows in each table (*Rules*). SQL names only tables and
  columns from `module.json`, checked to be lowercase letters, digits and `_`; every value is a parameter.
- **Forms** ([Forms](modules.md#forms)) write through the same API in the viewer's browser, with the same checks:
  they add no way in of their own. Their pickers read only what the viewer may already read (`/api/feeds`, a feed's
  latest message, on-call's chains).
- **The scheduler** keeps its rules in records: whoever may write its `rules` table makes it press whatever its *Runs
  as* user may, so give *Edit rules* only to those who may press those buttons themselves. Silences have a button of
  their own, so whoever is on call may silence without editing rules. New rules count against the organization's
  *Alert rules* limit as they're written (a write past it answers *409*).

### 14. Two-factor login (built)

Optional per user, set up under *Your account*; *Server settings → Login* can require it of admins or of everyone,
an organization of its admins or members, and a users file of one user (`require2fa`).

- **Codes** are RFC 6238 TOTP: HMAC-SHA1, 6 digits, 30-second steps, accepted one step early or late for clocks that
  drift. Each code works once: the last step used is saved with the user in the same state update that checks it,
  and a later code must be of a later step. State updates are one at a time, in a cluster too (PostgreSQL's advisory
  lock, and each update first reads what other instances wrote), so a code used on one instance is refused on all.
- **The secret** is 20 random bytes, shown once while setting up, as text and as a QR code that UniDash draws itself
  (no outside service sees it). After that it's never sent back. It's kept in the state like the server's other
  secrets: plain, in `state.json` (mode 600) or the cluster's database, and in backups (encrypt those).
- **Recovery codes**: ten, 50 random bits each, shown once and kept as SHA-256 hashes; each works once instead of a
  code. New ones replace all the old ones and need a code.
- **Logging in**: a right password answers with a step instead of a session; the session cookie is only set once the
  code is right. So the password's answer does tell that it was right, as with most two-factor logins; the
  password's tries stay slowed as before. The step's ticket is signed with the server's key (shared by a cluster's
  instances), names the user and their password's hash, and lasts 5 minutes; a new password ends it. Wrong codes
  count as failed tries under the same throttle as passwords (per name and address, name, and address), and are in
  the audit log.
- **Requiring it**: those without it are asked to set it up at their next password login, before they get a
  session; the first code finishes both. With *days they may put it off* above 0 they can choose *Later* until that
  many days after their first login once it was required. It can't be turned off by its user while it's required.
- **Trust this device** sets a signed cookie, only sent to `/api/login`, for 30 days. It's signed over the user, the
  password's hash and the secret, so a new password, turning two-factor login off or an admin's reset ends it on
  every device.
- **Turning it off** takes the password and a code (or a recovery code). **An admin's reset** (*Edit* the user → *Reset
  it*, `DELETE /api/users/{name}/2fa`, server admins only) turns it off for a lost phone and is in the audit log.
- **Not covered, on purpose**: single sign-on and a logging-in proxy, whose provider does its own; API tokens, a
  second credential already, made by someone logged in, and revocable (setting up and turning off two-factor login
  refuse them); an agent's token and a source's key. Turning login off (only while the admin is the only user) turns
  it all off.

### 15. Encrypted backups (built)

Downloads and off-site copies can be encrypted with a passphrase (README, *History and backups*). The file's header
names the key derivation, the cipher and their parameters by number, so the setting can change and new algorithms
can be added without old files failing to open; it's bound to every chunk, so changing it fails the file.

- **Key derivation**: Argon2id (default; 64 MiB, 3 passes, 4 lanes: RFC 9106's second choice, 35 ms on a desktop,
  roughly a second on a Raspberry Pi 4 by estimate), scrypt (N 2^16, r 8, p 1: 64 MiB) or PBKDF2-SHA256 (600,000 rounds), with a
  random 16-byte salt per file. Opening a file refuses parameters that would need more than 1 GiB or absurd time,
  so a crafted upload can't exhaust the server.
- **Cipher**: AES-256-GCM (default) or XChaCha20-Poly1305, over 64 KiB chunks, each nonce the chunk's number with
  the last one marked, under a key new for every file. A chunk changed, moved, dropped or cut off fails the whole
  file before anything is restored. A 16-byte check tells a wrong passphrase from a damaged file.
- Files from before the choice (header `v1`) are PBKDF2-SHA256 and AES-256-GCM and open as they always did.

## What's next

1. **With the first remote module**:
   - the session connection
   - the second key
   - the session protections and their settings
   - critical capabilities only over pinned HTTPS
2. **Hardening**:
   - audit log
   - network limits for risky actions
   - per-machine grants
   - panic button
   - token rotation
3. **Ecosystem**:
   - signed modules (built)
   - per-module sandboxing
   - signed catalogs over HTTPS, as another way to fetch the same signed modules

## Open questions

1. What should the first remote module be: a terminal in the browser, a command runner with fixed commands,
   remote desktop, or several of these?
2. Should risky actions be limited to the home network by default, or left open?
