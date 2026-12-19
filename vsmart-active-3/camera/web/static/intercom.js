'use strict';

// A room packet is one 200 ms block of 16 kHz mono PCM after a network-order sequence number.
async function readRoomPackets(response, onPacket) {
  const packet = new Uint8Array(6404);
  const reader = response.body.getReader();
  const streaming = !!onPacket && response.headers.get('X-Camera-Listen-Stream') === '1';
  const limit = streaming ? 10 : 1;
  let used = 0, count = 0;
  try {
    for (;;) {
      const {done, value} = await reader.read();
      if (done) break;
      if (value.length > (limit - count) * packet.length - used) throw new Error('Oversized room audio');
      for (let offset = 0; offset < value.length;) {
        const bytes = Math.min(packet.length - used, value.length - offset);
        packet.set(value.subarray(offset, offset + bytes), used);
        used += bytes;
        offset += bytes;
        if (used === packet.length) {
          count++;
          used = 0;
          if (onPacket) onPacket(new DataView(packet.buffer));
        }
      }
    }
    if (!count || used) throw new Error('Incomplete room audio packet');
    return onPacket ? streaming : new DataView(packet.buffer);
  } catch (error) {
    await reader.cancel().catch(() => {});
    throw error;
  } finally {
    reader.releaseLock();
  }
}

async function postCameraAudio(path, {id, data, signal, keepalive = false, onPacket} = {}) {
  const listening = path.startsWith('listen?');
  const type = listening ? 'application/octet-stream' : 'application/json';
  const headers = {'X-Camera-Request': '1', Accept: type};
  if (listening || path === 'talk/start') headers['X-Camera-Call'] = '1';
  if (listening) headers['X-Camera-Listen-Stream'] = '1';
  if (id) headers['X-Talk-ID'] = id;
  if (data) headers['Content-Type'] = 'application/octet-stream';
  const controller = new AbortController();
  const abort = () => controller.abort();
  if (signal?.aborted) abort();
  signal?.addEventListener('abort', abort, {once: true});
  const timer = setTimeout(abort, 4000);
  try {
    const response = await fetch('/api/audio/' + path, {
      method: 'POST', headers, body: data, signal: controller.signal, keepalive,
      // The default CORS mode keeps the Origin on POSTs under the page's no-referrer policy.
      credentials: 'same-origin', redirect: 'error', cache: 'no-store', referrerPolicy: 'no-referrer',
    });
    if (!response.ok || response.headers.get('Content-Type')?.split(';')[0].trim().toLowerCase() !== type) {
      await response.body?.cancel();
      throw Object.assign(new Error('Camera audio unavailable'), {status: response.status});
    }
    return listening ? await readRoomPackets(response, onPacket) : await response.json();
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', abort);
  }
}

function createCameraIntercom(signInAgain) {
  const button = document.getElementById('audio-call');
  const feedback = document.getElementById('audio-feedback');
  const Context = window.AudioContext || window.webkitAudioContext;
  let unavailable = 'Waiting for the camera.';
  let call = null, finishing = null, notice = '';

  function supportMessage() {
    if (window.isSecureContext === false) {
      return 'Open the camera’s HTTPS address in your browser and trust the camera certificate on this device to call.';
    }
    if (!Context || !navigator.mediaDevices?.getUserMedia || !window.AudioWorkletNode) {
      return 'Open the camera directly in an up-to-date browser to use the microphone.';
    }
    return '';
  }

  function render() {
    const blocked = unavailable || supportMessage();
    button.setAttribute('aria-disabled', String(!!(blocked || finishing)));
    // Keep the active microphone and the End call button visible even when
    // the rest of the controls collapse.
    document.getElementById('intercom-panel').hidden =
      document.getElementById('controls').hidden && !call && !finishing && !notice && !supportMessage();
    button.dataset.active = String(!!call);
    showText(document.getElementById('call-label'), call ? 'End call' : 'Start call');
    const status = call?.sent && call?.heard ? 'Microphone on. You can hear and speak to the room.' : call?.message;
    showText(feedback, blocked || status || notice || (finishing ? 'Ending the call…' : 'Sound is off.'));
  }

  function setAudioSession(type) {
    try {
      if (navigator.audioSession) {
        const previous = navigator.audioSession.type;
        navigator.audioSession.type = type;
        return previous;
      }
    } catch { /* Some embedded browsers restrict audio routing. */ }
  }

  function playPacket(state, packet) {
    const context = state.context;
    if (context.state !== 'running') throw new Error('Playback paused');
    const sequence = packet.getUint32(0, false);
    if (!sequence || sequence === state.after) throw new Error('Invalid room audio sequence');
    state.after = sequence;
    // Limit queued room audio to one second, including the arriving 200 ms block.
    if (state.nextTime - context.currentTime >= 0.8) return;
    const buffer = context.createBuffer(1, 3200, 16000);
    const samples = buffer.getChannelData(0);
    for (let i = 0; i < samples.length; i++) samples[i] = packet.getInt16(4 + i * 2, true) / 32768;
    const source = context.createBufferSource();
    source.buffer = buffer;
    source.connect(context.destination);
    source.onended = () => { state.sources.delete(source); source.disconnect(); };
    // Two packets of headroom cover the measured Wi-Fi delay when the HTTPS stream renews.
    const start = state.nextTime > context.currentTime ? state.nextTime : context.currentTime + 0.4;
    source.start(start);
    state.sources.add(source);
    state.nextTime = start + buffer.duration;
    if (!state.heard) { state.heard = true; render(); }
  }

  async function pollListen(state) {
    if (call !== state) return;
    try {
      const streaming = await postCameraAudio('listen?after=' + state.after, {
        id: state.id, signal: state.controller.signal,
        onPacket(packet) { if (call === state) playPacket(state, packet); },
      });
      if (call !== state) return;
      const wait = streaming ? 0 : Math.max(30, (state.nextTime - state.context.currentTime - 0.2) * 1000);
      state.pollTimer = setTimeout(() => pollListen(state), wait);
    } catch (error) { failCall(state, error); }
  }

  function stopRemote(id) {
    return postCameraAudio('talk/stop', {id, keepalive: true}).then(reply => reply?.active === false, error => {
      if (error.status === 401 && !unavailable) signInAgain();
      return error.status === 409; // This ID no longer owns the phone.
    });
  }

  function finishCall(state, message = '') {
    if (call !== state) return finishing;
    call = null;
    notice = message;
    clearTimeout(state.setupTimer);
    clearTimeout(state.pollTimer);
    state.controller.abort();
    if (state.node) {
      state.node.onprocessorerror = null;
      state.node.port.onmessage = null;
      state.node.port.close();
      state.node.disconnect();
    }
    state.source?.disconnect();
    state.stream?.getTracks().forEach(track => {
      track.onmute = null;
      track.onunmute = null;
      track.onended = null;
      track.stop();
    });
    for (const source of state.sources) {
      source.onended = null;
      source.stop();
      source.disconnect();
    }
    state.sources.clear();
    if (state.context && state.context.state !== 'closed') {
      state.context.onstatechange = null;
      state.context.close().catch(() => {});
    }
    if (state.previousSession !== undefined) setAudioSession(state.previousSession);

    if (state.startRequest) {
      if (state.startPending) {
        // STOP can arrive before START. Retire the ID now and again after its reply or timeout.
        stopRemote(state.id);
        finishing = state.startRequest.catch(() => {}).then(() => stopRemote(state.id));
      } else {
        finishing = stopRemote(state.id);
      }
      finishing = finishing.then(confirmed => {
        finishing = null;
        if (!confirmed && !notice) notice = 'The call ended. Check the camera connection and try again.';
        render();
      });
    }
    render();
    return finishing;
  }

  function failCall(state, error) {
    if (call !== state) return;
    if (error.status === 401) { signInAgain(); return; }
    let message = 'The call ended. Check the camera connection and try again.';
    if (error.name === 'NotAllowedError' || error.name === 'SecurityError') {
      message = 'Allow microphone access for this site in your browser settings. If you see a certificate warning, ask the administrator to install the camera certificate.';
    } else if (error.name === 'NotFoundError') {
      message = 'Connect a microphone to this device, then start the call again.';
    } else if (error.name === 'NotReadableError') {
      message = 'Close other apps using the microphone, then start the call again.';
    } else if (error.status === 409 && !state.connected) {
      state.startRequest = null; // An explicit refusal gave us no ownership to release.
      message = 'Someone else is on a call. Try again in a moment.';
    } else if (error.status === 429) {
      message = 'Room audio is busy. Try the call again in a moment.';
    }
    finishCall(state, message);
  }

  async function sendSpeech(state, blocks) {
    if (call !== state || !state.connected) return;
    try {
      const fresh = blocks.filter(block => state.context.currentTime <= block.freshUntil);
      if (fresh.length) {
        let data = fresh[0].pcm;
        if (fresh.length === 2) {
          const combined = new Uint8Array(data.byteLength + fresh[1].pcm.byteLength);
          combined.set(new Uint8Array(data));
          combined.set(new Uint8Array(fresh[1].pcm), data.byteLength);
          data = combined.buffer;
        }
        const reply = await postCameraAudio('talk/data', {id: state.id, data, signal: state.controller.signal});
        if (call !== state) return;
        if (reply?.active !== true) throw new Error('Camera speaker stopped');
        if (!state.sent) { state.sent = true; render(); }
      }
      state.node.port.postMessage(null);
    } catch (error) { failCall(state, error); }
  }

  function waitForInitialUnmute(track, signal) {
    // Some microphones return a live, muted track while their input powers up.
    return new Promise(resolve => {
      function finish() {
        clearTimeout(timer);
        track.onunmute = null;
        signal.removeEventListener('abort', finish);
        resolve();
      }
      const timer = setTimeout(finish, 2000);
      track.onunmute = finish;
      signal.addEventListener('abort', finish, {once: true});
    });
  }

  async function startCall() {
    const bytes = crypto.getRandomValues(new Uint8Array(8));
    const id = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('');
    const state = {id, controller: new AbortController(), sources: new Set(), nextTime: 0, after: 0,
      message: 'Allow microphone access to start the call.'};
    call = state;
    notice = '';
    render();
    try {
      state.setupTimer = setTimeout(() => finishCall(state, 'Call setup timed out. Start the call again.'), 30000);
      // WebKit needs the audio route and context unlocked in the caller's gesture.
      state.previousSession = setAudioSession('play-and-record');
      state.context = new Context({latencyHint: 'interactive'});
      await state.context.resume();
      if (call !== state) return;
      const stream = await navigator.mediaDevices.getUserMedia({
        audio: {channelCount: 1, echoCancellation: true, noiseSuppression: true}, video: false,
      });
      if (call !== state) { stream.getTracks().forEach(track => track.stop()); return; }
      state.stream = stream;
      const [track] = stream.getAudioTracks();
      if (!track || track.readyState !== 'live') throw new Error('Microphone unavailable');
      const micPaused = () => finishCall(state, 'The microphone is paused. Turn it on in your browser and call again.');
      track.onended = () => finishCall(state, 'The microphone disconnected. The call has ended.');
      if (track.muted) {
        state.message = 'Waiting for the microphone…';
        render();
        await waitForInitialUnmute(track, state.controller.signal);
        if (call !== state) return;
        if (track.muted) { micPaused(); return; }
      }
      track.onmute = micPaused;
      state.message = 'Microphone on. Connecting to the camera…';
      render();
      await state.context.audioWorklet.addModule('/static/pcm-capture.js');
      if (call !== state) return;
      state.source = state.context.createMediaStreamSource(stream);
      state.node = new AudioWorkletNode(state.context, 'camera-pcm-capture', {
        channelCount: 1, channelCountMode: 'explicit', outputChannelCount: [1],
      });
      state.node.onprocessorerror = () => finishCall(state, 'Audio paused. Start the call again.');
      state.node.port.onmessage = event => sendSpeech(state, event.data);
      state.startPending = true;
      state.startRequest = postCameraAudio('talk/start', {id});
      let grant;
      try { grant = await state.startRequest; } finally { state.startPending = false; }
      if (call !== state) return;
      if (grant?.active !== true) throw new Error('Camera did not confirm the call');
      if (state.context.state !== 'running') { finishCall(state, 'Audio paused. Start the call again.'); return; }
      state.connected = true;
      clearTimeout(state.setupTimer);
      state.context.onstatechange = () => {
        if (state.context.state !== 'running') finishCall(state, 'Audio paused. Start the call again.');
      };
      state.source.connect(state.node);
      state.node.connect(state.context.destination); // The microphone worklet produces silence locally.
      pollListen(state);
    } catch (error) { failCall(state, error); }
  }

  function stop() {
    if (call) return finishCall(call);
    return finishing;
  }

  button.addEventListener('click', event => {
    if (!event.isTrusted || button.getAttribute('aria-disabled') === 'true') return;
    if (call) finishCall(call);
    else startCall();
  });
  render();
  return {stop, render, setAvailability(reason) {
    if (reason === unavailable) return;
    unavailable = reason;
    notice = '';
    if (unavailable) stop();
    render();
  }};
}
