if (location.hash === '#deskline') (async () => {
  const port = chrome.runtime.connect({ name: 'player' });
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  let v, on = false, tries = 0;
  const showing = () => !!document.querySelector('.html5-video-player.ad-showing, .html5-video-player.ad-interrupting');
  while (!on) {
    await sleep(100);
    v = document.querySelector('video.html5-main-video, video');
    if (!v) continue;
    if (showing()) { document.querySelector('.ytp-skip-ad-button, .ytp-ad-skip-button-modern, .ytp-ad-skip-button')?.click(); continue; }
    if (v.paused) {
      // Give the page a moment to start by itself, then press its button.
      if (++tries % 20 === 0) document.querySelector('.ytp-large-play-button')?.click();
      else if (v.currentSrc) v.play().catch(() => {});
      continue;
    }
    on = v.readyState > 2 && v.currentTime > 0;
  }
  v.currentTime = 0;
  v.muted = false; v.volume = 1;
  v.addEventListener('ended', () => { if (!showing()) port.postMessage({ t: 'played' }); });
  const track = v.captureStream().getAudioTracks()[0];
  const reader = new MediaStreamTrackProcessor({ track }).readable.getReader();
  let out = new Int16Array(160), n = 0, sum = 0, count = 0, phase = 0, told = false;
  for (;;) {
    const { value: a, done } = await reader.read();
    if (done) return;
    const x = new Float32Array(a.numberOfFrames), step = a.sampleRate / 8000;
    a.copyTo(x, { planeIndex: 0, format: 'f32-planar' });
    a.close();
    if (showing()) continue;
    if (!told) { told = true; port.postMessage({ t: 'playing' }); }
    for (const s of x) {
      sum += s; count++;
      if (++phase < step) continue;
      phase -= step;
      out[n++] = Math.max(-1, Math.min(1, sum / count)) * 28000;
      sum = count = 0;
      if (n === 160) { port.postMessage({ t: 'audio', b: btoa(String.fromCharCode(...new Uint8Array(out.buffer))) }); n = 0; }
    }
  }
})();
