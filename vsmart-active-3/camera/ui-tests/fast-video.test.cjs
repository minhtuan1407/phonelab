const {before, after, test} = require('node:test');
const assert = require('node:assert/strict');
const {chromium} = require('playwright-core');
const {cameraPage, gate, openControls} = require('./camera-fixture.cjs');

let browser;
before(async () => {
  browser = await chromium.launch(process.env.CHROME_BIN ? {executablePath: process.env.CHROME_BIN} : {channel: 'chrome'});
});
after(async () => browser?.close());

// Four synthetic 48 × 32 Annex-B pictures from libx264 baseline: red IDR, then green, blue and yellow P slices.
const pictures = [
  'AAAAAQkQAAAAAWdCwAraNaEAAAMAAQAAAwAMjxImoAAAAAFozg/IAAAAAWWIhAS///8EUUAARLfHAAEfWOAALCEnJ1114A==',
  'AAAAAQkwAAAAAUGaIBP5v//grigACDN4kAAUjUOAAK3MWxb/iVxK4/iKTirFX8651w==',
  'AAAAAQkwAAAAAUGaQBb5v//giigACen44AA0BRwABF3xPifP5/P4',
  'AAAAAQkwAAAAAUGaYBb5v//giigACcx44AA0BxwABF2xPifP5/P4',
].map(s => Buffer.from(s, 'base64'));

function packet(sequence, units = pictures, timestamps = [0, 166667, 333333, 500000]) {
  const seq = Buffer.alloc(4);
  seq.writeUInt32BE(sequence);
  const chunks = [seq];
  units.forEach((unit, i) => {
    const header = Buffer.alloc(8);
    header.writeUInt32BE(unit.byteLength);
    header.writeUInt32BE(timestamps[i], 4);
    chunks.push(header, unit);
  });
  return Buffer.concat(chunks);
}

function fastCamera(model, settings = {}) {
  model.settings.maxFps = '60';
  Object.assign(model.status, {maxFps: '60', videoEligible: true, videoActive: true, videoRotation: 90,
    detection: 'paused', effectiveResolution: '720', fps: 58.7, ...settings});
}

async function observeVideo(page) {
  await page.addInitScript(() => {
    const draws = [], frames = new Set(), decoders = [];
    const counts = {decoded: 0, peak: 0};
    const close = VideoFrame.prototype.close;
    VideoFrame.prototype.close = function () { frames.delete(this); return close.call(this); };
    window.VideoDecoder = class extends VideoDecoder {
      constructor(config) {
        super({...config, output(frame) {
          frames.add(frame);
          counts.decoded++;
          counts.peak = Math.max(counts.peak, frames.size);
          config.output(frame);
        }});
        decoders.push(this);
      }
    };
    const draw = CanvasRenderingContext2D.prototype.drawImage;
    CanvasRenderingContext2D.prototype.drawImage = function (...args) {
      draw.apply(this, args);
      if (args[0] instanceof VideoFrame) {
        const {width, height} = this.canvas;
        draws.push({at: performance.now(), rgb: [...this.getImageData(width / 2, height / 2, 1, 1).data].slice(0, 3)});
      }
    };
    window.videoProbe = {draws, frames, decoders, counts};
  });
}

test('idle fast video wakes through generation and pending replies, decodes Annex-B at its timestamps, then yields to heat', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  fastCamera(model, {state: 'idle', videoActive: false});
  model.onVideo = ({after}) => {
    if (model.status.state === 'idle') {
      Object.assign(model.status, {state: 'starting', generation: 42});
      return 409;
    }
    if (model.status.state === 'starting') {
      Object.assign(model.status, {state: 'live', videoActive: true});
      return 503;
    }
    return after === 0 ? packet(27) : 503;
  };
  await observeVideo(page);
  await openControls(page, origin);
  await page.waitForFunction(() => window.videoProbe.draws.length >= 4);
  const draws = await page.evaluate(() => window.videoProbe.draws.slice(0, 4));
  assert.ok(draws[3].at - draws[0].at >= 360, 'one segment plays over real time');
  assert.deepEqual(draws.map(({rgb}) => rgb.map(value => value > 160)), [
    [true, false, false], [false, true, false], [false, false, true], [true, true, false],
  ]);
  assert.deepEqual(await page.locator('#surface canvas').evaluate(c => [c.width, c.height]), [32, 48]);
  assert.equal(await page.locator('#feed-state').textContent(), 'Live');
  assert.match(await page.locator('#frame-info').textContent(), /58\.7 fps/);
  assert.match(await page.locator('#detection').textContent(), /paused/i);
  assert.doesNotMatch(await page.locator('#zoom-hint').textContent(), /looks for people/i);
  assert.ok(model.requests.some(r => r.path === '/api/video' && r.generation === 41 && r.after === 0));
  assert.ok(model.requests.some(r => r.path === '/api/video' && r.generation === 42 && r.after === 27));
  assert.equal(model.requests.some(r => r.path === '/api/frame'), false);

  Object.assign(model.status, {thermal: 'warm', videoEligible: false, videoActive: false, generation: 43,
    detection: 'clear', effectiveResolution: '480', fps: 2});
  await page.locator('#surface img').waitFor();
  assert.equal(await page.locator('#surface canvas').count(), 0);
  assert.match(await page.locator('#video-feedback').textContent(), /warm|cool/i);
  assert.equal(await page.evaluate(() => videoProbe.frames.size === 0 && videoProbe.decoders.every(d => d.state === 'closed')), true);
  assert.deepEqual(model.external, []);
  assert.deepEqual(model.errors, []);
});

test('a family browser without a decoder waits out an active video lease and resumes the standard view in Vietnamese', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {editable: false});
  fastCamera(model);
  await page.addInitScript(() => { window.VideoDecoder = undefined; });
  await openControls(page, origin);
  await page.getByText(/nhờ người nhà.*tốc độ/i).waitFor();
  assert.equal(model.requests.some(r => ['/api/frame', '/api/video'].includes(r.path)), false);
  assert.equal(await page.locator('#surface').evaluate(s => s.childElementCount), 0);
  Object.assign(model.status, {videoActive: false, detection: 'clear'});
  await page.locator('#surface img').waitFor();
  assert.match(await page.locator('#video-feedback').textContent(), /trình duyệt.*hình ảnh tiêu chuẩn/i);
  assert.equal(model.requests.some(r => r.path === '/api/video'), false);
  assert.deepEqual(model.errors, []);
});

test('a supported camera light keeps 60 fps video playing across sequence wrap with bounded decoder surfaces', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  fastCamera(model, {light: 'on', lightSeconds: 40});
  const units = Array.from({length: 30}, (_, i) => pictures[i % 4]);
  const times = units.map((_, i) => Math.round(i * 1000000 / 60));
  model.onVideo = ({after}) => after === 0 ? packet(0xffffffff, units, times)
    : after === 0xffffffff ? packet(1, units, times) : 503;
  await observeVideo(page);
  await openControls(page, origin);
  await page.waitForFunction(() => videoProbe.counts.decoded === 60 && videoProbe.frames.size === 0);
  const {count, peak, duration} = await page.evaluate(() => ({
    count: videoProbe.draws.length, peak: videoProbe.counts.peak, duration: videoProbe.draws.at(-1).at - videoProbe.draws[0].at,
  }));
  assert.ok(count >= 40 && count <= 60, 'the viewer paints fast motion without decimating it to the JPEG or 30 fps rate');
  assert.ok(duration >= 800 && duration <= 1500, 'one second of video plays at its source pace');
  assert.ok(peak <= 12, 'the decoder does not retain a whole group of uncompressed pictures');
  assert.ok(model.requests.some(r => r.path === '/api/video' && r.after === 1));
  assert.equal(model.requests.some(r => r.path === '/api/frame'), false);
  assert.doesNotMatch(await page.locator('#video-feedback').textContent(), /standard view/i);
  assert.match(await page.locator('#frame-info').textContent(), /58\.7 fps captured.*\d+(\.\d+)? fps shown/);
  t.diagnostic(`Synthetic 60 fps: ${count} pictures painted over ${Math.round(duration)} ms, ${peak} decoded pictures held at peak.`);
  assert.deepEqual(model.errors, []);
});

test('discard queued frames on hide and do not paint the old stream after video authorization expires', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  fastCamera(model);
  model.onVideo = ({after}) => after === 0 ? packet(1) : 503;
  await observeVideo(page);
  await openControls(page, origin);
  await page.locator('#surface canvas').waitFor();
  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', {configurable: true, value: true});
    document.dispatchEvent(new Event('visibilitychange'));
  });
  assert.deepEqual(await page.evaluate(() => [videoProbe.frames.size, videoProbe.decoders.every(d => d.state === 'closed'),
    document.querySelector('#surface').childElementCount]), [0, true, 0]);
  model.onVideo = () => 401;
  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', {configurable: true, value: false});
    document.dispatchEvent(new Event('visibilitychange'));
  });
  await page.waitForURL(origin + '/login');
  assert.equal(model.requests.some(r => r.path === '/api/frame'), false);
  assert.deepEqual(model.errors, []);
});

test('slow transfers immediately prefetch the next live group while buffered video plays', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  fastCamera(model);
  const units = Array.from({length: 28}, (_, i) => pictures[i % 4]);
  const timestamps = units.map((_, i) => Math.round(i * 1000000 / 60));
  const requests = [];
  const sleep = ms => new Promise(resolve => setTimeout(resolve, ms));
  let start;
  model.onVideo = async ({after}) => {
    const arrival = performance.now();
    start ??= arrival;
    const item = {arrival};
    requests.push(item);
    await sleep(100);
    const sequence = Math.floor((performance.now() - start) / (1000 * 28 / 60)) + 1;
    if (after === sequence) return 503;
    await sleep(230);
    item.sent = performance.now();
    return packet(sequence, units, timestamps);
  };
  await observeVideo(page);
  await openControls(page, origin);
  await page.waitForFunction(() => videoProbe.counts.decoded >= 84);
  const first = requests.findIndex(r => r.sent);
  assert.ok(requests[first + 1].arrival - requests[first].sent < 100, 'prefetch begins promptly after a 330 ms transfer');
  assert.equal(model.requests.some(r => r.path === '/api/frame'), false);
  assert.deepEqual(model.errors, []);
});

test('an invalid video group releases the lease and the JPEG path works after the camera leaves video', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  fastCamera(model);
  model.onVideo = () => packet(1, [pictures[2]], [0]); // The first AU lacks an IDR and parameter sets.
  await openControls(page, origin);
  await page.getByText('Choose 5 fps or lower for this browser.', {exact: true}).waitFor();
  assert.equal(model.requests.filter(r => r.path === '/api/video').length, 1);
  assert.equal(model.requests.some(r => r.path === '/api/frame'), false);
  Object.assign(model.status, {videoActive: false, detection: 'clear'});
  await page.locator('#surface img').waitFor();
  assert.equal(model.requests.filter(r => r.path === '/api/video').length, 1);
  assert.deepEqual(model.errors, []);
});

test('switching from standard fallback to a pending video immediately clears both the JPEG and its live label', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  fastCamera(model, {videoEligible: false, videoActive: false, thermal: 'warm', detection: 'person'});
  await openControls(page, origin);
  await page.locator('#surface img').waitFor();
  const firstVideo = page.waitForRequest(r => new URL(r.url()).pathname === '/api/video');
  Object.assign(model.status, {videoEligible: true, thermal: 'normal'});
  await firstVideo;
  assert.equal(await page.locator('#surface img').count(), 0);
  assert.notEqual(await page.locator('#feed-state').textContent(), 'Live');
  assert.doesNotMatch(await page.locator('#detection').textContent(), /^Person detected$/i);
});

test('a torch tap keeps the active video and cooling still releases it during a pending light reply', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  fastCamera(model);
  const units = Array.from({length: 28}, (_, i) => pictures[i % 4]);
  const pts = units.map((_, i) => Math.round(i * 1000000 / 60));
  model.onVideo = ({after}) => packet(after + 1, units, pts);
  const on = gate(), off = gate();
  t.after(() => { on.release(); off.release(); });
  model.onLight = async state => {
    const result = {...model.status, light: state, lightSeconds: state === 'on' ? 40 : 0};
    if (state === 'on') {
      await on.promise;
      Object.assign(model.status, result);
    } else {
      await off.promise; // The phone's generation changes before this earlier reply reaches the page.
    }
    return {status: 200, body: result};
  };
  await observeVideo(page);
  await openControls(page, origin);
  await page.locator('#surface canvas').waitFor();
  await page.evaluate(() => { window.firstVideoCanvas = document.querySelector('#surface canvas'); });
  await page.getByRole('button', {name: 'Turn light on'}).click();
  assert.equal(await page.evaluate(() => firstVideoCanvas === document.querySelector('#surface canvas')), true);
  const count = await page.evaluate(() => videoProbe.draws.length);
  await page.waitForFunction(n => videoProbe.draws.length > n + 5, count);
  on.release();
  await page.getByRole('button', {name: 'Turn light off'}).waitFor();
  assert.equal(await page.evaluate(() => videoProbe.decoders.length), 1);
  assert.equal(model.requests.filter(r => r.path === '/api/video' && r.after === 0).length, 1);

  await page.getByRole('button', {name: 'Turn light off'}).click();
  Object.assign(model.status, {generation: 42, thermal: 'warm', videoEligible: false, videoActive: false,
    effectiveResolution: '480', light: 'off', lightSeconds: 0, detection: 'clear'});
  await page.locator('#surface img').waitFor();
  assert.equal(await page.evaluate(() => videoProbe.decoders.every(d => d.state === 'closed')), true);
  off.release();
  await page.locator('#light-feedback').filter({hasText: 'The light is off.'}).waitFor();
  assert.equal(await page.locator('#thermal').textContent(), 'Warm');
  assert.deepEqual(model.errors, []);
});

test('the browser validates video envelope bounds and limits chunked HTTP bodies before decoding', async t => {
  const {page, origin} = await cameraPage(browser, t);
  await openControls(page, origin);
  const cases = [
    packet(0),
    packet(1, pictures, [0, 1, 1, 2]),
    packet(1, pictures, [1, 2, 3, 4]),
    packet(1, pictures, [0, 1, 2, 2000001]),
    packet(1, Array(151).fill(pictures[0]), Array.from({length: 151}, (_, i) => i)),
    packet(1).subarray(0, -4),
    packet(2, [pictures[0], Buffer.from([1, 2, 3, 4])], [0, 5000]),
  ];
  const results = await page.evaluate(async groups => {
    const headers = {'Content-Type': 'application/octet-stream'};
    const responses = groups.map(encoded => new Response(Uint8Array.from(atob(encoded), c => c.charCodeAt(0)), {headers}));
    let cancelled = false;
    responses.push(new Response(new ReadableStream({
      pull(controller) { controller.enqueue(new Uint8Array(1024 * 1024)); }, cancel() { cancelled = true; },
    }), {headers}));
    const errors = [];
    for (const response of responses) {
      try { await readCameraVideo(response); errors.push('accepted'); } catch (e) { errors.push(e.constructor.name); }
    }
    return {errors, cancelled};
  }, cases.map(value => value.toString('base64')));
  assert.deepEqual(results.errors, Array(cases.length + 1).fill('CameraVideoFormatError'));
  assert.equal(results.cancelled, true);
});
