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
| Signed modules, publishers trusted in the local policy, roll-outs and agent updates checked on each machine | built |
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

### 2. Local policy (built)

A root-owned file, `/etc/unidash/policy.json`, lists the modules approved on that machine, each with its
version, capabilities and a SHA-256 hash of all its files. It applies to whatever runs there: server, agent,
or both.

- **Nobody edits it by hand.** `sudo unidash module install FOLDER` shows what the module can do and what it
  needs, flagging new capabilities on an update, asks, installs it and rebuilds its entry. `install.sh`
  does the same for module folders put next to it, and turns the policy on on a fresh install.
  `sudo unidash policy update` approves everything installed as it is now.
- **A module that isn't approved, or whose files changed since, is blocked**: it doesn't run, its actions
  fail, and its widgets and the agent's settings say why. "blocked" is a module status alongside active,
  idle, crashed and disabled.
- **Off switch:** `sudo unidash policy off` (and `on`). Off, every installed module runs, as before.
- No policy file at all (running from a source folder, say) means no checks. An unreadable one blocks every
  module.

What it protects against: a module changed or dropped in by anything other than root's install command, and
a server or module trying to make a machine run something its owner never approved. It can't protect against
root installing a malicious module, which is what signing (7) is for.

- **Trusted publishers** (`"trust"`, `sudo unidash policy trust -publisher NAME KEY`): a module whose signature by one
  of those keys holds runs without its own approval. See 7.
- **Agent updates** (`"updates": "server"`, `sudo unidash policy updates server`; off by default): whether the agent
  takes new versions of itself that the server offers. See 7.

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
never sent to browsers. Planned on top: entries in each agent's own journal, and remote session starts and ends.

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
- **Later:** a per-module sandbox. For example, a `read` module gets no network and a read-only filesystem.

**What each machine trusts, and why:**

| Machine | Trusts | Not |
|---|---|---|
| Any machine running modules | its own local policy, which only root writes: root's approval of exact files, and the publishers' keys root chose | where a module came from (a catalog's URL, the server), and a catalog's own `catalog.json` |
| The server, for catalogs | git, to fetch; nothing about the result. A pinned key only decides what the catalog page calls *valid* | the repository: it runs nothing from it but what its own policy allows |
| An agent, for a roll-out | the server, to say which module or version to get and to serve the files over the pinned connection | the server, to decide whether it runs: the agent checks the files against its own policy before installing, and again at every start |
| An agent, for its own update | the server's word, over the pinned HTTPS connection, on the binary's size and sha256; root's `"updates": "server"` | plain HTTP (refused), a binary that doesn't run or isn't the offered version, and anything its own user wrote: the root updater reads only root's `agent.env` and policy and asks the server itself |
| An agent, rolling back | the server's word on the version and sha256 it had before (what it said on connecting), and root's `"updates": "server"` | a kept binary with another sha256, or that doesn't run as that version: it stays where it is |
| A cluster's instances | each other's signed requests, for a module or binary whose sum the shared state or roll-out names | a copy whose files don't match that sum; and each instance's own local policy still decides what runs there |

So a compromised server can offer agents a module, but they run it only if a publisher they trust signed it or root
approved it there. It can't make an agent take a version of itself unless root allowed updates on that machine, and
then only a binary the server has; which is why updates are off by default and need the pinned connection. The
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
  user name and groups is kept. The session it ends in is an ordinary login: in the logins list with
  "single sign-on (provider)", in the audit, with failures and their reason.
- **The client secret** is kept in `state.json` like the server's other secrets: plain, in a file only the
  server's user can read (mode 600). It's never sent to a browser (the settings say only that one is saved),
  and changing the issuer drops it, so it can't be sent to another provider. Object storage's access and secret
  key are kept and shown the same way; changing the endpoint drops them. They only ever sign requests (AWS
  Signature Version 4): the secret itself is never sent, not even to the bucket.
- **User names** come from the claim set (default `preferred_username`, else `email`), in lowercase, and must
  be a valid UniDash name (letters, digits, `.`, `_`, `-`, `@`); nothing is rewritten, so two provider names can't
  become one account. An email is refused when the provider says `email_verified: false`. A provider name that
  matches an existing account logs in as that account, admins included: **the provider decides who is who**, so
  use a claim users can't choose themselves, and turn off *Make an account on first login* with providers
  anyone can sign up at (Google, a multi-tenant Entra app); then only accounts made beforehand can log in.
- **Accounts made on first login** have no permissions of their own, only their groups'. When the provider
  sends a groups claim, the user's groups become those (mapped, unknown ones dropped) at every login.
- **Proxy login** believes the user header only from the trusted addresses (CIDRs), straight from the TCP
  connection, never from `X-Forwarded-For`; other requests are treated as if the header weren't there. The same
  list decides whose `X-Forwarded-Host` and `X-Forwarded-Proto` count for the redirect address. A header with
  a name that can't be an account, or no account when making them is off, refuses the request instead of
  falling back to a session. The proxy must overwrite the header on every request (Authelia, Caddy's
  `forward_auth` with `copy_headers`, Traefik's `authResponseHeaders` and oauth2-proxy do), and UniDash's own
  port must not be reachable around it, or the trusted list must not include the addresses that could. Header
  logins carry the proxy's own cookie, so cross-site requests are stopped by the cross-origin protection every
  change already goes through.
- **Passwords for admins only** keeps a way in when the provider is down, while everyone else must use single
  sign-on or the proxy.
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
  request on says its organization, signed with the user it acts for.
- **Limits** hold each organization, and each user, to its share of what comes in, what's kept and how hard it
  queries, and answer with the limit that was hit.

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
  model can at most make it propose something the viewer sees first.
- **Off limits** even as the viewer: logging in and out, passwords, API tokens (which it would see), signed-in
  devices, changing users, its own settings, and the agents' and cluster's own API.
- **The key** is a secret like the others: never sent to browsers (the form says only whether one is saved), from
  `${ENV}` or a file in provisioning, and kept only for the provider and address it was given with.
- **Conversations** (with what the tools answered) are kept in PostgreSQL or in `assistant.sqlite`, readable only by
  the server's user, for as long as the settings say; each is its owner's alone, and they can delete it.
- **Limits**: tokens per question, and a day per user and per organization, counted across a cluster.
- The chat shows the model's text as text, so it can't make the browser load a link or an image.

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
