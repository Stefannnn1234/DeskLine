// Runs inside the Google Voice page. Swaps the PC's microphone for the desk
// phone's audio, and copies the caller's audio out. Does nothing while the
// DeskLine app isn't running.
(() => {
  const RATE = 48000, STEP = 6, SMALL = 160, BIG = SMALL * STEP; // 8 kHz <-> 48 kHz, 20 ms
  let port = null, on = false, clock = 0;
  let heardFromApp;
  // Right after a page load we don't know yet whether the app is running.
  const known = Promise.race([new Promise((r) => { heardFromApp = r; }), new Promise((r) => setTimeout(r, 2500))]);
  const mics = new Set(), calls = new Set();
  const log = (d) => port?.postMessage({ t: 'log', d });

  // One low-pass filter (3.6 kHz) serves both directions.
  const TAPS = 96;
  const lp = Float32Array.from({ length: TAPS }, (_, i) => {
    const x = i - (TAPS - 1) / 2, f = 3600 / RATE;
    return 2 * f * Math.sin(2 * Math.PI * f * x) / (2 * Math.PI * f * x) * (0.54 - 0.46 * Math.cos(2 * Math.PI * i / (TAPS - 1)));
  });

  // ---- phone -> Google ----
  const upHist = new Float32Array(TAPS / STEP - 1 + SMALL);
  function upsample(pcm) {
    const keep = TAPS / STEP - 1, out = new Float32Array(BIG);
    upHist.copyWithin(0, SMALL);
    for (let i = 0; i < SMALL; i++) upHist[keep + i] = pcm[i] / 32768;
    for (let i = 0; i < SMALL; i++) for (let p = 0; p < STEP; p++) {
      let v = 0;
      for (let k = 0; k <= keep; k++) v += upHist[keep + i - k] * lp[k * STEP + p];
      out[i * STEP + p] = v * STEP;
    }
    return out;
  }
  function fromPhone(pcm) {
    const data = upsample(pcm);
    for (const m of mics) {
      if (m.track.readyState === 'ended') { m.writer.close().catch(() => {}); mics.delete(m); continue; }
      if (m.writer.desiredSize < -10) continue;
      m.writer.write(new AudioData({ format: 'f32-planar', sampleRate: RATE, numberOfFrames: BIG, numberOfChannels: 1, timestamp: clock, data })).catch(() => {});
    }
    clock += 20000;
  }
  function phoneMic() {
    const track = new MediaStreamTrackGenerator({ kind: 'audio' });
    const settings = { deviceId: 'default', groupId: 'deskline', sampleRate: RATE, channelCount: 1, echoCancellation: false };
    track.getSettings = () => ({ ...settings });
    track.applyConstraints = async () => {};
    mics.add({ track, writer: track.writable.getWriter() });
    return track;
  }

  // ---- Google -> phone ----
  async function tap(track) {
    const reader = new MediaStreamTrackProcessor({ track }).readable.getReader();
    let hist = new Float32Array(0), pos = 0, step = 0, out = new Int16Array(SMALL), n = 0, first = true;
    for (;;) {
      const { value: a, done } = await reader.read();
      if (done) return;
      const x = new Float32Array(a.numberOfFrames);
      a.copyTo(x, { planeIndex: 0, format: 'f32-planar' });
      if (step !== a.sampleRate / 8000) { step = a.sampleRate / 8000; pos = 0; hist = new Float32Array(0); }
      a.close();
      if (!on || !port) continue;
      if (first) { first = false; port.postMessage({ t: 'media' }); }
      const buf = new Float32Array(hist.length + x.length);
      buf.set(hist); buf.set(x, hist.length);
      const filter = step === STEP;
      const need = filter ? TAPS : 2;
      while (Math.floor(pos) + need <= buf.length) {
        const i = Math.floor(pos);
        let v = 0;
        if (filter) for (let k = 0; k < TAPS; k++) v += buf[i + k] * lp[k];
        else v = buf[i] + (buf[i + 1] - buf[i]) * (pos - i);
        out[n++] = Math.max(-32768, Math.min(32767, v * 32767));
        pos += step;
        if (n === SMALL) { port.postMessage({ t: 'audio', pcm: out }, [out.buffer]); out = new Int16Array(SMALL); n = 0; }
      }
      const used = Math.min(Math.floor(pos), buf.length);
      hist = buf.slice(used); pos -= used;
    }
  }

  // ---- hooks ----
  const live = (pc) => pc.connectionState !== 'closed' && pc.connectionState !== 'failed' && pc.signalingState !== 'closed';
  function report() {
    for (const pc of calls) if (!live(pc)) calls.delete(pc);
    port?.postMessage({ t: 'pc', live: calls.size > 0, connected: [...calls].some((pc) => pc.connectionState === 'connected') });
  }
  const RealPC = window.RTCPeerConnection;
  window.RTCPeerConnection = new Proxy(RealPC, {
    construct(target, args, self) {
      const pc = Reflect.construct(target, args, self);
      calls.add(pc);
      log('Google opened a call connection');
      pc.addEventListener('track', ({ track }) => {
        if (track.kind !== 'audio') return;
        // Chrome only decodes remote audio that is attached to an element.
        const el = new Audio();
        el.muted = true;
        el.srcObject = new MediaStream([track]);
        el.play().catch(() => {});
        track.addEventListener('ended', () => { el.srcObject = null; });
        tap(track.clone()).catch((e) => log('caller audio stopped: ' + e.message));
      });
      for (const ev of ['connectionstatechange', 'signalingstatechange']) pc.addEventListener(ev, report);
      report();
      return pc;
    },
  });
  const close = RealPC.prototype.close;
  RealPC.prototype.close = function () { close.call(this); calls.delete(this); report(); };

  const md = navigator.mediaDevices;
  const gum = md.getUserMedia.bind(md), enumerate = md.enumerateDevices.bind(md);
  md.getUserMedia = async (c) => { await known; return on && c?.audio && !c.video ? new MediaStream([phoneMic()]) : gum(c); };
  md.enumerateDevices = async () => {
    await known;
    const list = await enumerate();
    if (on) for (const kind of ['audioinput', 'audiooutput']) {
      if (!list.some((d) => d.kind === kind)) {
        const d = { kind, deviceId: 'default', groupId: 'deskline', label: 'DeskLine' };
        list.push(Object.create((kind === 'audioinput' ? InputDeviceInfo : MediaDeviceInfo).prototype, Object.fromEntries(Object.entries({ ...d, toJSON: () => d }).map(([k, value]) => [k, { value, enumerable: true }]))));
      }
    }
    return list;
  };
  const query = navigator.permissions.query.bind(navigator.permissions);
  navigator.permissions.query = async (d) => {
    await known;
    const real = await query(d);
    if (!on || d?.name !== 'microphone') return real;
    return new Proxy(real, { get: (t, k) => (k === 'state' || k === 'status' ? 'granted' : typeof t[k] === 'function' ? t[k].bind(t) : t[k]), set: (t, k, v) => { t[k] = v; return true; } });
  };

  function digit(d) {
    for (const pc of calls) for (const s of pc.getSenders()) {
      if (s.dtmf?.canInsertDTMF) { s.dtmf.insertDTMF(s.dtmf.toneBuffer + d, 120, 70); return true; }
    }
    return false;
  }

  window.addEventListener('message', (e) => {
    if (e.source !== window || e.data !== 'deskline-port' || port) return;
    e.stopImmediatePropagation();
    port = e.ports[0];
    port.onmessage = ({ data: m }) => {
      if (m.t === 'audio') fromPhone(m.pcm);
      else if (m.t === 'app') { on = m.on; heardFromApp(); }
      else if (m.t === 'dtmf' && !digit(m.d)) port.postMessage({ t: 'dtmf_inband', d: m.d });
    };
    port.postMessage({ t: 'hello' });
    report();
  }, true);
})();
