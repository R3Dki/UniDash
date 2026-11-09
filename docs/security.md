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
only by the server's own user. Planned on top: entries in each
agent's own journal, and remote session starts and ends.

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

### 7. Module trust

- **Root installs modules.** Already true, and it stays that way.
- **Hash pins** are part of the local policy (built).
- **Later:** signed module bundles for community modules, and a per-module sandbox. For example, a `read`
  module gets no network and a read-only filesystem.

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
   - signed modules
   - per-module sandboxing

## Open questions

1. What should the first remote module be: a terminal in the browser, a command runner with fixed commands,
   remote desktop, or several of these?
2. Should risky actions be limited to the home network by default, or left open?
