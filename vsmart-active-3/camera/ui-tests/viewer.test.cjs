// Requires Node.js, playwright-core and a local Chrome installation. CHROME_BIN can select another Chromium binary.
const { before, after, test } = require('node:test');
const assert = require('node:assert/strict');
const { setTimeout: delay } = require('node:timers/promises');
const { chromium } = require('playwright-core');
const { cameraPage, gate, openControls } = require('./camera-fixture.cjs');

let browser;
before(async () => {
  const binary = process.env.CHROME_BIN;
  browser = await chromium.launch(binary ? { executablePath: binary } : { channel: 'chrome' });
});
after(async () => browser?.close());

async function painted(page, width) {
  await page.waitForFunction(width => document.querySelector('#surface img')?.naturalWidth === width, width);
}

test('admin can raise the camera frame rate and the live picture keeps updating', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  await openControls(page, origin);
  await painted(page, 48);
  await page.locator('#camera-settings summary').click();
  const rate = page.getByRole('combobox', {name: 'Maximum frame rate'});
  assert.equal(await rate.inputValue(), '1');
  assert.deepEqual(await rate.locator('option').evaluateAll(options => options.map(option => option.value)),
    ['1', '2', '3', '5', '15', '30', '60']);
  const generation = model.status.generation;
  const oldPicture = await page.locator('#surface img').getAttribute('src');
  await rate.selectOption('5');
  await page.getByRole('button', {name: 'Save settings'}).click();
  await page.waitForFunction(() => document.querySelector('#mode-feedback').textContent.includes('Settings saved'));
  assert.deepEqual(model.requests.filter(r => r.path === '/api/settings' && r.method === 'POST').map(r => r.body), [{maxFps: '5'}]);
  await painted(page, 48);
  await page.waitForFunction(old => {
    const img = document.querySelector('#surface img');
    return img && img.src !== old;
  }, oldPicture);
  assert.equal(model.status.generation, generation);
  assert.equal(model.requests.some(r => r.path === '/api/video'), false);
  assert.deepEqual(model.errors, []);
});

test('an older camera lacking maxFps cannot confirm a saved change back to one frame per second', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  model.settings.maxFps = '5';
  delete model.status.maxFps;
  model.settingsPending = true;
  const nextStatus = gate();
  t.after(() => nextStatus.release());
  model.onStatus = async () => { if (model.settings.maxFps === '1') await nextStatus.promise; };
  await openControls(page, origin);
  await painted(page, 48);
  await page.locator('#camera-settings summary').click();
  await page.getByRole('combobox', {name: 'Maximum frame rate'}).selectOption('1');
  await page.getByRole('button', {name: 'Save settings'}).click();
  await page.locator('#mode-feedback').filter({hasText: /Waiting for the camera to apply/}).waitFor();
  const nextFrame = page.waitForRequest(r => new URL(r.url()).pathname === '/api/frame');
  nextStatus.release();
  await nextFrame;
  assert.match(await page.locator('#mode-feedback').textContent(), /Waiting for the camera to apply/);
  model.status.maxFps = '1';
  await page.locator('#mode-feedback').filter({hasText: 'The camera confirmed your saved settings.'}).waitFor();
  assert.deepEqual(model.errors, []);
});

test('sign-in and sign-out gate live requests and keep credentials out of URLs', async t => {
  const { page, model, origin } = await cameraPage(browser, t, { authenticated: false });
  await page.goto(origin + '/login');
  assert.equal(await page.locator('html').getAttribute('lang'), 'vi');
  await page.getByRole('button', {name: 'English', exact: true}).click();
  const username = page.getByRole('textbox', {name: 'Username'});
  assert.equal(await username.count(), 1, 'the login page has an accessible username field');
  assert.deepEqual(model.requests, []);
  const password = page.getByLabel('Password', {exact: true});
  await username.fill('user');
  await password.fill('incorrect');
  await page.getByRole('button', {name: 'Show password'}).click();
  assert.equal(await password.getAttribute('type'), 'text');
  await page.getByRole('button', {name: 'Hide password'}).click();
  await password.press('Enter');
  await page.getByRole('alert').filter({hasText: /username|password/i}).waitFor();
  assert.equal(page.url(), origin + '/login');
  assert.deepEqual(model.requests.map(r => r.path), ['/api/login']);
  const remember = page.getByRole('checkbox', {name: 'Stay signed in for 1 year on this device'});
  assert.equal(await remember.isChecked(), true);
  assert.equal(model.requests.at(-1).body.remember, '1');
  await remember.uncheck();
  await password.fill('test-only');
  await password.press('Enter');
  await painted(page, 48);
  assert.equal(model.requests.filter(r => r.path === '/api/login').at(-1).body.remember, undefined);
  assert.equal(page.url(), origin + '/');
  assert.equal(await page.locator('html').getAttribute('lang'), 'vi');
  await page.getByRole('button', {name: 'Đăng xuất'}).click();
  await page.waitForURL(origin + '/login');
  assert.equal(await page.locator('#surface img').count(), 0);
  assert.deepEqual(model.requests.filter(r => r.path === '/api/logout').map(r => r.body), [{}]);
  const count = model.requests.length;
  await delay(300);
  assert.equal(model.requests.length, count);
  assert.deepEqual(await page.evaluate(() => [localStorage.length, sessionStorage.length]), [0, 0]);
  assert.deepEqual(model.external, []);
  assert.deepEqual(model.errors, []);
});

test('a six-second sign-in keeps the button disabled with feedback until the camera accepts it', async t => {
  const pending = gate();
  const {page, model, origin} = await cameraPage(browser, t, {authenticated: false, loginGate: pending.promise});
  t.after(() => pending.release());
  await page.goto(origin + '/login');
  await page.getByRole('button', {name: 'English', exact: true}).click();
  await page.getByRole('textbox', {name: 'Username'}).fill('admin');
  await page.getByLabel('Password', {exact: true}).fill('test-only');
  const request = page.waitForRequest(request => new URL(request.url()).pathname === '/api/login');
  const submit = page.locator('#sign-in');
  await submit.click();
  await request;
  await delay(6000);
  assert.equal(await submit.isDisabled(), true, 'the camera is still checking the password');
  assert.match(await submit.textContent(), /signing in/i);
  assert.equal(await page.getByRole('alert').isVisible(), false);
  assert.deepEqual(model.requests.map(request => request.path), ['/api/login']);
  pending.release();
  await painted(page, 48);
  assert.equal(page.url(), origin + '/');
  assert.deepEqual(model.errors, []);
});

test('idle and hot cameras receive new frame requests and live waits for a decodable JPEG', async t => {
  const { page, model, origin } = await cameraPage(browser, t);
  model.status.state = 'idle';
  model.status.detection = 'person';
  model.onFrame = () => {
    if (model.status.state === 'idle') {
      Object.assign(model.status, {state: 'cooling', thermal: 'hot', tempC: 47});
    }
    return model.status.state === 'live' ? 200 : 503;
  };
  await openControls(page, origin);
  await page.locator('#frame-message').filter({hasText: /cool|hot/i}).waitFor();
  assert.equal(await page.locator('#surface img').count(), 0);
  assert.doesNotMatch(await page.locator('#detection').textContent(), /person detected/i);
  assert.doesNotMatch(await page.locator('#feed-state').textContent(), /^live$/i);
  Object.assign(model.status, {state: 'live', thermal: 'normal', tempC: 35.6});
  await painted(page, 48);
  await page.locator('#detection').filter({hasText: /person detected/i}).waitFor();
  assert.match(await page.locator('#temperature').textContent(), /35\.6\s*°C/);
  assert.match(await page.locator('#feed-state').textContent(), /^live$/i);
  model.invalidJPEG = true;
  await page.waitForFunction(() => !document.querySelector('#surface img'));
  assert.doesNotMatch(await page.locator('#feed-state').textContent(), /^live$/i);
  assert.doesNotMatch(await page.locator('#detection').textContent(), /person detected/i);
  model.invalidJPEG = false;
  Object.assign(model.status, {thermal: 'warm', tempC: null, detection: 'unavailable'});
  await painted(page, 48);
  await page.locator('#thermal').filter({hasText: /warm/i}).waitFor();
  assert.match(await page.locator('#temperature').textContent(), /unavailable|unknown/i);
  assert.match(await page.locator('#detection').textContent(), /unavailable/i);
  assert.deepEqual(model.errors, []);
});

test('switching drops the old image immediately and a late previous lens cannot replace the selected lens', async t => {
  const { page, model, origin } = await cameraPage(browser, t);
  await openControls(page, origin);
  await painted(page, 48);
  const started = gate(), oldFrame = gate(), lensWrite = gate();
  t.after(() => { oldFrame.release(); lensWrite.release(); });
  model.onFrame = async id => {
    if (id === '0') { started.release(); await oldFrame.promise; }
    return 200;
  };
  model.onLens = () => lensWrite.promise;
  await started.promise;
  const ultra = page.getByRole('button', {name: /ultrawide/i});
  await ultra.click();
  assert.equal(await page.locator('#surface img').count(), 0);
  assert.equal(await page.evaluate(() => fixtureURLs.size), 0);
  lensWrite.release();
  await painted(page, 32);
  oldFrame.release();
  await delay(350);
  assert.equal(await page.locator('#surface img').evaluate(img => img.naturalWidth), 32);
  assert.equal(await ultra.getAttribute('aria-pressed'), 'true');
  assert.match(await page.locator('#current-lens').textContent(), /ultrawide/i);
  assert.deepEqual(model.requests.filter(r => r.path === '/api/lens').map(r => r.body), [{id:'3'}]);
  model.lensError = true;
  await page.getByRole('button', {name: /auxiliary/i}).click();
  await page.locator('#lens-feedback').filter({hasText: /could not|couldn’t|couldn't/i}).waitFor();
  await painted(page, 32);
  assert.equal(await ultra.getAttribute('aria-pressed'), 'true');
  assert.deepEqual(model.errors, []);
});

test('slow polling never overlaps, hidden pages release their image, and expired frame access returns to sign-in', async t => {
  const { page, model, origin } = await cameraPage(browser, t);
  await openControls(page, origin);
  await painted(page, 48);
  const started = gate(), pending = gate();
  t.after(() => pending.release());
  model.onFrame = async () => { started.release(); await pending.promise; return 200; };
  await started.promise;
  const waiting = model.requests.length;
  await delay(1250);
  assert.equal(model.requests.length, waiting);
  await page.evaluate(() => {
    Object.defineProperty(document, 'hidden', {configurable: true, value: true});
    document.dispatchEvent(new Event('visibilitychange'));
  });
  pending.release();
  await delay(450);
  assert.equal(model.requests.length, waiting);
  assert.equal(await page.locator('#surface img').count(), 0);
  assert.equal(await page.evaluate(() => fixtureURLs.size), 0);
  model.onFrame = null;
  await page.evaluate(() => {
    delete document.hidden;
    document.dispatchEvent(new Event('visibilitychange'));
  });
  await painted(page, 48);
  model.onFrame = () => 401;
  await page.waitForURL(origin + '/login');
  assert.equal(await page.locator('#surface img').count(), 0);
  const afterRedirect = model.requests.length;
  await delay(350);
  assert.equal(model.requests.length, afterRedirect);
  assert.deepEqual(model.errors, []);
});

test('admin mode is read from the camera and a failed save can be retried', async t => {
  const { page, model, origin } = await cameraPage(browser, t);
  await openControls(page, origin);
  await painted(page, 48);
  await page.locator('summary').filter({hasText: /camera settings/i}).click();
  const viewers = page.getByRole('radio', {name: /while viewing/i});
  const always = page.getByRole('radio', {name: /continuous detection/i});
  assert.equal(await viewers.isChecked(), true);
  const save = page.getByRole('button', {name: /save settings/i});
  assert.equal(await save.isDisabled(), true);
  await always.check();
  model.settingsWriteError = true;
  await save.click();
  await page.locator('#mode-feedback').filter({hasText: /could not|couldn’t|couldn't/i}).waitFor();
  assert.equal(model.settings.mode, 'viewers');
  model.settingsWriteError = false;
  await save.click();
  await page.locator('#mode-feedback').filter({hasText: /saved/i}).waitFor();
  assert.equal(model.settings.mode, 'always');
  assert.equal(await save.isDisabled(), true);
  assert.deepEqual(model.requests.filter(r => r.path === '/api/settings' && r.method === 'POST').map(r => r.body),
    [{mode:'always'}, {mode:'always'}]);
  await page.reload();
  await openControls(page);
  await page.locator('summary').filter({hasText: /camera settings/i}).click();
  await page.waitForFunction(() => document.querySelector('input[value="always"]')?.checked);
  assert.equal(await always.isChecked(), true);
  assert.deepEqual(model.errors, []);
});

test('lens availability, keyboard controls and large text work at narrow widths', async t => {
  const { page, model, origin } = await cameraPage(browser, t);
  model.status.lenses[2].available = false;
  for (const width of [1280, 640, 320]) {
    await page.setViewportSize({ width, height: 800 });
    await openControls(page, origin);
    await painted(page, 48);
    const auxiliary = page.getByRole('button', {name: /auxiliary/i});
    assert.equal(await auxiliary.isDisabled(), true);
    assert.ok(await page.getByRole('button', {name: /main/i}).evaluate(b => b.getBoundingClientRect().height >= 44));
    await page.locator('summary').focus();
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.querySelector('details')?.open);
    const overflow = () => document.documentElement.scrollWidth > document.documentElement.clientWidth;
    assert.equal(await page.evaluate(overflow), false, 'viewer at width ' + width);
    await page.goto(origin + '/login');
    assert.equal(await page.evaluate(overflow), false, 'login at width ' + width);
  }
  assert.deepEqual(model.external, []);
  assert.deepEqual(model.errors, []);
});

test('night selection changes only the saved setting and the live light label follows the camera', async t => {
  const { page, model, origin } = await cameraPage(browser, t);
  await openControls(page, origin);
  await painted(page, 48);
  await page.locator('summary').filter({hasText: /camera settings/i}).click();
  const choice = page.getByRole('combobox', {name: 'Night mode'});
  assert.equal(await choice.inputValue(), 'auto');
  assert.match(await page.locator('#light-state').textContent(), /day/i);
  await choice.selectOption('night');
  model.settingsPending = true;
  await page.getByRole('button', {name: /save settings/i}).click();
  await page.locator('#mode-feedback').filter({hasText: /saved.*waiting/i}).waitFor();
  assert.equal(model.settings.night, 'night');
  assert.match(await page.locator('#light-state').textContent(), /day/i);
  assert.deepEqual(model.requests.filter(r => r.path === '/api/settings' && r.method === 'POST').map(r => r.body), [{night:'night'}]);
  model.status.nightActive = true;
  model.status.night = 'night';
  await page.locator('#light-state').filter({hasText: /low-light view/i}).waitFor();
  await choice.selectOption('day');
  model.settingsPending = false;
  await page.getByRole('button', {name: /save settings/i}).click();
  await page.locator('#mode-feedback').filter({hasText: /saved/i}).waitFor();
  assert.equal(model.settings.night, 'day');
  assert.deepEqual(model.errors, []);
});

test('mount rotation is saved for every viewer with presets and an exact custom angle', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  model.status.detection = 'person';
  const family = await cameraPage(browser, t, {editable: false, status: model.status});
  await Promise.all([openControls(page, origin), openControls(family.page, origin)]);
  await Promise.all([painted(page, 48), painted(family.page, 48)]);
  await page.locator('summary').click();
  const preset = page.getByRole('combobox', {name: 'Mount rotation'});
  assert.equal(await preset.count(), 1, 'the administrator can adjust the camera mount');
  assert.deepEqual(await preset.locator('option').evaluateAll(options => options.map(option => option.value)),
    ['0', '90', '180', '270', 'custom']);
  const save = page.getByRole('button', {name: 'Save settings'});
  const exact = page.getByRole('spinbutton', {name: /clockwise degrees/i});
  assert.equal(await preset.inputValue(), '0');
  assert.equal(await exact.isVisible(), false);
  assert.equal(await family.page.getByRole('combobox', {name: 'Xoay hình'}).isVisible(), false);
  const saving = gate();
  model.settingsWriteGate = saving.promise;
  try {
    await preset.selectOption('90');
    await save.click();
    assert.equal(await page.locator('#surface img').count(), 0);
    assert.equal(await page.locator('#detection').textContent(), 'Waiting for camera');
  } finally { saving.release(); }
  await Promise.all([painted(page, 32), painted(family.page, 32)]);
  assert.match(await family.page.locator('#frame-info').textContent(), /32 × 48/);
  assert.equal(await family.page.locator('#detection').textContent(), 'Đang tìm người…');
  await preset.selectOption('custom');
  // Returning to the page reads the saved 90° again while the custom editor is open.
  await page.evaluate(() => {
    window.dispatchEvent(new PageTransitionEvent('pagehide'));
    window.dispatchEvent(new PageTransitionEvent('pageshow'));
  });
  await page.locator('details:not([hidden])').waitFor();
  assert.equal(await preset.inputValue(), 'custom', 'a settings refresh preserves the open custom editor');
  for (const value of ['360', '-1', '0.5', '']) {
    await exact.fill(value);
    assert.equal(await save.isDisabled(), true, value);
  }
  await exact.fill('18');
  await save.click();
  await Promise.all([painted(page, 56), painted(family.page, 56)]);
  assert.match(await family.page.locator('#frame-info').textContent(), /56 × 46/);
  await page.reload();
  await openControls(page);
  await page.locator('summary').click();
  assert.equal(await preset.inputValue(), 'custom');
  assert.equal(await exact.inputValue(), '18');
  assert.equal(await save.isDisabled(), true);
  assert.deepEqual(model.requests.filter(r => r.path === '/api/settings' && r.method === 'POST').map(r => r.body),
    [{rotation:'90'}, {rotation:'18'}]);
  assert.deepEqual([...model.errors, ...family.model.errors], []);
});

test('view-only access keeps admin settings hidden while lenses and live information are available', async t => {
  const read = gate();
  const { page, model, origin } = await cameraPage(browser, t, {editable: false, settingsReadGate: read.promise});
  t.after(() => read.release());
  model.status.nightActive = true;
  await openControls(page, origin);
  await painted(page, 48);
  assert.equal(await page.locator('summary').isVisible(), false, 'role is not established yet');
  read.release();
  await page.locator('#light-state').filter({hasText: 'Hình ban đêm'}).waitFor();
  await page.getByRole('button', {name: /góc rộng/i}).click();
  await painted(page, 32);
  assert.equal(await page.locator('summary').isVisible(), false, 'view-only account');
  assert.match(await page.locator('#temperature').textContent(), /34,5/);
  assert.deepEqual(model.requests.filter(r => r.path === '/api/settings' && r.method === 'POST'), []);
  assert.deepEqual(model.errors, []);
});

test('an admin can change settings while the camera is offline', async t => {
  const { page, model, origin } = await cameraPage(browser, t, {statusError: true, settingsPending: true});
  await openControls(page, origin);
  await page.locator('#frame-message').filter({hasText: /cannot reach/i}).waitFor();
  await page.locator('summary').filter({hasText: /camera settings/i}).click();
  await page.getByRole('combobox', {name: 'Night mode'}).selectOption('night');
  await page.getByRole('button', {name: /save settings/i}).click();
  await page.locator('#mode-feedback').filter({hasText: /saved.*waiting/i}).waitFor();
  assert.equal(model.settings.night, 'night');
  assert.equal(await page.locator('#surface img').count(), 0);
  assert.deepEqual(model.errors, []);
});

test('keyboard lens selection keeps focus on that lens after the switch', async t => {
  const { page, origin } = await cameraPage(browser, t);
  await openControls(page, origin);
  await painted(page, 48);
  const lens = page.getByRole('button', {name: /ultrawide/i});
  await lens.focus();
  await page.keyboard.press('Enter');
  await painted(page, 32);
  assert.equal(await lens.evaluate(element => element === document.activeElement), true);
});

test('doubling the text size keeps the login and expanded controls readable on a small screen', async t => {
  const { page, origin } = await cameraPage(browser, t);
  await page.setViewportSize({width: 360, height: 800});
  const doubled = () => { document.documentElement.style.fontSize = '200%'; };
  const overflows = () => document.documentElement.scrollWidth > document.documentElement.clientWidth;
  await page.goto(origin + '/login');
  await page.evaluate(doubled);
  assert.equal(await page.evaluate(overflows), false, 'the enlarged login fits');
  await openControls(page, origin);
  await painted(page, 48);
  await page.evaluate(doubled);
  await page.locator('summary').click();
  assert.equal(await page.evaluate(overflows), false, 'the enlarged controls fit');
});

test('a second viewer switching away and back invalidates the first viewer’s picture and person result', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  model.status.detection = 'person';
  const peer = await cameraPage(browser, t, {status: model.status});
  await openControls(page, origin);
  await painted(page, 48);
  await openControls(peer.page, origin);
  await painted(peer.page, 48);
  assert.equal(await page.locator('#detection').textContent(), 'Person detected');
  const old = gate(), refresh = gate();
  t.after(() => { old.release(); refresh.release(); });
  model.onFrame = async () => { await old.promise; return 200; };
  await page.waitForRequest(r => new URL(r.url()).pathname === '/api/frame');
  await peer.page.getByRole('button', {name: /ultrawide/i}).click();
  await painted(peer.page, 32);
  await peer.page.getByRole('button', {name: /main/i}).click();
  await painted(peer.page, 48);
  model.status.detection = 'clear';
  model.onStatus = () => refresh.promise;
  const response = page.waitForResponse(r => new URL(r.url()).pathname === '/api/frame');
  old.release();
  const rejected = await response;
  assert.equal(rejected.status(), 409, 'the waiting first viewer requested the previous generation');
  const stale = new URL(rejected.url());
  assert.deepEqual(Object.fromEntries(stale.searchParams), {lens: '0', generation: '41'});
  await page.waitForFunction(() => !document.querySelector('#surface img'));
  assert.equal(await page.locator('#detection').textContent(), 'Waiting for camera');
  assert.equal(await page.evaluate(() => fixtureURLs.size), 0);
  refresh.release();
  await painted(page, 48);
  assert.equal(await page.locator('#detection').textContent(), 'No person detected');
  const frames = model.requests.filter(r => r.path === '/api/frame');
  assert.ok(frames.every(r => r.lens === '0' && r.generation !== null));
  assert.equal(frames.at(-1).generation, '43');
  assert.deepEqual(model.errors, []);
});

test('a new status generation clears a cached picture before the next frame even when the lens is unchanged', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  model.status.detection = 'person';
  await openControls(page, origin);
  await painted(page, 48);
  const freshFrame = gate();
  t.after(() => freshFrame.release());
  model.onStatus = () => {
    model.status.generation = 73;
    model.status.detection = 'clear';
    model.onStatus = null;
  };
  model.onFrame = async () => {
    if (model.status.generation === 73) await freshFrame.promise;
    return 200;
  };
  await page.waitForRequest(r => new URL(r.url()).searchParams.get('generation') === '73');
  assert.equal(await page.locator('#surface img').count(), 0);
  assert.equal(await page.locator('#detection').textContent(), 'Waiting for camera');
  freshFrame.release();
  await painted(page, 48);
  assert.equal(await page.locator('#detection').textContent(), 'No person detected');
});

test('old or malformed status cannot display an unchecked frame and the viewer recovers when a valid generation appears', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  delete model.status.generation;
  model.status.detection = 'person';
  await openControls(page, origin);
  for (const value of ['5', -1, Number.MAX_SAFE_INTEGER + 1]) {
    const update = page.waitForResponse(r => new URL(r.url()).pathname === '/api/status');
    model.status.generation = value;
    await update;
    assert.equal(await page.locator('#surface img').count(), 0);
    assert.equal(await page.locator('#detection').textContent(), 'Waiting for camera');
  }
  assert.equal(model.requests.filter(r => r.path === '/api/frame').length, 0);
  model.status.generation = Number.MAX_SAFE_INTEGER;
  await painted(page, 48);
  assert.equal(await page.locator('#detection').textContent(), 'Person detected');
  assert.equal(model.requests.filter(r => r.path === '/api/frame').at(-1).generation, '9007199254740991');
});

test('a checked frame wakes idle capture and a generation change during startup receives a fresh status and frame', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  Object.assign(model.status, {state: 'idle', generation: 0});
  model.onFrame = () => {
    if (model.status.state === 'idle') {
      Object.assign(model.status, {state: 'starting', generation: 1});
      return 409;
    }
    if (model.status.state === 'starting') {
      model.status.state = 'live';
      return 503;
    }
    return 200;
  };
  await openControls(page, origin);
  await painted(page, 48);
  assert.equal(await page.locator('#feed-state').textContent(), 'Live');
  const frames = model.requests.filter(r => r.path === '/api/frame');
  assert.deepEqual(frames.slice(0, 3).map(r => [r.lens, r.generation]), [['0', '0'], ['0', '1'], ['0', '1']]);
  assert.deepEqual(model.errors, []);
});

test('a family viewer can zoom the camera by keyboard and a second viewer discards the old crop', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {editable: false});
  const peer = await cameraPage(browser, t, {status: model.status, settings: model.settings});
  model.status.detection = 'person';
  await Promise.all([openControls(page, origin), openControls(peer.page, origin)]);
  await Promise.all([painted(page, 48), painted(peer.page, 48)]);
  const choices = page.getByRole('group', {name: /Phóng to/i}).getByRole('button');
  assert.deepEqual(await choices.allTextContents(), ['1×', '2×', '3×', '4×']);
  assert.equal(await page.getByRole('combobox', {name: /độ phân giải/i}).isVisible(), false);
  await page.setViewportSize({width: 360, height: 780});
  await page.evaluate(() => { document.documentElement.style.fontSize = '200%'; });
  for (const choice of await choices.all()) {
    const {width, height} = await choice.boundingBox();
    assert.ok(width >= 44 && height >= 44);
  }
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
  const old = gate(), next = gate(), write = gate();
  t.after(() => { old.release(); next.release(); write.release(); });
  peer.model.onFrame = async (_lens, item) => { await (item.generation === '41' ? old : next).promise; return 200; };
  await peer.page.waitForRequest(r => new URL(r.url()).pathname === '/api/frame');
  model.settingsWriteGate = write.promise;
  const two = page.getByRole('button', {name: '2×', exact: true});
  await two.focus();
  await page.keyboard.press('Enter');
  assert.equal(await page.locator('#surface img').count(), 0);
  assert.equal(await page.locator('#detection').textContent(), 'Đang chờ camera');
  write.release();
  await page.locator('#frame-info').filter({hasText: /2×/}).waitFor();
  assert.equal(await two.getAttribute('aria-pressed'), 'true');
  assert.equal(await two.evaluate(button => button === document.activeElement), true);
  const rejected = peer.page.waitForResponse(r => new URL(r.url()).pathname === '/api/frame' && r.status() === 409);
  old.release();
  await rejected;
  await peer.page.waitForRequest(r => new URL(r.url()).searchParams.get('generation') === '42');
  assert.equal(await peer.page.locator('#surface img').count(), 0);
  assert.equal(await peer.page.locator('#detection').textContent(), 'Waiting for camera');
  next.release();
  await peer.page.locator('#frame-info').filter({hasText: /2×/}).waitFor();
  for (const viewer of [page, peer.page]) {
    assert.equal(await viewer.getByRole('button', {name: '2×', exact: true}).getAttribute('aria-pressed'), 'true');
    assert.equal(await viewer.locator('#detection').textContent(), viewer === page ? 'Đang tìm người…' : 'Checking for people…');
    const pixel = await viewer.locator('#surface img').evaluate(image => {
      const ctx = document.createElement('canvas').getContext('2d');
      ctx.drawImage(image, 0, 0);
      return [...ctx.getImageData(4, 4, 1, 1).data].slice(0, 3);
    });
    assert.ok(pixel[0] > pixel[1], 'the decoded JPEG contains the second camera crop');
  }
  assert.deepEqual(model.requests.filter(r => r.path === '/api/zoom').map(r => r.body), [{zoom: '2'}]);
  assert.deepEqual([...model.errors, ...peer.model.errors], []);
});

test('the admin HD ceiling preserves the mount, other viewers’ zoom and unsaved settings', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  model.status.rotation = model.settings.rotation = '270';
  const family = await cameraPage(browser, t, {editable: false, status: model.status, settings: model.settings});
  await Promise.all([openControls(page, origin), openControls(family.page, origin)]);
  await Promise.all([painted(page, 32), painted(family.page, 32)]);
  await page.locator('summary').click();
  const resolution = page.getByRole('combobox', {name: /resolution/i});
  assert.equal(await resolution.count(), 1, 'the administrator can set the picture resolution');
  assert.equal(await resolution.inputValue(), '480');
  assert.deepEqual(await resolution.locator('option:enabled').evaluateAll(options => options.map(o => o.value)), ['480', '720', '1080']);
  assert.equal(await family.page.getByRole('combobox', {name: /độ phân giải/i}).isVisible(), false);
  await resolution.selectOption('1080');
  const night = page.getByRole('combobox', {name: 'Night mode'});
  await night.selectOption('night');
  await page.getByRole('button', {name: '2×', exact: true}).click();
  await page.locator('#frame-info').filter({hasText: /2×/}).waitFor();
  assert.equal(await resolution.inputValue(), '1080');
  assert.equal(await night.inputValue(), 'night');
  await family.page.getByRole('button', {name: '3×', exact: true}).click();
  await page.locator('#frame-info').filter({hasText: /3×/}).waitFor();
  await night.selectOption('auto');
  const saving = gate();
  t.after(() => saving.release());
  model.settingsWriteGate = saving.promise;
  await page.getByRole('button', {name: 'Save settings'}).click();
  assert.equal(await page.locator('#surface img').count(), 0);
  assert.equal(await page.locator('#detection').textContent(), 'Waiting for camera');
  saving.release();
  await Promise.all([painted(page, 1080), painted(family.page, 1080)]);
  assert.match(await family.page.locator('#frame-info').textContent(), /1080 × 1920/);
  assert.match(await family.page.locator('#frame-info').textContent(), /1080p/i);
  assert.match(await family.page.locator('#frame-info').textContent(), /3×/);
  assert.deepEqual(model.requests.filter(r => r.path === '/api/settings' && r.method === 'POST').map(r => r.body),
    [{resolution: '1080'}]);
  await family.page.getByRole('button', {name: /góc phụ/i}).click();
  await Promise.all([painted(page, 720), painted(family.page, 720)]);
  assert.equal(await resolution.inputValue(), '1080', 'one lens uses less than the global ceiling');
  for (const viewer of [page, family.page]) {
    const info = await viewer.locator('#frame-info').textContent();
    assert.match(info, /720 × 1280/);
    assert.match(info, /720p/i);
    assert.match(info, viewer === page ? /lens limit/i : /giới hạn ống kính/i);
    assert.match(info, /2×/);
    assert.equal(await viewer.getByRole('button', {name: '2×', exact: true}).getAttribute('aria-pressed'), 'true');
    assert.equal(await viewer.getByRole('button', {name: '3×', exact: true}).isEnabled(), false);
  }
  await family.page.getByRole('button', {name: /góc rộng/i}).click();
  await Promise.all([painted(page, 1080), painted(family.page, 1080)]);
  assert.match(await family.page.locator('#frame-info').textContent(), /3×/);
  assert.deepEqual([...model.errors, ...family.model.errors], []);
});

test('saved pending zoom never paints the previous crop or claims a zoom before the camera reports it', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {settingsPending: true});
  await openControls(page, origin);
  await painted(page, 48);
  const three = page.getByRole('button', {name: '3×', exact: true});
  assert.equal(await three.count(), 1, 'a viewer can request a new zoom');
  await three.click();
  await page.locator('#zoom-feedback').filter({hasText: /saved.*waiting/i}).waitFor();
  await page.waitForResponse(r => new URL(r.url()).pathname === '/api/frame');
  assert.equal(await page.locator('#surface img').count(), 0, 'a late checked JPEG from the old zoom stays off screen');
  Object.assign(model.status, {generation: 42, state: 'starting', zoom: '3', effectiveZoom: '3', appliedZoom: null});
  await page.locator('#feed-state').filter({hasText: /starting/i}).waitFor();
  assert.equal(await three.getAttribute('aria-pressed'), 'false');
  assert.doesNotMatch(await page.locator('#frame-info').textContent(), /3×/);
  Object.assign(model.status, {state: 'live', appliedZoom: 3});
  await page.locator('#frame-info').filter({hasText: /3×/}).waitFor();
  assert.equal(await three.getAttribute('aria-pressed'), 'true');
  model.settingsPending = false;
  model.settingsWriteError = true;
  await page.getByRole('button', {name: '4×', exact: true}).click();
  await page.locator('#zoom-feedback').filter({hasText: /could not|failed/i}).waitFor();
  await page.locator('#frame-info').filter({hasText: /3×/}).waitFor();
  assert.equal(await three.getAttribute('aria-pressed'), 'true');
  assert.deepEqual(model.errors, []);
});

test('older helpers keep the checked standard view and offer no unsupported HD or zoom choices', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  for (const key of ['resolution', 'zoom', 'effectiveResolution', 'effectiveZoom', 'appliedZoom']) delete model.status[key];
  delete model.settings.resolution;
  delete model.settings.zoom;
  for (const lens of model.status.lenses) { delete lens.resolutions; delete lens.maxZoom; }
  await openControls(page, origin);
  await painted(page, 48);
  const info = await page.locator('#frame-info').textContent();
  assert.match(info, /480p/i);
  assert.match(info, /48 × 32/);
  assert.match(info, /1×/);
  assert.equal(await page.getByRole('button', {name: '2×', exact: true}).isVisible(), false);
  await page.locator('summary').click();
  const resolution = page.getByRole('combobox', {name: /resolution/i});
  if (await resolution.isVisible()) {
    assert.equal(await resolution.inputValue(), '480');
    assert.equal(await resolution.locator('option[value="1080"]:enabled').count(), 0);
  }
  assert.deepEqual(model.errors, []);
});

test('4K widescreen and maximum detail show each lens’s actual picture and keep the saved choice', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {highResolution: true});
  await openControls(page, origin);
  await painted(page, 48);
  await page.locator('summary').click();
  const choice = page.getByRole('combobox', {name: /resolution/i});
  const caption = page.locator('#frame-info');
  assert.deepEqual(await choice.locator('option:enabled').evaluateAll(options => options.map(o => o.value)),
    ['480', '720', '1080', '1440', '2160', 'max']);
  assert.match(await choice.locator('[value="2160"]').textContent(), /4K widescreen/i);
  assert.match(await choice.locator('[value="max"]').textContent(), /maximum detail/i);
  await choice.selectOption('2160');
  await page.getByRole('button', {name: /save settings/i}).click();
  await painted(page, 3840);
  await page.getByRole('button', {name: /ultrawide/i}).click();
  await painted(page, 3072);
  assert.match(await caption.textContent(), /3072 × 1728.*1728p.*lens limit/i);
  assert.match(await page.locator('#resolution-hint').textContent(), /3072 × 1728/);
  assert.equal(await choice.inputValue(), '2160');
  await page.getByRole('button', {name: /auxiliary/i}).click();
  await painted(page, 1280);
  assert.match(await caption.textContent(), /1280 × 720.*720p.*lens limit/i);
  await choice.selectOption('max');
  await page.getByRole('button', {name: /save settings/i}).click();
  await painted(page, 1600);
  assert.match(await page.locator('#saved-mode').textContent(), /maximum detail/i);
  assert.match(await caption.textContent(), /1600 × 1200.*maximum detail/i);
  await page.getByRole('combobox', {name: 'Mount rotation'}).selectOption('90');
  await page.getByRole('button', {name: /save settings/i}).click();
  await painted(page, 1200);
  assert.match(await caption.textContent(), /1200 × 1600/);
  await page.getByRole('combobox', {name: 'Mount rotation'}).selectOption('0');
  await page.getByRole('button', {name: /save settings/i}).click();
  await painted(page, 1600);
  await page.getByRole('button', {name: /ultrawide/i}).click();
  await painted(page, 3264);
  assert.match(await caption.textContent(), /3264 × 2448.*maximum detail/i);
  await page.getByRole('button', {name: /main/i}).click();
  await painted(page, 4000);
  assert.match(await caption.textContent(), /4000 × 3000.*maximum detail/i);
  model.status.effectiveResolution = '1440';
  model.status.generation++;
  await painted(page, 2560);
  assert.match(await caption.textContent(), /2560 × 1440.*1440p/);
  assert.doesNotMatch(await caption.textContent(), /maximum detail|lens limit/i);
  assert.equal(await choice.inputValue(), 'max');
  assert.deepEqual(model.errors, []);
});

test('a warm maximum-detail camera reporting half a frame per second is polled at its reported rate', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {highResolution: true});
  Object.assign(model.status, {resolution: 'max', effectiveResolution: '3000', thermal: 'warm', fps: 0.5});
  model.settings.resolution = 'max';
  const times = [];
  model.onFrame = () => { times.push(performance.now()); return 200; };
  await openControls(page, origin);
  await painted(page, 4000);
  await page.waitForResponse(r => new URL(r.url()).pathname === '/api/frame');
  assert.ok(times[1] - times[0] >= 1850, 'allow the camera time to produce a new full-size JPEG');
  assert.deepEqual(model.errors, []);
});

test('a fresh capture with an unconfirmed or different sensor crop stays visible and shows what the camera measured', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {settingsPending: true});
  await openControls(page, origin);
  await painted(page, 48);
  const four = page.getByRole('button', {name: '4×', exact: true});
  await four.click();
  await page.locator('#zoom-feedback').filter({hasText: /saved.*waiting/i}).waitFor();
  Object.assign(model.status, {zoom: '4', effectiveZoom: '4', appliedZoom: null, resolution: '1080', effectiveResolution: '480'});
  await page.waitForResponse(r => new URL(r.url()).pathname === '/api/frame');
  assert.equal(await page.locator('#surface img').count(), 0, 'the previous capture cannot prove a crop change');
  model.status.generation++;
  await painted(page, 48);
  const info = page.locator('#frame-info');
  assert.match(await info.textContent(), /zoom unconfirmed/i);
  assert.match(await info.textContent(), /480p/);
  assert.doesNotMatch(await info.textContent(), /lens limit|4×/i, 'the main lens supports the saved HD ceiling');
  assert.equal(await four.getAttribute('aria-pressed'), 'false');
  // A second zoom starts another capture. This lens reports less than requested.
  await page.getByRole('button', {name: '3×', exact: true}).click();
  await page.locator('#zoom-feedback').filter({hasText: /saved.*waiting/i}).waitFor();
  model.status.generation++;
  Object.assign(model.status, {zoom: '3', effectiveZoom: '3', appliedZoom: 1.8});
  await info.filter({hasText: /1\.8×/}).waitFor();
  assert.equal(await page.getByRole('button', {name: '3×', exact: true}).getAttribute('aria-pressed'), 'false');
  assert.deepEqual(model.errors, []);
});

test('an administrator sees the current saved resolution when another administrator supersedes a pending HD change', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {settingsPending: true});
  const other = await cameraPage(browser, t, {status: model.status, settings: model.settings});
  await Promise.all([openControls(page, origin), openControls(other.page, origin)]);
  await Promise.all([painted(page, 48), painted(other.page, 48)]);
  await Promise.all([page.locator('summary').click(), other.page.locator('summary').click()]);
  const resolution = page.getByRole('combobox', {name: /resolution/i});
  await resolution.selectOption('1080');
  await page.getByRole('button', {name: 'Save settings'}).click();
  const feedback = page.locator('#mode-feedback');
  await feedback.filter({hasText: /saved.*waiting/i}).waitFor();
  assert.equal(await page.locator('#surface img').count(), 0);
  await other.page.getByRole('combobox', {name: /resolution/i}).selectOption('720');
  await other.page.getByRole('button', {name: 'Save settings'}).click();
  await Promise.all([painted(page, 1280), painted(other.page, 1280)]);
  assert.equal(await resolution.inputValue(), '720');
  assert.doesNotMatch(await feedback.textContent(), /waiting|confirmed your/i);
  assert.deepEqual([...model.errors, ...other.model.errors], []);
});
