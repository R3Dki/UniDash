// Two-factor login (totp.go): a login's code step, setting it up, and the user's own settings for it. app.js
// imports this file when the login or Your account needs it.
import { h, addStyle, api, attempt, toast, modal, buttons, cancel, field } from '/static/app.js';

addStyle(`
.tf-qr { display: block; margin: 0.5rem auto; width: 220px; height: 220px; background: #fff; border-radius: 6px; }
.tf-key, .tf-codes { user-select: all; overflow-wrap: anywhere; }
.tf-codes { font-size: 1.1rem; columns: 2; }
`);

const codeInput = () => h('input', { autocomplete: 'one-time-code', required: true, maxlength: 12, autocapitalize: 'none', spellcheck: false });

// setupPart is what an authenticator app needs: the QR code UniDash drew, and the key as text.
const setupPart = s => [
  h('p', { class: 'hint' }, 'Scan this with an authenticator app (Aegis, 2FAS, Google Authenticator, 1Password…), or type the key in.'),
  h('img', { class: 'tf-qr', src: 'data:image/svg+xml,' + encodeURIComponent(s.qr), alt: 'QR code with the setup link' }),
  h('p', {}, 'Key: ', h('code', { class: 'tf-key' }, s.secret.match(/.{1,4}/g).join(' ')))];

// showRecovery shows the recovery codes, this once; then runs after it's closed.
export function showRecovery(codes, then) {
  const d = modal('Recovery codes',
    h('p', {}, 'Each one logs you in once instead of a code, if you lose your phone. Keep them somewhere safe, not on this device: they aren’t shown again.'),
    h('pre', { class: 'tf-codes' }, codes.join('\n')),
    buttons(h('button', { type: 'button', onclick: () => navigator.clipboard?.writeText(codes.join('\n')).then(() => toast('Copied')) }, 'Copy'),
      h('button', { type: 'button', class: 'primary', onclick: () => d.close() }, 'I’ve saved them')));
  d.addEventListener('close', () => then?.());
}

// loginStep is a login's second step. s is POST /api/login's answer: { step: 'code' or 'setup', ticket, and for a
// setup secret, qr and maybe skipUntil }. done runs once logged in.
export function loginStep(s, remember, done) {
  const code = codeInput();
  const trust = h('input', { type: 'checkbox' });
  const finish = r => {
    d.close();
    if (r?.recovery) showRecovery(r.recovery, done);
    else done();
  };
  const send = async extra => {
    const r = await attempt(() => api('/login', { method: 'POST', body: { ticket: s.ticket, remember, ...extra } }));
    if (r !== undefined) finish(r);
  };
  const setup = s.step === 'setup';
  const d = modal(setup ? 'Set up two-factor login' : 'Two-factor login', h('form', {
    onsubmit: e => {
      e.preventDefault();
      send({ code: code.value, trust: trust.checked });
    },
  }, setup ? [h('p', {}, 'This server asks for a code from an authenticator app as well as your password.'), setupPart(s), field('Code from the app', code)]
    : field('Code', code, 'From your authenticator app, or one of your recovery codes.'),
  h('label', { class: 'check' }, trust, 'Trust this device for 30 days'),
  buttons(s.skipUntil && h('button', { type: 'button', onclick: () => send({ skip: true }) }, `Later (until ${new Date(s.skipUntil * 1000).toLocaleDateString()})`),
    cancel(() => d), h('button', { class: 'primary' }, setup ? 'Turn on and log in' : 'Log in'))));
  d.classList.add('login');
  code.focus();
}

// manage2FA is Your account → Two-factor login: set it up, or new recovery codes and turning it off.
export async function manage2FA() {
  const st = await attempt(() => api('/me/2fa'));
  if (!st) return;
  if (!st.password) return toast('You log in through single sign-on or a login proxy: two-factor login is your provider’s.', true);
  if (!st.enabled) return setup2FA();
  const code = codeInput(), offCode = codeInput();
  const pw = h('input', { type: 'password', autocomplete: 'current-password', required: true });
  const d = modal('Two-factor login',
    h('p', {}, `On since ${new Date(st.since * 1000).toLocaleDateString()}. ${st.recoveryLeft} recovery code${st.recoveryLeft === 1 ? '' : 's'} left.`),
    h('form', {
      onsubmit: async e => {
        e.preventDefault();
        const r = await attempt(() => api('/me/2fa/recovery', { method: 'POST', body: { code: code.value } }));
        if (!r) return;
        d.close();
        showRecovery(r.recovery);
      },
    }, h('h3', {}, 'New recovery codes'), field('Code', code, 'From your app. The old recovery codes stop working.'),
    buttons(h('button', {}, 'Make new recovery codes'))),
    st.required ? h('p', { class: 'hint' }, 'It’s required on this server, so it can’t be turned off. If you lose your phone and your recovery codes, an administrator can reset it.')
      : h('form', {
        onsubmit: async e => {
          e.preventDefault();
          if (await attempt(() => api('/me/2fa/off', { method: 'POST', body: { password: pw.value, code: offCode.value } }), 'Two-factor login is off') !== undefined) d.close();
        },
      }, h('h3', {}, 'Turn off'), field('Password', pw), field('Code', offCode, 'From your app, or a recovery code.'),
      buttons(h('button', {}, 'Turn off two-factor login'))),
    buttons(h('button', { type: 'button', onclick: () => d.close() }, 'Close')));
}

async function setup2FA() {
  const s = await attempt(() => api('/me/2fa/setup', { method: 'POST' }));
  if (!s) return;
  const code = codeInput();
  const d = modal('Set up two-factor login', h('form', {
    onsubmit: async e => {
      e.preventDefault();
      const r = await attempt(() => api('/me/2fa/confirm', { method: 'POST', body: { code: code.value } }), 'Two-factor login is on');
      if (!r) return;
      d.close();
      showRecovery(r.recovery);
    },
  }, h('p', {}, 'After your password, logging in then asks for a code from an authenticator app on your phone.'), setupPart(s),
  field('Code from the app', code, 'To check it works.'),
  buttons(cancel(() => d), h('button', { class: 'primary' }, 'Turn on'))));
  code.focus();
}
