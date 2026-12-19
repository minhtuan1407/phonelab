const { readFile } = require('node:fs/promises');
const { join } = require('node:path');

const staticRoot = join(__dirname, '..', 'web', 'static');
const assets = new Map([
  ['/', ['index.html', 'text/html']],
  ['/login', ['login.html', 'text/html']],
  ['/static/i18n.js', ['i18n.js', 'text/javascript']],
  ['/static/playback.js', ['playback.js', 'text/javascript']],
  ['/static/app.js', ['app.js', 'text/javascript']],
  ['/static/fast-video.js', ['fast-video.js', 'text/javascript']],
  ['/static/intercom.js', ['intercom.js', 'text/javascript']],
  ['/static/pcm-capture.js', ['pcm-capture.js', 'text/javascript']],
  ['/static/style.css', ['style.css', 'text/css']],
]);
const policy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' blob:; connect-src 'self'; media-src 'self'; form-action 'self'; base-uri 'none'";

function gate() {
  let release;
  const promise = new Promise(resolve => { release = resolve; });
  return { promise, release };
}

async function cameraPage(browser, test, options = {}) {
  const origin = options.origin || 'https://camera.test';
  const context = await browser.newContext({ viewport: { width: 1280, height: 850 },
    locale: options.locale || 'en-US', timezoneId: options.timezoneId, hasTouch: !!options.hasTouch });
  test.after(() => context.close());
  const page = await context.newPage();
  page.setDefaultTimeout(6000);
  const model = {
    authenticated: true, editable: true, requests: [], external: [], errors: [],
    settings: {mode: 'viewers', night: 'auto', rotation: '0', resolution: '480', zoom: '1', maxFps: '1'},
    status: {
      state: 'live', selected: '0', generation: 41, fps: 4, tempC: 34.5, thermal: 'normal',
      maxFps: '1', videoEligible: false, videoActive: false, videoRotation: 0,
      light: 'off', lightAvailable: true, lightSeconds: 0,
      detection: 'clear', boxes: [], mode: 'viewers', night: 'auto', rotation: '0', nightActive: false,
      resolution: '480', effectiveResolution: '480', zoom: '1', effectiveZoom: '1', appliedZoom: 1,
      lenses: [
        { id: '0', name: 'Main', available: true, resolutions: ['480', '720', '1080'], maxZoom: 4 },
        { id: '3', name: 'Ultrawide', available: true, resolutions: ['480', '720', '1080'], maxZoom: 4 },
        { id: '2', name: '2 MP auxiliary', available: true, resolutions: ['480', '720'], maxZoom: 2 },
      ],
    },
    ...options,
  };
  if (options.highResolution) {
    const dimensions = [[4000, 3000, 3840, 2160], [3264, 2448, 3072, 1728], [1600, 1200, 1280, 720]];
    model.status.lenses.forEach((lens, index) => {
      const [nativeWidth, nativeHeight, wideWidth, wideHeight] = dimensions[index];
      Object.assign(lens, {nativeWidth, nativeHeight, wideWidth, wideHeight});
      lens.resolutions = index === 2 ? ['480', '720', 'max'] : ['480', '720', '1080', '1440', '2160', 'max'];
    });
  }
  const frames = await page.evaluate(highResolution => {
    const canvas = document.createElement('canvas');
    const result = {};
    for (const [id, width, height, color] of [
      ['0', 48, 32, '#41524a'], ['3', 32, 24, '#516374'], ['2', 20, 20, '#615765'],
      ['0@90', 32, 48, '#41524a'], ['0@18', 56, 46, '#41524a'],
      ['0@2x', 48, 32, '#935739'],
      ['720', 1280, 720, '#615765'], ['720@90', 720, 1280, '#615765'],
      ['1080', 1920, 1080, '#41524a'], ['1080@90', 1080, 1920, '#41524a'],
      ...(highResolution ? [
        ['1440', 2560, 1440, '#41524a'], ['2160', 3840, 2160, '#516374'], ['1728', 3072, 1728, '#516374'],
        ['3000', 4000, 3000, '#41524a'], ['2448', 3264, 2448, '#516374'], ['1200', 1600, 1200, '#615765'],
        ['1200@90', 1200, 1600, '#615765'],
      ] : []),
    ]) {
      canvas.width = width;
      canvas.height = height;
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = color;
      ctx.fillRect(0, 0, width, height);
      result[id] = canvas.toDataURL('image/jpeg').split(',')[1];
    }
    return result;
  }, !!options.highResolution);
  function applyCameraGeometry() {
    const status = model.status;
    const lens = status.lenses.find(lens => lens.id === status.selected);
    if (lens.resolutions) {
      status.effectiveResolution = status.resolution === 'max' ? String(lens.nativeHeight)
        : status.resolution === '2160' && lens.wideHeight ? String(lens.wideHeight)
        : lens.resolutions.filter(tier => Number(tier) <= Number(status.resolution)).at(-1);
      status.effectiveZoom = String(Math.min(lens.maxZoom, Number(status.zoom)));
      status.appliedZoom = status.state === 'live' ? Number(status.effectiveZoom) : null;
    }
    status.generation++;
    status.detection = 'pending';
    status.boxes = [];
  }
  await context.addInitScript(() => {
    const urls = new Set();
    const make = URL.createObjectURL.bind(URL);
    const revoke = URL.revokeObjectURL.bind(URL);
    URL.createObjectURL = blob => {
      const url = make(blob);
      urls.add(url);
      return url;
    };
    URL.revokeObjectURL = url => {
      urls.delete(url);
      revoke(url);
    };
    window.fixtureURLs = urls;
  });
  page.on('pageerror', error => model.errors.push(error.message));
  page.on('console', msg => {
    if (/violates the following Content Security Policy directive/i.test(msg.text())) model.errors.push(msg.text());
  });
  await context.route('**/*', async route => {
    const req = route.request();
    const url = new URL(req.url());
    if (url.origin !== origin) {
      model.external.push(url.origin);
      return route.abort();
    }
    // WebKit also routes the camera's in-memory JPEG URLs through this callback.
    if (url.protocol === 'blob:') return route.continue();
    const path = url.pathname;
    const reply = (status, json) => route.fulfill({ status, json });
    if (assets.has(path)) {
      const [name, contentType] = assets.get(path);
      let body = await readFile(join(staticRoot, name)).catch(() => null);
      if (body && path === '/' && !model.editable) {
        body = body.toString().replace('<html lang="en">', '<html lang="vi">');
      }
      return route.fulfill({
        status: body ? 200 : 404, contentType, body: body || 'Page missing',
        headers: { 'Content-Security-Policy': policy, 'Cache-Control': 'no-store', 'Referrer-Policy': 'no-referrer' },
      });
    }
    if (path === '/favicon.ico') return route.fulfill({ status: 204 });
    if (!path.startsWith('/api/')) return reply(404, {});
    const item = { path, method: req.method(), body: null };
    if (path.startsWith('/api/audio/')) {
      const headers = await req.allHeaders();
      item.size = req.postDataBuffer()?.length || 0;
      item.id = headers['x-talk-id'];
      item.call = headers['x-camera-call'];
      item.stream = headers['x-camera-listen-stream'];
      model.requests.push(item);
      if (!model.authenticated) return reply(401, {});
      if (headers.origin !== origin || headers['x-camera-request'] !== '1' || req.method() !== 'POST') return reply(403, {});
      if (!/^[0-9a-f]{16}$/.test(item.id || '')) return reply(400, {});
      if ((path.endsWith('/start') || path.endsWith('/listen')) && item.call !== '1') return reply(400, {});
      if (path.endsWith('/data')) {
        if (headers['content-type'] !== 'application/octet-stream' || !item.size || item.size > 12800 || item.size % 2) return reply(400, {});
      } else if (item.size) return reply(400, {});
      if (path === '/api/audio/listen') {
        if (item.stream !== '1' || headers.accept !== 'application/octet-stream') return reply(400, {});
        item.after = Number(url.searchParams.get('after'));
        if (!/^\d{1,10}$/.test(url.searchParams.get('after')) || item.after > 4294967295) return reply(400, {});
        if (model.onListen) {
          const status = await model.onListen(item.after);
          if (status !== 200) return reply(status, {});
        }
        const pcm = Buffer.alloc(6404);
        pcm.writeUInt32BE((item.after + 1) >>> 0);
        pcm.writeInt16LE(-16384, 4);
        pcm.writeInt16LE(8192, 6);
        return route.fulfill({contentType: 'application/octet-stream', body: pcm});
      }
      const op = path.split('/').pop();
      const status = model.onTalk ? await model.onTalk(op, item) : 200;
      return reply(status, status === 200 ? {active: op !== 'stop', route: 'speaker', playedFrames: 0, primeFrames: 0, underruns: 0} : {});
    }
    model.requests.push(item);
    if (req.method() === 'POST') {
      const headers = await req.allHeaders();
      if (headers.origin !== origin || headers['x-camera-request'] !== '1' || !headers['content-type']?.startsWith('application/json')) {
        return reply(403, {error: 'Invalid request'});
      }
      item.body = req.postDataJSON();
    }
    if (path === '/api/login') {
      if (model.loginGate) await model.loginGate;
      model.authenticated = ['user', 'admin'].includes(item.body?.username) && item.body?.password === 'test-only';
      if (model.authenticated) model.editable = item.body.username === 'admin';
      return reply(model.authenticated ? 200 : 401, {ok: model.authenticated});
    }
    if (!model.authenticated) return reply(401, {error: 'Sign in'});
    if (path === '/api/logout') {
      model.authenticated = false;
      return route.fulfill({status: 204});
    }
    if (path === '/api/status') {
      if (model.onStatus) await model.onStatus();
      return model.statusError ? reply(503, {error: 'Camera unavailable'}) : reply(200, model.status);
    }
    if (path === '/api/settings' || path === '/api/zoom') {
      if (req.method() === 'POST') {
        if (path === '/api/settings' && !model.editable) return reply(403, {error: 'View only'});
        if (path === '/api/zoom' && (!['1', '2', '3', '4'].includes(item.body.zoom) || Object.keys(item.body).length !== 1)) {
          return reply(400, {error: 'Invalid zoom'});
        }
        if (model.settingsWriteError) return reply(500, {error: 'Write failed'});
        if (model.settingsWriteGate) await model.settingsWriteGate;
        Object.assign(model.settings, item.body);
        if (model.settingsPending) return reply(503, {...model.settings, saved: true});
        const changed = ['rotation', 'resolution', 'zoom'].some(key => model.status[key] !== model.settings[key]);
        Object.assign(model.status, model.settings);
        if (changed) applyCameraGeometry();
      } else if (model.settingsReadError) {
        return reply(503, {error: 'Read failed'});
      }
      if (model.settingsReadGate) await model.settingsReadGate;
      return reply(200, {...model.settings, editable: model.editable});
    }
    if (path === '/api/lens') {
      if (model.onLens) await model.onLens(item.body.id);
      if (model.lensError) return reply(409, {error: 'Lens unavailable'});
      if (model.status.selected !== item.body.id) {
        model.status.selected = item.body.id;
        const supported = item.body.id === '0';
        Object.assign(model.status, {light: supported ? 'off' : 'unavailable', lightAvailable: supported,
          lightReason: supported ? '' : 'lens', lightSeconds: 0});
        applyCameraGeometry();
      }
      return route.fulfill({status: 204});
    }
    if (path === '/api/light') {
      if (req.method() !== 'POST' || !['on', 'off'].includes(item.body?.state) || Object.keys(item.body).length !== 1) {
        return reply(400, {error: 'Invalid light request'});
      }
      if (model.onLight) {
        const result = await model.onLight(item.body.state);
        return reply(result.status, result.body || model.status);
      }
      if (item.body.state === 'on' && !model.status.lightAvailable) return reply(409, model.status);
      model.status.light = item.body.state;
      model.status.lightSeconds = item.body.state === 'on' ? 60 : 0;
      return reply(200, model.status);
    }
    if (path === '/api/video') {
      item.generation = Number(url.searchParams.get('generation'));
      item.after = Number(url.searchParams.get('after'));
      if (req.method() !== 'GET' || (await req.allHeaders()).accept !== 'application/octet-stream' ||
          [...url.searchParams.keys()].sort().join(',') !== 'after,generation' ||
          !/^\d+$/.test(url.searchParams.get('after')) || item.after > 4294967295) return reply(400, {});
      if (item.generation !== model.status.generation) return reply(409, {});
      const result = model.onVideo ? await model.onVideo(item) : 503;
      if (typeof result === 'number') return reply(result, {});
      return route.fulfill({status: 200, contentType: 'application/octet-stream', body: result});
    }
    if (path === '/api/frame') {
      const checked = url.search !== '';
      item.lens = url.searchParams.get('lens');
      item.generation = url.searchParams.get('generation');
      if (checked && (!['0', '2', '3'].includes(item.lens) || !/^\d+$/.test(item.generation) ||
        !Number.isSafeInteger(Number(item.generation)))) return reply(400, {error: 'Invalid frame request'});
      const changed = () => checked && (item.lens !== model.status.selected || Number(item.generation) !== model.status.generation);
      if (changed()) return reply(409, model.status);
      const status = model.onFrame ? await model.onFrame(model.status.selected, item) : 200;
      if (changed()) return reply(409, model.status);
      if (status !== 200) return reply(status, {error: 'No frame'});
      const {selected, rotation, effectiveZoom, effectiveResolution} = model.status;
      const angle = rotation === '270' ? '90' : rotation;
      const frame = frames[effectiveResolution]
        ? frames[effectiveResolution + '@' + angle] || frames[effectiveResolution]
        : frames[selected + '@' + angle] || frames[selected + '@' + effectiveZoom + 'x'] || frames[selected];
      return route.fulfill({contentType: 'image/jpeg', body: model.invalidJPEG ? Buffer.from('invalid') : Buffer.from(frame, 'base64')});
    }
    return reply(404, {error: 'Unknown route'});
  });
  return { page, model, origin };
}

async function openControls(page, origin) {
  if (origin) await page.goto(origin);
  await page.locator('#controls-toggle[aria-expanded="false"]').click();
}

module.exports = { cameraPage, gate, openControls };
