// Settings sections for backups and the availability log.
import { h, addStyle, api, attempt, toast, modal, buttons, field, cancel, bytes } from '/static/app.js';

addStyle(`
.bk-form [hidden] { display: none; }
.bk-amount { display: grid; grid-template-columns: 1fr 1fr; gap: 0.5rem; }
.bk-events { max-height: 18rem; overflow: auto; border: 1px solid var(--line); border-radius: 8px; }
.bk-events table { width: 100%; border-collapse: collapse; font-size: 0.85rem; }
.bk-events th, .bk-events td { padding: 0.25rem 0.6rem; text-align: left; white-space: nowrap; border-bottom: 1px solid var(--line); }
.bk-events th { position: sticky; top: 0; background: var(--panel); font-weight: 600; }
.bk-events td:last-child { white-space: normal; overflow-wrap: anywhere; }
.bk-events tr:last-child td { border-bottom: 0; }
.bk-warn { padding: 0.5rem 0.75rem; border-left: 3px solid var(--bad, #c0392b); background: var(--panel); border-radius: 4px; }
`);

const when = t => new Date(t * 1000).toLocaleString();
const machine = who => who === 'server' ? 'This server' : who;
const REASONS = { auto: 'Scheduled', manual: 'Manual', 'before-restore': 'Before a restore', uploaded: 'Uploaded', offsite: 'From off-site' };
const ENC_MAGIC = 'unidash-encrypted-backup-v'; // then the format's number: 1, 2

// download saves a backup as one file; the server names it, and encrypts it when encryption is on.
function download(b) {
  const a = h('a', { href: `/api/backups/${encodeURIComponent(b.name)}/download`, download: '', hidden: true });
  document.body.append(a);
  a.click();
  a.remove();
}

// upload sends a backup file, asking for its passphrase first when it's encrypted.
function upload(s, fill) {
  const pick = h('input', { type: 'file', accept: '.gz,.enc,application/gzip,application/octet-stream', hidden: true });
  pick.addEventListener('change', async () => {
    const file = pick.files[0];
    pick.remove();
    if (!file) return;
    const send = async passphrase => {
      const r = await fetch('/api/backups/upload', { method: 'POST', body: file,
        headers: { 'Content-Type': 'application/octet-stream', ...(passphrase ? { 'X-Backup-Passphrase': passphrase } : {}) } });
      if (!r.ok) throw new Error((await r.text()).trim() || r.statusText);
      return r.json();
    };
    const done = b => { toast(`Backup uploaded: restore it from the list (${when(b.time)})`); fill(); };
    if (!/^unidash-encrypted-backup-v\d+\n/.test(await file.slice(0, ENC_MAGIC.length + 3).text())) {
      toast('Uploading ' + file.name + '…');
      const b = await attempt(() => send(''));
      return b && done(b);
    }
    const pass = h('input', { type: 'password', autocomplete: 'off', required: !s.encryption.hasPassphrase,
      placeholder: s.encryption.hasPassphrase ? 'Leave empty to use the saved one' : '' });
    const ok = h('button', { class: 'primary' }, 'Upload');
    const d = modal('Upload an encrypted backup',
      h('form', {
        onsubmit: async e => {
          e.preventDefault();
          ok.disabled = true;
          const b = await attempt(() => send(pass.value));
          if (!b) return (ok.disabled = false);
          d.close();
          done(b);
        },
      }, field('Passphrase', pass, 'The one it was encrypted with.'), buttons(cancel(() => d), ok)));
  });
  document.body.append(pick);
  pick.click();
}

// amount is a number and a unit select under one label, shown in the largest unit that fits; secs() reads it back.
function amount(label, secs, units, min, hint) {
  const [, u] = units.findLast(([, s]) => secs % s === 0) || units[0];
  const num = h('input', { type: 'number', min, step: 'any', required: true, value: secs / u });
  const unit = h('select', { 'aria-label': label + ' (unit)' }, units.map(([name, s]) => h('option', { value: s, selected: s === u }, name)));
  const el = h('label', {}, h('span', {}, label), h('div', { class: 'bk-amount' }, num, unit), hint && h('small', {}, hint));
  el.secs = () => Math.round(num.value * unit.value);
  return el;
}

export async function backupsSection(fill) {
  const { settings: s, backups, next } = await api('/backups');
  const enabled = h('input', { type: 'checkbox', checked: s.enabled });
  const every = h('select', { onchange: () => sync() }, [['daily', 'Daily'], ['weekly', 'Weekly'], ['monthly', 'Monthly'], ['custom', 'Every…']]
    .map(([v, t]) => h('option', { value: v, selected: s.every === v }, t)));
  // min 1 of the smallest unit (minutes) keeps the interval at 60 seconds or more
  const interval = amount('Back up every', s.interval || 3600, [['minutes', 60], ['hours', 3600], ['days', 86400]], 1);
  const sync = () => {
    interval.hidden = every.value !== 'custom';
    for (const i of interval.querySelectorAll('input, select')) i.disabled = interval.hidden; // so hidden inputs skip validation
  };
  sync();
  const maxAge = amount('Delete backups older than', s.maxAge, [['days', 86400], ['weeks', 604800], ['months (30 days)', 2592000]], 0, '0 means never.');
  const limit = h('input', { type: 'number', min: 0, step: 1, required: true, value: s.limit });
  const nextLine = h('p', { class: 'hint' });
  const showNext = n => (nextLine.textContent = n ? 'Next scheduled backup: ' + when(n) : 'No backup is scheduled.');
  showNext(next);
  const now = h('button', {
    onclick: async () => {
      now.disabled = true;
      if (await attempt(() => api('/backups', { method: 'POST' }), 'Backup made') !== undefined) return fill();
      now.disabled = false;
    },
  }, 'Back up now');
  return h('section', {}, h('h3', {}, 'Backups'),
    h('p', { class: 'hint' }, 'Each backup holds the log history, the availability log and the settings (users, dashboards, sources, agents and the server\'s HTTPS key). They are stored on this server: download them, or copy them off-site below, to survive losing it.'),
    h('form', {
      class: 'bk-form', 'data-setting': 'backup',
      onsubmit: e => {
        e.preventDefault();
        const body = { enabled: enabled.checked, every: every.value, interval: interval.hidden ? 0 : interval.secs(), maxAge: maxAge.secs(), limit: +limit.value };
        attempt(async () => {
          await api('/backups/settings', { method: 'PUT', body });
          showNext((await api('/backups')).next);
        }, 'Backup settings saved');
      },
    },
    h('label', { class: 'check' }, enabled, 'Back up automatically'),
    field('Frequency', every),
    interval,
    maxAge,
    field('Keep at most this many backups', limit, '0 means no limit. When the limit is reached, a new backup replaces the oldest one.'),
    buttons(h('button', { class: 'primary' }, 'Save backup settings'))),
    nextLine,
    backups.length
      ? h('ul', { class: 'list' }, backups.map(b => h('li', {},
        h('span', {}, when(b.time), ' ', h('small', {}, `${REASONS[b.reason] || b.reason} · ${bytes(b.size)}`)),
        h('span', {},
          h('button', { 'aria-label': 'Download the backup from ' + when(b.time), onclick: () => download(b) }, 'Download'), ' ',
          h('button', { 'aria-label': 'Restore the backup from ' + when(b.time), onclick: () => restoreDialog(b, fill) }, 'Restore')))))
      : h('p', { class: 'hint' }, 'No backups yet.'),
    h('div', {}, now, ' ', h('button', { onclick: () => upload(s, fill) }, 'Upload a backup…')),
    encryptionPart(s.encryption),
    offsitePart(s, fill));
}

// encryptionPart: a passphrase for downloads and off-site copies. Off by default.
function encryptionPart(e) {
  const on = h('input', { type: 'checkbox', checked: e.enabled, onchange: () => sync() });
  const pass = h('input', { type: 'password', autocomplete: 'new-password', minlength: 12,
    placeholder: e.hasPassphrase ? 'Saved; leave empty to keep it' : '' });
  const again = h('input', { type: 'password', autocomplete: 'new-password', placeholder: e.hasPassphrase ? 'Saved; leave empty to keep it' : '' });
  const pick = (v, opts) => h('select', {}, opts.map(([value, label]) => h('option', { value, selected: value === v }, label)));
  const kdf = pick(e.kdf, [['argon2id', 'Argon2id (64 MiB, 3 passes)'], ['scrypt', 'scrypt (64 MiB)'], ['pbkdf2-sha256', 'PBKDF2-SHA256 (600,000 rounds)']]);
  const ciph = pick(e.cipher, [['aes-256-gcm', 'AES-256-GCM'], ['xchacha20-poly1305', 'XChaCha20-Poly1305']]);
  const box = h('div', {}, field('Passphrase', pass, 'At least 12 characters. Never shown again.'), field('Passphrase again', again),
    field('Key derivation', kdf, 'How the key is made from the passphrase, slowly on purpose so guessing is slow. Argon2id and scrypt also need much memory, which slows guessing on graphics cards.'),
    field('Cipher', ciph, 'Both are strong. XChaCha20-Poly1305 is faster on processors without AES instructions, like older Raspberry Pis.'));
  const sync = () => {
    box.hidden = !on.checked;
    pass.required = on.checked && !e.hasPassphrase;
  };
  sync();
  return h('form', {
    class: 'bk-form', 'data-setting': 'backup',
    onsubmit: ev => {
      ev.preventDefault();
      if (pass.value !== again.value) return toast('The two passphrases differ', true);
      attempt(async () => {
        await api('/backups/encryption', { method: 'PUT', body: { enabled: on.checked, passphrase: on.checked ? pass.value : '', kdf: kdf.value, cipher: ciph.value } });
        e.enabled = on.checked;
        e.hasPassphrase = on.checked && (e.hasPassphrase || !!pass.value);
        pass.value = again.value = '';
        pass.placeholder = again.placeholder = e.hasPassphrase ? 'Saved; leave empty to keep it' : '';
        sync();
      }, on.checked ? 'Encryption on: downloads and off-site copies are encrypted' : 'Encryption off');
    },
  }, h('fieldset', {}, h('legend', {}, 'Encryption'),
    h('p', { class: 'hint' }, 'Off by default: downloads and off-site copies are plain .tar.gz files. On, they are encrypted with this passphrase; backups on this server stay as they are. The file names the algorithms it was made with, so a change here applies to new files and older ones still open. A plain backup can always be uploaded and restored.'),
    h('label', { class: 'check' }, on, 'Encrypt downloads and off-site copies'),
    box,
    h('p', { class: 'bk-warn', role: 'note' }, h('strong', {}, 'Losing the passphrase loses these backups. '),
      'Nothing can open an encrypted backup without it, not this server and not anyone else. Keep it somewhere other than this server, like a password manager. A new passphrase applies to new files; older ones still need the passphrase they were made with. Turning encryption off forgets it.'),
    buttons(h('button', { class: 'primary' }, 'Save encryption'))));
}

// offsitePart: a copy of each new backup in an S3-compatible bucket, and the copies there.
function offsitePart(s, fill) {
  const o = s.offsite;
  const text = (v, attrs) => h('input', { value: v ?? '', ...attrs });
  const on = h('input', { type: 'checkbox', checked: o.enabled }), pathStyle = h('input', { type: 'checkbox', checked: o.pathStyle });
  const endpoint = text(o.endpoint, { placeholder: 'https://s3.eu-west-1.amazonaws.com' }), region = text(o.region, { placeholder: 'us-east-1' });
  const bucket = text(o.bucket), prefix = text(o.prefix, { placeholder: 'unidash-backups/' });
  const kept = o.hasKeys ? 'Saved; leave empty to keep it' : '';
  const access = text('', { placeholder: kept, autocomplete: 'off' }), secret = text('', { type: 'password', placeholder: kept, autocomplete: 'new-password' });
  const limit = h('input', { type: 'number', min: 0, step: 1, required: true, value: o.limit || 0 });
  const maxAge = amount('Delete copies older than', o.maxAge || 0, [['days', 86400], ['weeks', 604800], ['months (30 days)', 2592000]], 0, '0 means never. The newest copy is always kept.');
  const body = () => ({ enabled: on.checked, endpoint: endpoint.value.trim(), region: region.value.trim(), bucket: bucket.value.trim(),
    prefix: prefix.value.trim(), pathStyle: pathStyle.checked, accessKey: access.value.trim(), secretKey: secret.value,
    limit: +limit.value, maxAge: maxAge.secs() });
  const status = h('p', { class: 'hint' }), list = h('div', {});
  const load = async () => {
    if (!o.endpoint || !o.bucket) return list.replaceChildren();
    status.textContent = 'Looking in the bucket…';
    const r = await attempt(() => api('/backups/offsite'));
    if (!r) return (status.textContent = '');
    const st = r.status;
    status.textContent = [st.busy && 'Copying now.', st.last && `Last copied: ${st.last}.`, st.lastOk && `Copying last worked ${when(st.lastOk)}.`,
      st.error && `Last try failed ${when(st.errorAt)}: ${st.error}`, r.error && `The bucket can't be listed: ${r.error}`].filter(Boolean).join(' ') || 'Nothing copied yet.';
    list.replaceChildren(r.backups.length
      ? h('ul', { class: 'list' }, r.backups.map(b => h('li', {},
        h('span', {}, when(b.time), ' ', h('small', {}, `${REASONS[b.reason] || b.reason} · ${bytes(b.size)}${b.encrypted ? ' · encrypted' : ''}`)),
        h('button', { 'aria-label': 'Restore the off-site copy from ' + when(b.time), onclick: () => restoreDialog({ ...b, settings: true }, fill, s.encryption) }, 'Restore'))))
      : h('p', { class: 'hint' }, 'No copies in the bucket yet.'));
  };
  load();
  return h('form', {
    class: 'bk-form', 'data-setting': 'backup',
    onsubmit: async e => {
      e.preventDefault();
      if (await attempt(() => api('/backups/offsite', { method: 'PUT', body: body() }), 'Off-site settings saved') === undefined) return;
      Object.assign(o, body(), { hasKeys: o.hasKeys || !!(access.value && secret.value) });
      access.value = secret.value = '';
      setTimeout(load, 1500); // the first copy may have started
    },
  }, h('fieldset', {}, h('legend', {}, 'Off-site copies'),
    h('p', { class: 'hint' }, 'After each backup, scheduled or made by hand, the newest one is copied to an S3-compatible bucket: AWS S3, MinIO, Garage, Ceph, Backblaze B2 or Cloudflare R2. A copy that fails is tried again, after a minute and then waiting longer each time.'),
    h('label', { class: 'check' }, on, 'Copy backups to the bucket'),
    field('Endpoint', endpoint, 'Like https://s3.eu-west-1.amazonaws.com, https://s3.us-west-004.backblazeb2.com or http://nas:9000.'),
    field('Region', region, 'Empty means us-east-1. R2 uses auto, Garage uses garage.'),
    field('Bucket', bucket),
    field('Prefix', prefix, 'Folders the copies go in, ending in /. Empty uses the whole bucket.'),
    h('label', { class: 'check' }, pathStyle, 'Path-style addresses (endpoint/bucket), as Garage, MinIO and Ceph usually want; always used for an IP address'),
    field('Access key', access),
    field('Secret key', secret, 'Never shown again. A new endpoint needs both keys again.'),
    field('Keep at most this many copies in the bucket', limit, '0 means no limit.'),
    maxAge,
    buttons(h('button', {
      type: 'button',
      onclick: () => attempt(() => api('/backups/offsite/test', { method: 'POST', body: body() }), 'Connected: UniDash can write, read, list and delete in the bucket'),
    }, 'Test connection'), h('button', { class: 'primary' }, 'Save off-site copies')),
    h('h4', {}, 'Off-site backups'), status, list));
}

// restoreDialog restores a backup on this server, or with enc (the encryption settings) a copy in the bucket,
// which is downloaded into the list first.
function restoreDialog(b, fill, enc) {
  const pass = enc && b.encrypted && h('input', { type: 'password', autocomplete: 'off', required: !enc.hasPassphrase,
    placeholder: enc.hasPassphrase ? 'Leave empty to use the saved one' : '' });
  const withSettings = h('input', { type: 'checkbox' });
  const ok = h('button', {
    class: 'primary',
    onclick: async () => {
      ok.disabled = true;
      const settings = withSettings.checked;
      if (pass && !pass.reportValidity()) return (ok.disabled = false);
      const r = await attempt(async () => {
        const name = enc
          ? (await api(`/backups/offsite/${encodeURIComponent(b.file)}/import`, { method: 'POST', body: { passphrase: pass ? pass.value : '' } })).name
          : b.name;
        return api(`/backups/${encodeURIComponent(name)}/restore`, { method: 'POST', body: { settings } });
      });
      if (r === undefined) return (ok.disabled = false);
      if (!r?.restart) {
        toast('Backup restored');
        d.close();
        return fill();
      }
      d.replaceChildren(h('h2', {}, 'Restarting'), h('p', {}, 'Settings restored. The server is restarting to load them; this page reloads when it is back.'));
      await new Promise(ok => setTimeout(ok, 1500));
      for (let i = 0; i < 60; i++) { // wait up to a minute for the server to answer again
        if (await fetch('/api/me').then(r => r.ok, () => false)) break;
        await new Promise(ok => setTimeout(ok, 1000));
      }
      location.reload();
    },
  }, 'Restore');
  const d = modal(enc ? 'Restore an off-site backup' : 'Restore a backup',
    enc && h('p', {}, 'The copy is downloaded from the bucket and checked first; it then stays in the list of backups on this server.'),
    pass && field('Passphrase', pass, 'The one this copy was encrypted with.'),
    h('p', {}, `The current log data (log history and the availability log) is replaced by the backup from ${when(b.time)}.`),
    b.settings
      ? [h('label', { class: 'check' }, withSettings, 'Also restore the settings'),
        h('p', { class: 'hint' }, 'Users, dashboards, sources, agents, rules and the rest go back to how they were then; devices signed in now stay signed in, if their user existed then. Agents added since stop connecting. The server restarts.')]
      : h('p', { class: 'hint' }, 'This backup has only log data: it was made before settings were backed up.'),
    h('p', { class: 'hint' }, 'A backup of the current data and settings is made first, so you can undo this by restoring that one. Dashboards that are open reload.'),
    buttons(cancel(() => d), ok));
}

export async function availabilitySection() {
  const STEP = 200, MAX = 5000;
  let limit = STEP, seq = 0;
  const { machines, events } = await api('/availability?limit=' + STEP);
  const who = h('select', { onchange: () => { limit = STEP; load(); } },
    h('option', { value: '' }, 'All machines'), machines.map(m => h('option', { value: m.who }, machine(m.who))));
  const rows = h('tbody');
  const more = h('button', { onclick: () => { limit = Math.min(limit * 5, MAX); load(); } }, 'Show more');
  const show = list => {
    rows.replaceChildren(...list.map(e => h('tr', {},
      h('td', {}, when(e.t)), h('td', {}, machine(e.who)), h('td', {}, e.up ? 'Online' : 'Offline'), h('td', {}, e.note))));
    if (!list.length) rows.append(h('tr', {}, h('td', { colspan: 4 }, 'No events yet.')));
    more.hidden = list.length < limit || limit >= MAX;
  };
  const load = async () => {
    const n = ++seq; // a slower earlier response must not overwrite a newer one
    const q = new URLSearchParams(who.value ? { who: who.value, limit } : { limit });
    const r = await attempt(() => api('/availability?' + q));
    if (r && n === seq) show(r.events);
  };
  show(events);
  return h('section', {}, h('h3', {}, 'Availability'),
    h('p', { class: 'hint' }, 'When this server and each agent were online, and when they stopped or were turned off.'),
    h('ul', { class: 'list' }, machines.map(m => h('li', {}, h('span', {},
      h('i', { class: 'dot' + (m.up ? ' on' : '') }), machine(m.who), ' ',
      h('small', {}, m.since ? `${m.up ? 'Online' : 'Offline'} since ${when(m.since)}` : 'never seen', m.note && ' · ' + m.note))))),
    field('Events for', who),
    h('div', { class: 'bk-events', role: 'region', 'aria-label': 'Availability events', tabindex: 0 },
      h('table', {},
        h('thead', {}, h('tr', {}, ['Time', 'Machine', 'State', 'Note'].map(t => h('th', { scope: 'col' }, t)))),
        rows)),
    h('div', {}, more));
}
