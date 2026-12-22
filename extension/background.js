// Relays between the Google Voice tab and the DeskLine app on this computer.
const APP = 'ws://127.0.0.1:47615/ext';
let ws = null;
let config = { mute: true };
let status = { t: 'status', ready: false, reason: 'Open Google Voice and sign in' };
const ports = []; // Google Voice tabs, oldest first; only the first is used

const toApp = (m) => { if (ws?.readyState === 1) ws.send(JSON.stringify(m)); };
const toTab = (m) => ports[0]?.postMessage(m);
const b64 = (buf) => btoa(String.fromCharCode(...new Uint8Array(buf)));
const unb64 = (s) => Uint8Array.from(atob(s), (c) => c.charCodeAt(0));

// The app was updated, so load the extension that came with it. Tried once per
// version, right after connecting, so it can never interrupt calls in a loop.
async function update(version) {
  if ((await chrome.storage.local.get('tried')).tried === version) return;
  await chrome.storage.local.set({ tried: version });
  await chrome.runtime.requestUpdateCheck().catch(() => {});
  setTimeout(() => chrome.runtime.reload(), 2000);
}
chrome.runtime.onUpdateAvailable.addListener(() => chrome.runtime.reload());

function connect() {
  if (ws && ws.readyState < 2) return;
  ws = new WebSocket(APP);
  ws.binaryType = 'arraybuffer';
  ws.onopen = () => { setTimeout(rescue, 5000); toApp(status); toTab({ t: 'app', on: true }); };
  ws.onclose = () => { toTab({ t: 'app', on: false }); setTimeout(connect, 3000); };
  ws.onmessage = ({ data }) => {
    if (typeof data !== 'string') return toTab({ t: 'audio', b: b64(data) });
    const m = JSON.parse(data);
    if (m.t === 'play') return play(m.v);
    if (m.t === 'stop') return stop();
    if (m.t !== 'config') return toTab(m);
    if (m.version !== chrome.runtime.getManifest().version) update(m.version);
    config = m;
    setupTab(ports[0]?.sender.tab.id);
  };
}

let player = null, playing = false;
function stop() {
  playing = false;
  if (player !== null) chrome.windows.remove(player).catch(() => {});
  player = null;
}
// A window of its own: pages in background tabs may not start their media.
async function play(v) {
  stop();
  playing = true;
  const w = await chrome.windows.create({ url: `https://www.youtube.com/watch?v=${v}#deskline`, focused: false, width: 640, height: 480 });
  if (!playing) return void chrome.windows.remove(w.id).catch(() => {});
  player = w.id;
  chrome.tabs.update(w.tabs[0].id, { muted: true, autoDiscardable: false });
}

// After an extension reload, an open Google Voice tab still has the old,
// disconnected script. Refresh it so it can reach us again.
async function rescue() {
  if (ports.length) return;
  for (const t of await chrome.tabs.query({ url: 'https://voice.google.com/*' })) chrome.tabs.reload(t.id);
}

function setupTab(id) {
  if (id !== undefined) chrome.tabs.update(id, { muted: config.mute, autoDiscardable: false }).catch(() => {});
}

function use(port) {
  setupTab(port.sender.tab.id);
  port.postMessage({ t: 'app', on: ws?.readyState === 1 });
}

chrome.runtime.onConnect.addListener((port) => {
  if (port.name === 'player') {
    if (!playing) return port.disconnect();
    port.onMessage.addListener((m) => { if (m.t === 'audio') ws?.send(unb64(m.b)); else toApp(m); });
    return;
  }
  ports.push(port);
  if (ports[0] === port) use(port);
  port.onMessage.addListener((m) => {
    if (ports[0] !== port) return;
    if (m.t === 'audio') { if (ws?.readyState === 1) ws.send(unb64(m.b)); return; }
    if (m.t === 'status') status = m;
    toApp(m);
  });
  port.onDisconnect.addListener(() => {
    const wasActive = ports[0] === port;
    ports.splice(ports.indexOf(port), 1);
    if (!wasActive) return;
    status = { t: 'status', ready: false, reason: 'The Google Voice page is closed or signed out' };
    toApp(status);
    if (ports[0]) use(ports[0]);
  });
  connect();
});

chrome.alarms.create('connect', { periodInMinutes: 0.5 });
chrome.alarms.onAlarm.addListener(connect);
chrome.runtime.onStartup.addListener(connect);
chrome.runtime.onInstalled.addListener(async () => {
  connect();
  // Tabs opened before the extension existed don't have our scripts yet.
  for (const t of await chrome.tabs.query({ url: 'https://voice.google.com/*' })) chrome.tabs.reload(t.id);
});
connect();
