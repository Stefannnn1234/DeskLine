// Watches Google Voice's call panel and presses its buttons. When Google
// changes the page, the selectors in this block are what needs updating.
const FIND = {
  answer: ['button[gv-test-id="in-call-pickup-call"]', 'gv-call-response button[aria-label*="Answer" i]', 'gv-incoming-call button[aria-label*="Answer" i]'],
  decline: ['gv-call-response button[gv-test-id="in-call-end-call"]', 'gv-call-response button[aria-label*="Decline" i]', 'gv-incoming-call button[aria-label*="Decline" i]'],
  end: ['button[gv-test-id="in-call-end-call"]', 'gv-in-call button[aria-label*="End call" i]', 'gv-in-call button[aria-label*="Hang up" i]', 'gv-in-call button[aria-label*="Leave call" i]',
    'gv-call-sidebar button[aria-label*="End call" i]', 'gv-call-sidebar button[aria-label*="Hang up" i]', 'gv-call-sidebar button[aria-label*="Leave call" i]'],
  // Used when none of the above match, by what the button says.
  words: { answer: /^(answer|accept)\b/i, decline: /^(decline|reject)\b/i, end: /^(end call|hang up|leave call)\b/i },
  title: ['gv-in-call-remote-party .remote-display-title', 'gv-incoming-call .name'],
  sub: ['gv-in-call-remote-party .remote-display-subtitle', 'gv-in-call-remote-party .phone-number'],
  dialBox: ['gv-make-call-panel input', 'gv-call-sidebar input[placeholder*="number" i]', 'gv-call-sidebar input[aria-label*="number" i]'],
  dialGo: ['gv-make-call-panel button[gv-test-id="new-call-button"]', 'gv-make-call-panel button[aria-label^="Call" i]', 'gv-call-sidebar button[aria-label="Call" i]'],
  confirm: ['mat-dialog-container button', '[role="dialog"] button'],
  app: ['gv-call-sidebar', 'gv-side-nav', '#gvPageRoot'],
};

const visible = (el) => !el.disabled && el.getAttribute('aria-disabled') !== 'true' && el.getClientRects().length > 0;
const button = (list) => { for (const s of list) for (const el of document.querySelectorAll(s)) if (visible(el)) return el; };
const label = (el) => (el.getAttribute('aria-label') || el.textContent || '').trim();
const press = (kind) => button(FIND[kind]) || [...document.querySelectorAll('button, [role="button"]')].find((el) => FIND.words[kind].test(label(el)) && visible(el));
const text = (list) => { for (const s of list) { const t = document.querySelector(s)?.textContent.trim(); if (t) return t; } return ''; };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

let bg = null, audio = null, pc = { live: false, connected: false };
let ringing = false, inCall = false, announced = false, sawEnd = false, inCallAt = 0, goneAt = 0;
let look, ready = null, media = false, answering = 0, dialing = false;

const tell = (m) => { try { bg?.postMessage(m); } catch { /* reconnecting */ } };
const log = (d) => tell({ t: 'log', d });

function check() {
  const now = Date.now();
  const isReady = !!document.querySelector(FIND.app.join(','));
  if (isReady !== ready) {
    ready = isReady;
    clearTimeout(look);
    if (ready) look = setTimeout(inspect, 8000);
    tell({ t: 'status', ready, busy: inCall || ringing || dialing, reason: ready ? 'Signed in' : 'Sign in to Google Voice in its window' });
  }
  if (!ready) return;

  notices();
  const pick = press('answer');
  if (pick && !ringing) {
    ringing = true;
    tell({ t: 'incoming', title: text(FIND.title), sub: text(FIND.sub) });
  } else if (!pick && ringing) {
    ringing = false;
    if (!answering) tell({ t: 'incoming_end' });
  }

  const end = !pick && press('end');
  if (end) sawEnd = true;
  const busy = !!end || (!pick && !sawEnd && pc.connected);
  if (busy) {
    goneAt = 0;
    if (!inCall) { inCall = true; inCallAt = now; }
    // Wait for real audio, but don't let a missed event hold up the call.
    if (!announced && ((pc.connected && media) || now - inCallAt > 5000)) {
      announced = true; answering = 0; dialing = false;
      tell({ t: 'active', title: text(FIND.title) });
    }
  } else if (inCall) {
    goneAt ||= now;
    if (now - goneAt > 700) {
      if (announced) tell({ t: 'ended' });
      else tell({ t: 'failed', reason: 'the call ended before it connected' });
      reset();
    }
  }
}

// Pass on Google's own warnings (microphone, sound, do not disturb), once each.
const seen = new Set();
function notices() {
  for (const el of document.querySelectorAll('[role="alert"], [role="status"], mat-snack-bar-container, gv-banner, [class*="banner"]')) {
    const t = el.textContent.replace(/\s+/g, ' ').replace(/\d/g, '#').trim();
    if (t.length > 8 && t.length < 220 && !seen.has(t) && /microphone|speaker|browser|sound|disturb|permission|connect|offline|unavailable/i.test(t) && el.getClientRects().length) {
      seen.add(t);
      log(`Google Voice says: ${t}`);
    }
  }
}

// Describes the page for the log: element names only, no names or numbers.
async function inspect() {
  const has = (l) => l.some((s) => document.querySelector(s));
  const mic = await navigator.permissions.query({ name: 'microphone' }).then((p) => p.state, () => '?');
  const tags = [...new Set([...document.querySelectorAll('*')].map((e) => e.localName).filter((n) => n.startsWith('gv-') && /call|dial|phone|disturb/.test(n)))];
  const ids = [...new Set([...document.querySelectorAll('button[gv-test-id]')].map((e) => e.getAttribute('gv-test-id')))].filter((n) => /call|dial/.test(n));
  log(`check: dial box ${has(FIND.dialBox) ? 'found' : 'NOT found'}, microphone ${mic}, notifications ${Notification.permission}, call connection ${pc.live ? 'open' : 'none'}`);
  log(`check: page parts ${tags.slice(0, 30).join(' ') || 'none'}; buttons ${ids.slice(0, 20).join(' ') || 'none'}`);
}

function reset() { inCall = announced = sawEnd = media = dialing = false; answering = goneAt = 0; }

async function until(f, ms) {
  for (const stop = Date.now() + ms; Date.now() < stop; await sleep(100)) { const v = f(); if (v) return v; }
}

async function dial(number, reloaded) {
  if (inCall || ringing) return tell({ t: 'failed', reason: 'Google Voice is already in a call' });
  dialing = true;
  if (!reloaded) {
    const box = button(FIND.dialBox);
    if (box) {
      box.focus();
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(box, number);
      box.dispatchEvent(new InputEvent('input', { bubbles: true, data: number, inputType: 'insertText' }));
      const go = await until(() => button(FIND.dialGo), 1500);
      if (!dialing) return;
      if (go) {
        go.click();
        if (!(await until(() => inCall || !dialing, 10000))) { dialing = false; tell({ t: 'failed', reason: 'pressing Call did nothing' }); }
        return;
      }
    }
    // Google's documented click-to-call link. This reloads the page.
    log('dial pad not found, using the call link');
    sessionStorage.setItem('deskline-dial', JSON.stringify({ number, at: Date.now() }));
    const user = location.pathname.match(/^\/u\/\d+/)?.[0] ?? '/u/0';
    location.href = `${user}/calls?a=nc,${encodeURIComponent(number)}`;
    return;
  }
  let pressed = false;
  const ok = await until(() => {
    if (inCall || !dialing) return true;
    const b = !pressed && [...document.querySelectorAll(FIND.confirm.join(','))].find((el) => visible(el) && /^(call|\W*call)$/i.test(el.textContent.trim()));
    const go = b || (!pressed && button(FIND.dialBox)?.value && button(FIND.dialGo));
    if (go) { pressed = true; go.click(); }
  }, 15000);
  if (!ok) { dialing = false; tell({ t: 'failed', reason: 'the call link did nothing' }); }
}

function onApp(m) {
  switch (m.t) {
    case 'audio': {
      const b = Uint8Array.from(atob(m.b), (c) => c.charCodeAt(0));
      const pcm = new Int16Array(b.buffer);
      return audio.postMessage({ t: 'audio', pcm }, [pcm.buffer]);
    }
    case 'app': audio.postMessage(m); if (m.on) { ready = null; ringing = false; } return check();
    case 'tick': return check();
    case 'dtmf': return audio.postMessage(m);
    case 'dial': return dial(m.number, false);
    case 'answer': {
      const b = press('answer');
      if (!b) return tell({ t: 'failed', reason: 'the caller already hung up' });
      answering = Date.now();
      return b.click();
    }
    case 'decline': return press('decline')?.click();
    case 'inspect': return inspect();
    case 'hangup':
      // The call may not have appeared yet, so keep looking briefly.
      sessionStorage.removeItem('deskline-dial');
      dialing = false;
      until(() => { const b = press('end'); b?.click(); return b; }, 6000);
  }
}

function connect() {
  bg = chrome.runtime.connect();
  bg.onMessage.addListener(onApp);
  bg.onDisconnect.addListener(() => { bg = null; setTimeout(connect, 500); });
  ready = null;
}

const ch = new MessageChannel();
audio = ch.port1;
audio.onmessage = ({ data: m }) => {
  if (m.t === 'audio') {
    if (announced) tell({ t: 'audio', b: btoa(String.fromCharCode(...new Uint8Array(m.pcm.buffer))) });
  } else if (m.t === 'pc') { pc = m; check(); }
  else if (m.t === 'media') { media = true; check(); }
  else if (m.t !== 'hello') tell(m);
};
window.postMessage('deskline-port', location.origin, [ch.port2]);

connect();
let last = 0;
new MutationObserver(() => { const n = Date.now(); if (n - last > 60) { last = n; check(); } }).observe(document, { childList: true, subtree: true, attributes: true, attributeFilter: ['disabled', 'aria-label', 'class'] });
setInterval(check, 500);
document.addEventListener('DOMContentLoaded', () => {
  const p = JSON.parse(sessionStorage.getItem('deskline-dial') || 'null');
  sessionStorage.removeItem('deskline-dial');
  if (p && Date.now() - p.at < 20000) dial(p.number, true);
});
