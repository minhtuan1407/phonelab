const {before, after, test} = require('node:test');
const assert = require('node:assert/strict');
const {setTimeout: delay} = require('node:timers/promises');
const {createServer} = require('node:http');
const {readFile} = require('node:fs/promises');
const {join} = require('node:path');
const {existsSync} = require('node:fs');
const {chromium, firefox, webkit} = require('playwright-core');
const {cameraPage, gate, openControls} = require('./camera-fixture.cjs');

let browser, assets, worklet;
before(async () => {
  // Chromium loads AudioWorklet modules outside Playwright's page request interception.
  worklet = await readFile(join(__dirname, '../web/static/pcm-capture.js'));
  assets = createServer((req, res) => {
    if (req.method === 'GET' && req.url === '/static/pcm-capture.js') {
      res.writeHead(200, {'Content-Type': 'text/javascript'}).end(worklet);
    } else {
      res.writeHead(404).end();
    }
  });
  await new Promise(resolve => assets.listen(0, '127.0.0.1', resolve));
  const executable = process.env.CHROME_BIN ? {executablePath: process.env.CHROME_BIN} : {channel: 'chrome'};
  browser = await chromium.launch({...executable, args: ['--use-fake-device-for-media-stream']});
});
after(async () => {
  await browser?.close();
  if (assets?.listening) await new Promise(resolve => assets.close(resolve));
});

async function intercomPage(t, options, engineBrowser = browser) {
  const fixture = await cameraPage(engineBrowser, t, {origin: 'http://127.0.0.1:' + assets.address().port, ...options});
  const {page, origin} = fixture;
  if (!options?.generatedMic) await page.context().grantPermissions(['microphone'], {origin});
  await page.addInitScript(generatedMic => {
    const audio = window.fixtureAudio = {contexts: [], tracks: [], played: [], starts: [], permissions: 0};
    const Context = window.AudioContext;
    window.AudioContext = class extends Context {
      constructor(...args) { super(...args); audio.contexts.push(this); audio.activated = navigator.userActivation?.isActive; }
    };
    const play = AudioBufferSourceNode.prototype.start;
    AudioBufferSourceNode.prototype.start = function (...args) {
      const b = this.buffer;
      audio.played.push([b.sampleRate, b.length, ...b.getChannelData(0).slice(0, 2)]);
      audio.starts.push(args[0]);
      return play.apply(this, args);
    };
    const mic = navigator.mediaDevices.getUserMedia.bind(navigator.mediaDevices);
    navigator.mediaDevices.getUserMedia = async constraints => {
      audio.permissions++;
      audio.constraints = constraints.audio;
      if (audio.micError) throw new DOMException('Test microphone error', audio.micError);
      let stream;
      if (generatedMic) {
        // A tone uses this engine's actual Web Audio, MediaStream and AudioWorklet, without a host microphone.
        const ctx = audio.contexts[0];
        const source = audio.silent ? ctx.createConstantSource() : ctx.createOscillator();
        if (audio.silent) source.offset.value = 0;
        const output = ctx.createMediaStreamDestination();
        source.connect(output);
        source.start();
        stream = output.stream;
      } else stream = await mic(constraints);
      audio.tracks.push(...stream.getTracks());
      if (audio.defer) await new Promise(resolve => { audio.grant = resolve; });
      return stream;
    };
  }, !!options?.generatedMic);
  return fixture;
}

const requests = (model, suffix) => model.requests.filter(r => r.path === '/api/audio/' + suffix);
const requested = (page, suffix) => page.waitForRequest(r => new URL(r.url()).pathname === '/api/audio/' + suffix);
const button = (page, name) => page.getByRole('button', {name, exact: true});
async function released(page) {
  await page.waitForFunction(() => fixtureAudio.tracks.every(t => t.readyState === 'ended') &&
    fixtureAudio.contexts.every(c => c.state === 'closed'));
}

function pauseMicrophone(page) {
  return page.evaluate(() => {
    // WebKit keeps the site microphone track live when its browser control pauses capture.
    const track = fixtureAudio.tracks[0];
    Object.defineProperty(track, 'muted', {value: true});
    track.dispatchEvent(new Event('mute'));
  });
}

test('a call plays split stream packets before HTTP completion and absorbs a delayed renewal while transmitting', async t => {
  const partial = gate(), finishFirst = gate();
  const cursors = [];
  let stopped = false;
  const server = createServer(async (req, res) => {
    if (req.url === '/static/pcm-capture.js') {
      res.writeHead(200, {'Content-Type': 'text/javascript'}).end(worklet);
      return;
    }
    const cursor = Number(new URL(req.url, 'http://localhost').searchParams.get('after'));
    cursors.push(cursor);
    if (!/^[a-f0-9]{16}$/.test(req.headers['x-talk-id']) || req.headers['x-camera-call'] !== '1' ||
        req.headers['x-camera-listen-stream'] !== '1') { res.writeHead(400).end(); return; }
    await delay(540); // The handset can take over half a second to renew while serving a full-size preview.
    if (res.destroyed) return;
    res.writeHead(200, {'Content-Type':'application/octet-stream', 'X-Camera-Listen-Stream':'1'});
    for (let i = 1; i <= 10; i++) {
      const packet = Buffer.alloc(6404);
      packet.writeUInt32BE(cursor + i);
      packet.writeInt16LE(cursor + i, 4);
      if (cursor === 0 && i === 1) {
        res.write(packet.subarray(0, 71));
        partial.release();
        await finishFirst.promise;
        if (res.destroyed) return;
        res.write(packet.subarray(71));
      } else res.write(packet);
      if (i < 10) await delay(200);
      if (res.destroyed || stopped) return;
    }
    res.end();
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  t.after(() => {
    stopped = true; finishFirst.release();
    return new Promise(resolve => { server.close(resolve); server.closeAllConnections(); });
  });
  const {page, origin, model} = await intercomPage(t, {origin: 'http://127.0.0.1:' + server.address().port});
  await page.route('**/api/audio/listen?*', route => route.continue());
  await openControls(page, origin);
  await button(page, 'Start call').click();
  const progress = await Promise.race([partial.promise.then(() => true), delay(1500, false)]);
  assert.ok(progress, 'the dashboard negotiated incremental room audio');
  assert.equal(await page.evaluate(() => fixtureAudio.played.length), 0);
  finishFirst.release();
  await page.waitForFunction(() => fixtureAudio.played.length === 1);
  assert.deepEqual(cursors, [0]);
  await page.waitForFunction(() => fixtureAudio.played.length >= 12);
  assert.deepEqual(await page.evaluate(() => fixtureAudio.played.slice(0, 12).map(item => item[2] * 32768)),
    Array.from({length: 12}, (_, i) => i + 1));
  const gaps = await page.evaluate(() => fixtureAudio.starts.slice(1, 12).map((at, i) => at - fixtureAudio.starts[i] - 0.2));
  assert.ok(gaps.every(gap => gap < 0.06), 'scheduled audio gaps in seconds: ' + gaps.join(', '));
  assert.deepEqual(cursors, [0, 10]);
  assert.ok(requests(model, 'talk/data').length > 5);
  await button(page, 'End call').click();
  await released(page);
  assert.deepEqual(model.errors, []);
});

test('one call gesture unlocks Web Audio and selects the iPhone play-and-record session until hangup', async t => {
  const {page, model, origin} = await intercomPage(t);
  await page.addInitScript(() => {
    // Desktop Chromium has no iPhone audio session.
    Object.defineProperty(navigator, 'audioSession', {value: {type: 'ambient'}});
  });
  await openControls(page, origin);
  const start = button(page, 'Start call');
  await start.click();
  await page.locator('#audio-feedback').filter({hasText: /microphone.*on.*hear.*speak/i}).waitFor();
  assert.deepEqual(await page.evaluate(() => [navigator.audioSession.type, fixtureAudio.activated,
    fixtureAudio.constraints.echoCancellation, fixtureAudio.tracks[0].readyState, fixtureAudio.contexts.length]),
    ['play-and-record', true, true, 'live', 1]);
  await button(page, 'End call').click();
  await released(page);
  assert.equal(await page.evaluate(() => navigator.audioSession.type), 'ambient');
  assert.deepEqual(model.errors, []);
});

test('a browser without AudioWorklet explains the microphone requirement and leaves audio closed', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  await page.addInitScript(() => {
    window.webkitAudioContext = window.AudioContext;
    window.AudioContext = undefined;
    window.AudioWorkletNode = undefined;
  });
  await openControls(page, origin);
  await page.locator('#surface img').waitFor();
  await page.locator('#audio-feedback').filter({hasText: /up.to.date browser/i}).waitFor();
  assert.ok(await button(page, 'Start call').isDisabled());
  assert.deepEqual(model.requests.filter(r => r.path.startsWith('/api/audio/')), []);
  assert.deepEqual(model.errors, []);
});

test('an insecure origin explains how to enable calling and cannot open either direction', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {origin: 'http://camera.test'});
  await openControls(page, origin);
  await page.locator('#surface img').waitFor();
  assert.equal(await page.evaluate(() => window.isSecureContext), false);
  await page.locator('#audio-feedback').filter({hasText: /HTTPS.*certificate/i}).waitFor();
  assert.ok(await button(page, 'Start call').isDisabled());
  assert.deepEqual(model.requests.filter(r => r.path.startsWith('/api/audio/')), []);
  assert.deepEqual(model.errors, []);
});

test('one family call sends and receives bounded PCM under one owner ID until hangup', async t => {
  const {page, model, origin} = await intercomPage(t, {editable: false});
  await openControls(page, origin);
  await page.locator('#surface img').waitFor();
  const start = button(page, 'Nói chuyện'), end = button(page, 'Kết thúc');
  assert.equal(await page.locator('.feed-actions #audio-call').count(), 1);
  await start.evaluate(el => el.click()); // Page scripts cannot start a microphone.
  await delay(250);
  assert.deepEqual(await page.evaluate(() => [fixtureAudio.permissions, fixtureAudio.contexts.length]), [0, 0]);
  assert.deepEqual(model.requests.filter(r => r.path.startsWith('/api/audio/')), []);
  const data = page.waitForRequest(r => new URL(r.url()).pathname === '/api/audio/talk/data' && r.postDataBuffer()?.some(byte => byte !== 0));
  await start.press('Enter');
  await data;
  await page.locator('#audio-feedback').filter({hasText: /mic đang bật.*nghe.*nói/i}).waitFor();
  const before = requests(model, 'listen').length;
  await page.waitForFunction(previous => fixtureAudio.played.length >= previous + 3, before);
  assert.ok(requests(model, 'listen').length > before);
  assert.deepEqual(await page.evaluate(() => fixtureAudio.played[0]), [16000, 3200, -0.5, 0.25]);
  assert.deepEqual(requests(model, 'listen').slice(0, 2).map(r => [r.method, r.size, r.after]), [['POST', 0, 0], ['POST', 0, 1]]);
  assert.equal(requests(model, 'talk/start').length, 1);
  const id = requests(model, 'talk/start')[0].id;
  assert.match(id, /^[a-f0-9]{16}$/);
  assert.ok(requests(model, 'talk/data').length >= 2);
  assert.equal(requests(model, 'talk/data')[0].size, 6400);
  for (const packet of requests(model, 'talk/data')) assert.ok([6400, 12800].includes(packet.size));
  await page.getByRole('button', {name: 'Thu gọn'}).click();
  assert.ok(await end.isVisible(), 'the active microphone must remain visible with controls closed');
  await end.press('Space');
  await released(page);
  await openControls(page);
  assert.deepEqual(requests(model, 'talk/stop').map(r => r.id), [id]);
  const audioRequests = () => model.requests.filter(r => r.path.startsWith('/api/audio/'));
  const count = audioRequests().length;
  await delay(450);
  assert.equal(audioRequests().length, count);
  assert.ok(audioRequests().every(r => r.id === id));
  assert.deepEqual(await page.evaluate(() => [fixtureAudio.permissions, localStorage.length, sessionStorage.length]), [1, 0, 0]);
  const second = requested(page, 'talk/data');
  await start.click();
  await second;
  await end.click();
  await released(page);
  assert.notEqual(requests(model, 'talk/start')[1].id, id);
  assert.deepEqual([...model.external, ...model.errors], []);
});

for (const [engine, executablePath] of [[firefox, process.env.FIREFOX_BIN], [webkit, process.env.WEBKIT_BIN]]) {
  test(`one tap in mobile-sized ${engine.name()} sends and receives sound during a call`, {
    skip: executablePath || existsSync(engine.executablePath()) ? false : `Install the Playwright ${engine.name()} browser to run this check`,
  }, async t => {
    const mobile = await engine.launch({executablePath});
    t.after(() => mobile.close());
    const {page, origin, model} = await intercomPage(t, {generatedMic: true, hasTouch: true}, mobile);
    await page.setViewportSize({width: 375, height: 720});
    await openControls(page, origin);
    const previous = await page.evaluate(() => navigator.audioSession?.type);
    const microphone = page.waitForRequest(r => new URL(r.url()).pathname === '/api/audio/talk/data' &&
      r.postDataBuffer()?.some(byte => byte !== 0));
    await button(page, 'Start call').tap();
    await microphone;
    await page.locator('#audio-feedback').filter({hasText: /microphone.*on.*hear.*speak/i}).waitFor();
    assert.deepEqual(await page.evaluate(() => fixtureAudio.played[0]), [16000, 3200, -0.5, 0.25]);
    if (previous !== undefined) assert.equal(await page.evaluate(() => navigator.audioSession.type), 'play-and-record');
    await button(page, 'End call').tap();
    await released(page);
    assert.equal(await page.evaluate(() => navigator.audioSession?.type), previous);
    assert.deepEqual(requests(model, 'talk/stop').map(r => r.id), [requests(model, 'talk/start')[0].id]);
    assert.deepEqual([...model.errors, ...model.external], []);
  });
}

test('cancelling pending microphone permission releases a late stream and a denied permission leaves both directions off', async t => {
  const {page, model, origin} = await intercomPage(t);
  await openControls(page, origin);
  await page.evaluate(() => { fixtureAudio.defer = true; });
  await button(page, 'Start call').click();
  await page.waitForFunction(() => !!fixtureAudio.grant);
  await button(page, 'End call').click();
  await page.evaluate(() => { fixtureAudio.grant(); fixtureAudio.micError = 'NotAllowedError'; });
  await released(page);
  assert.deepEqual(requests(model, 'talk/start'), []);
  await button(page, 'Start call').click();
  await page.locator('#audio-feedback').filter({hasText: /browser settings.*certificate warning/i}).waitFor();
  await released(page);
  assert.deepEqual(requests(model, 'talk/start'), []);
  assert.deepEqual(requests(model, 'listen'), []);
  assert.deepEqual(model.errors, []);
});

async function startWithMutedMic(page, origin) {
  await openControls(page, origin);
  await page.evaluate(() => { fixtureAudio.defer = true; });
  await button(page, 'Start call').click();
  await page.waitForFunction(() => !!fixtureAudio.grant);
  assert.equal(await page.evaluate(() => {
    const track = fixtureAudio.tracks[0];
    Object.defineProperty(track, 'muted', {value: true, writable: true});
    fixtureAudio.grant();
    return track.readyState;
  }), 'live');
}

test('a live microphone that stays muted ends setup before asking for camera ownership', async t => {
  const {page, model, origin} = await intercomPage(t);
  await startWithMutedMic(page, origin);
  await page.locator('#audio-feedback').filter({hasText: /waiting for the microphone/i}).waitFor();
  await page.locator('#audio-feedback').filter({hasText: /microphone.*paused/i}).waitFor();
  await released(page);
  assert.deepEqual(await page.evaluate(() => [fixtureAudio.tracks[0].onunmute, fixtureAudio.tracks[0].onmute]), [null, null]);
  assert.deepEqual(model.requests.filter(r => r.path.startsWith('/api/audio/')), []);
  assert.deepEqual(model.errors, []);
});

test('a briefly muted microphone starts the call after it warms up', async t => {
  const {page, model, origin} = await intercomPage(t);
  await startWithMutedMic(page, origin);
  await page.locator('#audio-feedback').filter({hasText: /waiting for the microphone/i}).waitFor();
  assert.deepEqual(model.requests.filter(r => r.path.startsWith('/api/audio/')), []);
  await page.evaluate(() => {
    const track = fixtureAudio.tracks[0];
    track.muted = false;
    track.dispatchEvent(new Event('unmute'));
  });
  await page.locator('#audio-feedback').filter({hasText: /microphone.*on.*hear.*speak/i}).waitFor();
  assert.equal(requests(model, 'talk/start').length, 1);
  assert.ok(requests(model, 'talk/data').length > 0 && requests(model, 'listen').length > 0);
  assert.equal(await page.evaluate(() => fixtureAudio.tracks[0].onunmute), null);
  await button(page, 'End call').click();
  await released(page);
  assert.deepEqual(model.errors, []);
});

test('hangup during microphone warmup releases its listeners and a late unmute cannot start a call', async t => {
  const {page, model, origin} = await intercomPage(t);
  await startWithMutedMic(page, origin);
  await page.locator('#audio-feedback').filter({hasText: /waiting for the microphone/i}).waitFor();
  await button(page, 'End call').click();
  await released(page);
  assert.deepEqual(await page.evaluate(() => {
    const track = fixtureAudio.tracks[0];
    track.muted = false;
    track.dispatchEvent(new Event('unmute'));
    return [track.onunmute, track.onmute, track.onended];
  }), [null, null, null]);
  await delay(100);
  assert.deepEqual(model.requests.filter(r => r.path.startsWith('/api/audio/')), []);
  assert.deepEqual(model.errors, []);
});

test('pausing a live browser microphone during a pending grant cancels both directions', async t => {
  const pending = gate();
  t.after(() => pending.release());
  const {page, model, origin} = await intercomPage(t, {onTalk: async op => {
    if (op === 'start') await pending.promise;
    return 200;
  }});
  await openControls(page, origin);
  const starting = requested(page, 'talk/start');
  await button(page, 'Start call').click();
  await starting;
  const stopReply = response => new URL(response.url()).pathname === '/api/audio/talk/stop' && response.ok();
  const retired = page.waitForResponse(stopReply);
  await pauseMicrophone(page);
  await page.locator('#audio-feedback').filter({hasText: /microphone.*paused/i}).waitFor();
  await released(page);
  await retired;
  const stopped = page.waitForResponse(stopReply);
  pending.release();
  await stopped;
  assert.deepEqual(requests(model, 'listen'), []);
  assert.deepEqual(requests(model, 'talk/data'), []);
  assert.deepEqual(requests(model, 'talk/stop').map(r => r.id), Array(2).fill(requests(model, 'talk/start')[0].id));
  assert.deepEqual(model.errors, []);
});

test('a silent room keeps the call connected until a live microphone emits mute', async t => {
  const {page, model, origin} = await intercomPage(t, {generatedMic: true});
  await openControls(page, origin);
  await page.evaluate(() => { fixtureAudio.silent = true; });
  const silence = page.waitForRequest(r => new URL(r.url()).pathname === '/api/audio/talk/data' &&
    r.postDataBuffer()?.length === 6400 && r.postDataBuffer().every(byte => byte === 0));
  await button(page, 'Start call').click();
  await silence;
  await page.locator('#audio-feedback').filter({hasText: /microphone.*on.*hear.*speak/i}).waitFor();
  assert.equal(await page.evaluate(() => fixtureAudio.tracks[0].readyState), 'live');
  assert.deepEqual(requests(model, 'talk/stop'), []);
  const stopped = page.waitForResponse(response => new URL(response.url()).pathname === '/api/audio/talk/stop' && response.ok());
  await pauseMicrophone(page);
  await page.locator('#audio-feedback').filter({hasText: /microphone.*paused/i}).waitFor();
  await released(page);
  await stopped;
  assert.deepEqual(await page.evaluate(() => [fixtureAudio.tracks[0].onmute, fixtureAudio.tracks[0].onended]), [null, null]);
  assert.deepEqual(requests(model, 'talk/stop').map(r => r.id), [requests(model, 'talk/start')[0].id]);
  assert.deepEqual(model.errors, []);
});

test('calling identifies a missing or busy local microphone before asking for a turn and remains available for retry', async t => {
  const {page, model, origin} = await intercomPage(t);
  await openControls(page, origin);
  for (const [name, message] of [['NotFoundError', /connect a microphone/i], ['NotReadableError', /other apps/i]]) {
    await page.evaluate(name => { fixtureAudio.micError = name; }, name);
    await button(page, 'Start call').click();
    await page.locator('#audio-feedback').filter({hasText: message}).waitFor();
    await released(page);
    assert.ok(await button(page, 'Start call').isEnabled());
  }
  assert.deepEqual(requests(model, 'talk/start'), []);
  assert.deepEqual(requests(model, 'listen'), []);
  assert.deepEqual(model.errors, []);
});

test('a late call grant after cancellation gets released and cannot open either direction', async t => {
  const pending = gate();
  t.after(() => pending.release());
  const {page, model, origin} = await intercomPage(t, {onTalk: async op => {
    if (op === 'start') await pending.promise;
    return 200;
  }});
  await openControls(page, origin);
  const starting = requested(page, 'talk/start');
  await button(page, 'Start call').click();
  await starting;
  await delay(250);
  assert.deepEqual(requests(model, 'talk/data'), []);
  assert.deepEqual(requests(model, 'listen'), []);
  await button(page, 'End call').click();
  await released(page);
  const stopped = requested(page, 'talk/stop');
  pending.release();
  await stopped;
  await delay(300);
  assert.deepEqual(requests(model, 'talk/data'), []);
  assert.deepEqual(requests(model, 'listen'), []);
  assert.ok(requests(model, 'talk/stop').every(r => r.id === requests(model, 'talk/start')[0].id));
  assert.equal(await button(page, 'Start call').isEnabled(), true);
  assert.deepEqual(model.errors, []);
});

test('audio works while video is idle and releases on cooling, offline, a hidden tab and sign-out', async t => {
  const {page, model, origin} = await intercomPage(t);
  model.status.state = 'idle';
  await openControls(page, origin);
  const listening = requested(page, 'listen');
  const speaking = requested(page, 'talk/data');
  await button(page, 'Start call').click();
  await Promise.all([listening, speaking]);
  const cooled = requested(page, 'talk/stop');
  model.status.thermal = 'hot';
  model.status.state = 'cooling';
  await cooled;
  await released(page);
  assert.equal(await button(page, 'Start call').isDisabled(), true);
  model.status.thermal = 'normal';
  model.status.state = 'live';
  await page.locator('#surface img').waitFor();
  for (const event of ['offline', 'hidden']) {
    const active = requested(page, 'talk/data');
    await button(page, 'Start call').click();
    await active;
    const stopped = requested(page, 'talk/stop');
    await page.evaluate(event => {
      if (event === 'offline') window.dispatchEvent(new Event('offline'));
      else {
        Object.defineProperty(document, 'hidden', {configurable: true, value: true});
        document.dispatchEvent(new Event('visibilitychange'));
      }
    }, event);
    await stopped;
    await released(page);
    await page.evaluate(event => {
      if (event === 'offline') window.dispatchEvent(new Event('online'));
      else { delete document.hidden; document.dispatchEvent(new Event('visibilitychange')); }
    }, event);
  }
  const final = requested(page, 'talk/data');
  await button(page, 'Start call').click();
  await final;
  await button(page, 'Sign out').click();
  await page.waitForURL(origin + '/login');
  assert.ok(model.requests.findLastIndex(r => r.path === '/api/audio/talk/stop') < model.requests.findIndex(r => r.path === '/api/logout'));
  const before = model.requests.length;
  await delay(450);
  assert.equal(model.requests.length, before);
  assert.deepEqual(model.errors, []);
});

test('a refused call reports a busy camera and releases capture without disturbing its owner', async t => {
  const {page, model, origin} = await intercomPage(t, {onTalk: () => 409});
  await openControls(page, origin);
  await button(page, 'Start call').click();
  await page.locator('#audio-feedback').filter({hasText: /someone else.*call/i}).waitFor();
  await released(page);
  assert.deepEqual(model.requests.filter(r => r.path.startsWith('/api/audio/')).map(r => r.path), ['/api/audio/talk/start']);
  assert.ok(await button(page, 'Start call').isEnabled());
  assert.deepEqual(model.errors, []);
});

test('a refused room stream ends the whole call and a fresh video frame cannot reopen it', async t => {
  const {page, model, origin} = await intercomPage(t, {onListen: () => 503});
  await openControls(page, origin);
  const stopped = requested(page, 'talk/stop');
  await button(page, 'Start call').click();
  await stopped;
  await page.locator('#audio-feedback').filter({hasText: /unavailable|connection/i}).waitFor();
  await released(page);
  const count = requests(model, 'talk/data').length;
  await delay(600);
  assert.equal(requests(model, 'talk/data').length, count);
  assert.equal(requests(model, 'listen').length, 1);
  assert.deepEqual(model.errors, []);
});

test('a lost or incomplete start response releases a potentially granted call and sends no audio', async t => {
  const {page, model, origin} = await intercomPage(t);
  await openControls(page, origin);
  for (const lost of [true, false]) {
    await page.route('**/api/audio/talk/start', route => lost ? route.abort() : route.fulfill({json: {}}), {times: 1});
    const stopped = requested(page, 'talk/stop');
    await button(page, 'Start call').click();
    await stopped;
    await released(page);
  }
  assert.deepEqual(requests(model, 'listen'), []);
  assert.deepEqual(requests(model, 'talk/data'), []);
  assert.deepEqual(model.errors, []);
});

test('a slow talk upload never overlaps another POST or replays waiting speech after Finish', async t => {
  const pending = gate();
  t.after(() => pending.release());
  const {page, model, origin} = await intercomPage(t, {onTalk: async op => {
    if (op === 'data') await pending.promise;
    return 200;
  }});
  await openControls(page, origin);
  const sending = requested(page, 'talk/data');
  await button(page, 'Start call').click();
  await sending;
  await delay(850);
  assert.equal(requests(model, 'talk/data').length, 1);
  const stopped = requested(page, 'talk/stop');
  await button(page, 'End call').click();
  await stopped;
  await released(page);
  pending.release();
  await delay(250);
  assert.equal(requests(model, 'talk/data').length, 1);
  assert.deepEqual(model.errors, []);
});

test('a slow network sends two fresh waiting blocks in one POST and releases small blocks promptly', async t => {
  const first = gate(), response = gate();
  t.after(() => response.release());
  const {page, model, origin} = await intercomPage(t, {onTalk: async op => {
    if (op === 'data' && requests(model, 'talk/data').length === 1) { first.release(); await response.promise; }
    return 200;
  }});
  await openControls(page, origin);
  await button(page, 'Start call').click();
  await first.promise;
  await delay(640);
  assert.deepEqual(requests(model, 'talk/data').map(r => r.size), [6400]);
  const batch = page.waitForRequest(r => new URL(r.url()).pathname === '/api/audio/talk/data' && r.postDataBuffer()?.length === 12800);
  response.release();
  await batch;
  await button(page, 'End call').click();
  await released(page);
  assert.ok(requests(model, 'talk/data').every(r => r.id === requests(model, 'talk/start')[0].id));
  assert.deepEqual(model.errors, []);
});

test('a frame generation refresh keeps the call and genuine connection loss shuts it down', async t => {
  const {page, model, origin} = await intercomPage(t);
  const refresh = gate();
  t.after(() => refresh.release());
  await openControls(page, origin);
  await page.locator('#surface img').waitFor();
  await button(page, 'Start call').click();
  await page.waitForFunction(() => fixtureAudio.played.length > 0);
  model.onFrame = () => {
    model.status.generation++;
    model.onFrame = null;
    model.onStatus = () => refresh.promise;
    return 409;
  };
  await page.locator('#surface img').waitFor({state: 'detached'});
  assert.equal(await button(page, 'End call').isVisible(), true);
  assert.equal(await page.evaluate(() => fixtureAudio.contexts[0].state), 'running');
  refresh.release();
  await page.locator('#surface img').waitFor();
  model.statusError = true;
  await released(page);
  assert.equal(await button(page, 'Start call').isDisabled(), true);
  assert.deepEqual(model.errors, []);
});

test('a connected call continues past thirty seconds until the caller hangs up', async t => {
  const {page, model, origin} = await intercomPage(t);
  await openControls(page, origin);
  await button(page, 'Start call').click();
  await page.locator('#audio-feedback').filter({hasText: /microphone.*on.*hear.*speak/i}).waitFor();
  await delay(30500); // Web Audio rendering and in-flight HTTP requests both use real time.
  await page.locator('#audio-feedback').filter({hasText: /microphone.*on.*hear.*speak/i}).waitFor();
  assert.deepEqual(requests(model, 'talk/stop'), []);
  const data = requested(page, 'talk/data'), room = requested(page, 'listen');
  await Promise.all([data, room]);
  await button(page, 'End call').click();
  await released(page);
  assert.deepEqual(model.errors, []);
});

test('the real worklet converts 200 ms of speech at 44.1 and 48 kHz to signed little-endian PCM and stays silent locally', async t => {
  const {page, origin} = await intercomPage(t);
  await openControls(page, origin);
  for (const rate of [44100, 48000]) {
    const result = await page.evaluate(async rate => {
      const context = new OfflineAudioContext(1, rate / 2, rate);
      await context.audioWorklet.addModule('/static/pcm-capture.js');
      const source = context.createBufferSource();
      const input = context.createBuffer(1, rate / 2, rate);
      input.getChannelData(0).fill(0.25, 0, rate / 10);
      input.getChannelData(0).fill(-0.5, rate / 10);
      source.buffer = input;
      const node = new AudioWorkletNode(context, 'camera-pcm-capture', {channelCount: 1, channelCountMode: 'explicit'});
      const got = new Promise(resolve => { node.port.onmessage = event => {
        const block = Array.isArray(event.data) ? event.data[0] : event.data;
        resolve(new Uint8Array(block.pcm));
      }; });
      source.connect(node).connect(context.destination);
      source.start();
      const output = await context.startRendering();
      const pcm = await got;
      return {length: pcm.length, transition: Array.from(pcm.slice(3198, 3202)), start: Array.from(pcm.slice(0, 2)),
        end: Array.from(pcm.slice(-2)), silence: output.getChannelData(0).every(value => value === 0)};
    }, rate);
    assert.deepEqual(result, {length: 6400, transition: [0, 32, 0, 192], start: [0, 32], end: [0, 192], silence: true});
  }
});

test('after a slow speech POST the worklet immediately offers the two most recent waiting blocks in order', async t => {
  const {page, origin} = await intercomPage(t);
  await openControls(page, origin);
  const batches = await page.evaluate(async () => {
    const rate = 16000;
    const context = new OfflineAudioContext(1, rate * 0.98, rate);
    await context.audioWorklet.addModule('/static/pcm-capture.js');
    const source = context.createBufferSource();
    const input = context.createBuffer(1, rate, rate);
    for (let i = 0; i < 5; i++) input.getChannelData(0).fill((i + 1) / 8, i * 3200, (i + 1) * 3200);
    source.buffer = input;
    const node = new AudioWorkletNode(context, 'camera-pcm-capture', {channelCount: 1, channelCountMode: 'explicit'});
    const seen = [];
    let received;
    const first = new Promise(resolve => { received = resolve; });
    node.port.onmessage = event => {
      const blocks = Array.isArray(event.data) ? event.data : [event.data];
      seen.push(blocks.map(block => new DataView(block.pcm).getInt16(0, true)));
      if (seen.length === 1) received();
      else node.port.postMessage(null);
    };
    source.connect(node).connect(context.destination);
    source.start();
    const hold = context.suspend(0.83);
    const rendering = context.startRendering();
    await hold;
    await first;
    node.port.postMessage(null); // The first 200 ms POST finally completed after the fourth block was captured.
    await context.resume();
    await rendering;
    await new Promise(resolve => setTimeout(resolve, 100));
    return seen;
  });
  assert.deepEqual(batches, [[4096], [12288, 16384]]);
});

test('the worklet discards waiting speech older than half a second even if no newer samples replace it', async t => {
  const {page, origin} = await intercomPage(t);
  await openControls(page, origin);
  const count = await page.evaluate(async () => {
    const context = new OfflineAudioContext(1, 19200, 16000);
    await context.audioWorklet.addModule('/static/pcm-capture.js');
    const source = context.createConstantSource();
    source.offset.value = 0.25;
    const node = new AudioWorkletNode(context, 'camera-pcm-capture', {channelCount: 1, channelCountMode: 'explicit'});
    let blocks = 0, received;
    const first = new Promise(resolve => { received = resolve; });
    node.port.onmessage = () => { blocks++; received(); };
    source.connect(node).connect(context.destination);
    source.start();
    const unplug = context.suspend(0.43);
    const late = context.suspend(1.08);
    const rendering = context.startRendering();
    await unplug;
    source.disconnect();
    await first;
    await context.resume();
    await late;
    node.port.postMessage(null);
    await context.resume();
    await rendering;
    await new Promise(resolve => setTimeout(resolve, 100));
    return blocks;
  });
  assert.equal(count, 1);
});

test('an expired audio session immediately returns to sign-in and stops sending microphone data', async t => {
  const {page, model, origin} = await intercomPage(t, {onTalk: op => op === 'data' ? 401 : 200});
  await openControls(page, origin);
  await button(page, 'Start call').click();
  await page.waitForURL(origin + '/login');
  const count = requests(model, 'talk/data').length;
  assert.equal(count, 1);
  const room = requests(model, 'listen').length;
  await delay(450);
  assert.equal(requests(model, 'talk/data').length, count);
  assert.equal(requests(model, 'listen').length, room);
  assert.deepEqual(model.errors, []);
});

test('changing to playback ends the call, stops live requests and stays on one page', async t => {
  const {page, model, origin} = await intercomPage(t, {editable: false});
  await page.route('**/api/history', route => route.fulfill({json:{
    state:'recording', checked:Date.now(), items:[]
  }}));
  await page.goto(origin);
  await page.locator('#surface img').waitFor();
  await page.evaluate(() => { window.sameCameraPage = true; });
  const sent = requested(page,'talk/data');
  await button(page, 'Nói chuyện').click();
  await sent;
  await button(page, 'Xem lại').click();
  await released(page);
  await page.locator('#recorder').filter({hasText:/Chưa có video/}).waitFor();
  assert.equal(requests(model,'talk/stop').length,1);
  assert.equal(await page.locator('#surface img').count(),0);
  const count = model.requests.length;
  await delay(1200);
  assert.equal(model.requests.length,count);
  await button(page, 'Xem trực tiếp').click();
  await page.locator('#surface img').waitFor();
  assert.equal(await page.evaluate(() => window.sameCameraPage),true);
  assert.equal(await page.locator('#recording').getAttribute('src'),null);
  assert.equal(await page.locator('#audio-call').getAttribute('data-active'),'false');
  assert.deepEqual(model.errors,[]);
});
