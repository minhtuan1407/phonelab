const {before, after, test} = require('node:test');
const assert = require('node:assert/strict');
const {existsSync} = require('node:fs');
const {chromium, firefox, webkit} = require('playwright-core');
const {cameraPage, gate, openControls} = require('./camera-fixture.cjs');

let browser;
before(async () => {
  browser = await chromium.launch(process.env.CHROME_BIN ? {executablePath: process.env.CHROME_BIN} : {channel: 'chrome'});
});
after(async () => browser?.close());

test('the public login starts in Vietnamese and the account chooses the language after sign-in', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {authenticated: false, locale: 'vi-VN'});
  await page.goto(origin + '/login');
  assert.equal(await page.locator('html').getAttribute('lang'), 'vi');
  await page.getByRole('heading', {name: 'Đăng nhập'}).waitFor();
  const username = page.getByRole('textbox', {name: 'Tên đăng nhập'});
  const password = page.getByLabel('Mật khẩu', {exact: true});
  await page.getByRole('button', {name: 'Đăng nhập', exact: true}).click();
  assert.match(await username.evaluate(input => input.validationMessage), /tên đăng nhập/i);
  await username.fill('admin');
  await password.fill('incorrect');
  await page.getByRole('button', {name: 'Hiện mật khẩu'}).click();
  await password.press('Enter');
  await page.getByRole('alert').filter({hasText: /tên đăng nhập hoặc mật khẩu chưa đúng/i}).waitFor();
  assert.equal(await password.inputValue(), '');
  await page.getByRole('button', {name: 'English', exact: true}).click();
  await page.getByRole('alert').filter({hasText: /username and password/i}).waitFor();
  assert.equal(await page.getByRole('textbox', {name: 'Username'}).inputValue(), 'admin');
  await page.getByRole('button', {name: 'Tiếng Việt', exact: true}).click();
  await password.fill('test-only');
  await password.press('Enter');
  await page.getByRole('heading', {name: 'Live view', exact: true}).waitFor();
  assert.equal(await page.locator('html').getAttribute('lang'), 'en');
  assert.match(await page.title(), /Live view/);
  await openControls(page);
  await page.locator('summary').filter({hasText: 'Camera settings'}).waitFor();
  assert.deepEqual(model.errors, []);
});

test('family labels, live descriptions and setup messages follow the session even on an English mobile browser', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {editable: false, locale: 'en-US'});
  Object.assign(model.status, {detection: 'person', nightActive: true, fps: 2.5, tempC: 39.2, thermal: 'warm'});
  model.status.lenses[2].available = false;
  await page.setViewportSize({width: 320, height: 760});
  await openControls(page, origin);
  await page.getByRole('heading', {name: 'Xem trực tiếp'}).waitFor();
  assert.match(await page.title(), /Xem trực tiếp/);
  await page.getByRole('region', {name: 'Camera trực tiếp'}).waitFor();
  await page.getByRole('img', {name: /hình ảnh trực tiếp từ góc chính/i}).waitFor();
  assert.equal(await page.getByRole('button', {name: /góc phụ.*chưa dùng được/i}).isDisabled(), true);
  assert.equal(await page.locator('#feed-state').textContent(), 'Trực tiếp');
  assert.equal(await page.locator('dd > #detection[role="status"]').count(), 1);
  assert.equal(await page.locator('#light-state').textContent(), 'Hình ban đêm');
  assert.equal(await page.locator('#thermal').textContent(), 'Máy hơi nóng');
  assert.match(await page.locator('#frame-info').textContent(), /2,5 hình\/giây/);
  assert.match(await page.locator('#temperature').textContent(), /39,2\s*°C/);
  assert.match(await page.locator('#detection').textContent(), /có người/i);
  await page.getByRole('button', {name: 'Nói chuyện', exact: true}).waitFor();
  assert.equal(await page.locator('summary').isVisible(), false);
  await page.evaluate(() => { document.documentElement.style.fontSize = '200%'; });
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
  model.lensError = true;
  await page.getByRole('button', {name: /góc rộng/i}).click();
  await page.locator('#lens-feedback').filter({hasText: /chưa đổi được góc nhìn/i}).waitFor();
  Object.assign(model.status, {state: 'unavailable', message: 'Camera permission required on the phone'});
  await page.locator('#frame-detail').filter({hasText: /cho phép.*camera.*điện thoại/i}).waitFor();
  assert.deepEqual(model.external, []);
  assert.deepEqual(model.errors, []);
});

test('the family can turn the light on and off by keyboard and sees only confirmed changes', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {editable: false});
  const accepted = gate();
  t.after(() => accepted.release());
  model.onLight = async state => {
    await accepted.promise;
    model.status.light = state === 'on' ? 'starting' : 'stopping';
    return {status: 200};
  };
  await page.goto(origin);
  const on = page.getByRole('button', {name: 'Bật đèn', exact: true});
  await on.waitFor();
  await page.locator('#light-feedback').filter({hasText: /đèn đã tắt/i}).waitFor();
  assert.match(await on.getAttribute('aria-describedby'), /light-hint/);
  assert.match(await page.locator('#light-hint').textContent(), /tự tắt.*60 giây/i);
  const size = await on.boundingBox();
  assert.ok(size.width >= 44 && size.height >= 44);
  await on.focus();
  const write = page.waitForRequest(r => new URL(r.url()).pathname === '/api/light');
  await page.keyboard.press('Enter');
  await write;
  assert.equal(await on.isDisabled(), true);
  assert.doesNotMatch(await page.locator('#light-feedback').textContent(), /đèn đang bật|đèn đã bật/i);
  accepted.release();
  const off = page.getByRole('button', {name: 'Tắt đèn', exact: true});
  await off.waitFor();
  await page.locator('#light-feedback').filter({hasText: /đang bật đèn/i}).waitFor();
  assert.equal(await off.evaluate(button => button === document.activeElement), true);
  Object.assign(model.status, {light: 'on', lightSeconds: 48});
  await page.locator('#light-feedback').filter({hasText: /đèn đang bật/i}).waitFor();
  await page.locator('#light-time').filter({hasText: /48 giây/i}).waitFor();
  await off.click();
  await page.locator('#light-feedback').filter({hasText: /đang tắt đèn/i}).waitFor();
  model.status.light = 'off';
  await page.locator('#light-feedback').filter({hasText: /đèn đã tắt/i}).waitFor();
  assert.deepEqual(model.requests.filter(r => r.path === '/api/light').map(r => r.body), [{state: 'on'}, {state: 'off'}]);
  assert.deepEqual(model.errors, []);
});

test('English and Vietnamese viewers see the same light, its automatic cutoff and the reason when it is unavailable', async t => {
  const family = await cameraPage(browser, t, {editable: false});
  const admin = await cameraPage(browser, t, {status: family.model.status, locale: 'vi-VN'});
  const {page, model} = family;
  await Promise.all([page.goto(family.origin), admin.page.goto(admin.origin)]);
  const englishOn = admin.page.getByRole('button', {name: 'Turn light on', exact: true});
  await englishOn.click();
  await page.getByRole('button', {name: 'Tắt đèn', exact: true}).waitFor();
  await admin.page.locator('#light-feedback').filter({hasText: 'The light is on.'}).waitFor();
  Object.assign(model.status, {light: 'off', lightSeconds: 0});
  await page.locator('#light-feedback').filter({hasText: /đèn đã tắt/i}).waitFor();
  await admin.page.locator('#light-feedback').filter({hasText: 'The light is off.'}).waitFor();
  assert.deepEqual(family.model.requests.filter(r => r.path === '/api/light'), []);
  Object.assign(model.status, {state: 'cooling', thermal: 'hot', light: 'unavailable', lightReason: 'thermal'});
  await page.locator('#light-feedback').filter({hasText: /nguội/i}).waitFor();
  assert.equal(await page.getByRole('button', {name: 'Bật đèn', exact: true}).isDisabled(), true);
  Object.assign(model.status, {state: 'live', thermal: 'warm', light: 'off', lightReason: ''});
  await page.locator('#light-feedback').filter({hasText: /đèn đã tắt/i}).waitFor();
  assert.equal(await page.getByRole('button', {name: 'Bật đèn', exact: true}).isEnabled(), true);
  await openControls(page);
  await page.getByRole('button', {name: /góc rộng/i}).click();
  await page.locator('#light-feedback').filter({hasText: /chọn.*góc chính/i}).waitFor();
  assert.equal(await page.getByRole('button', {name: 'Bật đèn', exact: true}).isDisabled(), true);
  await admin.page.locator('#light-feedback').filter({hasText: /main lens/i}).waitFor();
  assert.deepEqual([...model.errors, ...admin.model.errors], []);
});

test('a family light request distinguishes a failed connection, a refused change and an expired session', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {editable: false});
  await page.goto(origin);
  const button = page.getByRole('button', {name: 'Bật đèn', exact: true});
  model.onLight = () => ({status: 503, body: {error: 'Camera unavailable.'}});
  await button.click();
  await page.locator('#light-feedback').filter({hasText: /chưa rõ/i}).waitFor();
  model.onLight = () => {
    Object.assign(model.status, {light: 'unavailable', lightReason: 'stream'});
    return {status: 409};
  };
  await button.click();
  await page.locator('#light-feedback').filter({hasText: /chế độ xem/i}).waitFor();
  assert.equal(await button.isDisabled(), true);
  Object.assign(model.status, {light: 'off', lightReason: ''});
  model.onLight = () => ({status: 401, body: {error: 'Sign in'}});
  await button.click();
  await page.waitForURL(origin + '/login');
  await page.getByRole('heading', {name: 'Đăng nhập'}).waitFor();
  assert.deepEqual(model.errors, []);
});

test('an unconfirmed handset light turn can be retried by hand once the supporting lens is ready', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {editable: false});
  Object.assign(model.status, {light: 'unavailable', lightReason: 'unconfirmed'});
  await page.goto(origin);
  const button = page.getByRole('button', {name: 'Bật đèn', exact: true});
  await page.locator('#light-feedback').filter({hasText: /chưa rõ/i}).waitFor();
  assert.equal(await button.isEnabled(), true);
  assert.deepEqual(model.requests.filter(r => r.path === '/api/light'), []);
  Object.assign(model.status, {thermal: 'unknown'});
  await page.locator('#light-feedback').filter({hasText: /kiểm tra nhiệt độ/i}).waitFor();
  assert.equal(await button.isDisabled(), true);
  Object.assign(model.status, {thermal: 'normal'});
  await button.click();
  await page.locator('#light-feedback').filter({hasText: /đèn đang bật/i}).waitFor();
  assert.deepEqual(model.requests.filter(r => r.path === '/api/light').map(r => r.body), [{state: 'on'}]);
});

test('a slow camera frame cannot keep a light countdown or confirmed on state past its deadline', async t => {
  const {page, model, origin} = await cameraPage(browser, t);
  const frame = gate(), started = gate();
  t.after(() => frame.release());
  Object.assign(model.status, {light: 'on', lightSeconds: 2});
  model.onFrame = async () => { started.release(); await frame.promise; return 200; };
  await page.clock.install();
  await page.goto(origin);
  await started.promise;
  const time = page.locator('#light-time');
  const feedback = page.locator('#light-feedback');
  const off = page.getByRole('button', {name: 'Turn light off', exact: true});
  await time.filter({hasText: '2 seconds left.'}).waitFor();
  await page.evaluate(() => {
    window.lightChanges = {time: 0, feedback: 0};
    for (const key of Object.keys(lightChanges)) {
      new MutationObserver(() => lightChanges[key]++).observe(document.getElementById('light-' + key), {childList: true});
    }
  });
  await page.clock.fastForward(1100);
  assert.equal(await time.textContent(), '1 second left.');
  assert.equal(await feedback.textContent(), 'The light is on.');
  assert.deepEqual(await page.evaluate(() => lightChanges), {time: 1, feedback: 0});
  await page.clock.fastForward(1100);
  assert.equal(await time.textContent(), '');
  assert.match(await feedback.textContent(), /waiting.*confirm/i);
  assert.equal(await off.getAttribute('data-active'), 'false');
  assert.equal(await off.isEnabled(), true);
  assert.deepEqual(await page.evaluate(() => lightChanges), {time: 2, feedback: 1});
  assert.deepEqual(model.requests.filter(r => r.path === '/api/light'), []);
  await off.click();
  await feedback.filter({hasText: 'The light is off.'}).waitFor();
  assert.deepEqual(model.requests.filter(r => r.path === '/api/light').map(r => r.body), [{state: 'off'}]);
  assert.deepEqual(model.errors, []);
});

test('keyboard focus stays on the light during shutdown unless the viewer moves it', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {editable: false});
  const button = page.locator('#light-toggle');
  const feedback = page.locator('#light-feedback');
  const other = page.getByRole('button', {name: 'Đăng xuất'});
  model.onLight = () => {
    Object.assign(model.status, {light: 'stopping', lightSeconds: 0});
    return {status: 200};
  };
  await page.goto(origin);
  for (const move of [false, true]) {
    Object.assign(model.status, {light: 'on', lightSeconds: 30});
    await feedback.filter({hasText: 'Đèn đang bật.'}).waitFor();
    await button.focus();
    await page.keyboard.press('Space');
    await feedback.filter({hasText: 'Đang tắt đèn…'}).waitFor();
    assert.equal(await button.isDisabled(), true);
    assert.equal(await button.evaluate(node => node === document.activeElement), true);
    await page.keyboard.press('Enter');
    if (move) await other.focus();
    model.status.light = 'off';
    await feedback.filter({hasText: 'Đèn đã tắt.'}).waitFor();
    assert.equal(await (move ? other : button).evaluate(node => node === document.activeElement), true);
  }
  assert.deepEqual(model.requests.filter(r => r.path === '/api/light').map(r => r.body), [{state: 'off'}, {state: 'off'}]);
  assert.deepEqual(model.errors, []);
});

for (const [engine, executablePath] of [[firefox, process.env.FIREFOX_BIN], [webkit, process.env.WEBKIT_BIN]]) {
  test(`a family viewer can see the picture and control the light in ${engine.name()}`, {
    skip: executablePath || existsSync(engine.executablePath()) ? false : `Install the Playwright ${engine.name()} browser to run this check`,
  }, async t => {
    const mobile = await engine.launch({executablePath});
    t.after(() => mobile.close());
    const {page, model, origin} = await cameraPage(mobile, t, {editable: false, locale: 'en-US'});
    await page.setViewportSize({width: 320, height: 780});
    await page.goto(origin);
    await page.getByRole('img', {name: /hình ảnh trực tiếp từ góc chính/i}).waitFor();
    await page.getByRole('button', {name: 'Bật đèn', exact: true}).click();
    await page.locator('#light-feedback').filter({hasText: 'Đèn đang bật.'}).waitFor();
    await page.getByRole('button', {name: 'Tắt đèn', exact: true}).click();
    await page.locator('#light-feedback').filter({hasText: 'Đèn đã tắt.'}).waitFor();
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
    assert.deepEqual(model.errors, []);
  });
}

test('viewing starts with the feed and light, and controls expand without changing camera settings', async t => {
  const {page, model, origin} = await cameraPage(browser, t, {editable: false});
  await page.setViewportSize({width: 360, height: 740});
  await page.goto(origin);
  await page.getByRole('img').waitFor();
  const button = page.getByRole('button', {name:'Tùy chọn', exact:true});
  const light = page.getByRole('button', {name:'Bật đèn', exact:true});
  assert.equal(await button.getAttribute('aria-expanded'), 'false');
  assert.equal(await page.locator('#controls, #intercom-panel').filter({visible:true}).count(),0);
  const video = await page.locator('.stage').boundingBox();
  const box = await light.boundingBox();
  const talk = await page.getByRole("button", {name:"Nói chuyện", exact:true}).boundingBox();
  assert.ok(talk.x > box.x && talk.y === box.y && talk.height >= 44);
  assert.equal(await page.getByRole("button", {name:"Xem lại"}).getAttribute("aria-pressed"), "false");
  assert.ok(box.height>=44 && box.y-video.y-video.height<24 && box.y>=video.y+video.height);
  await button.click();
  assert.equal(await page.getByRole('button', {name:'Thu gọn'}).getAttribute('aria-expanded'), 'true');
  await page.locator('.lens-panel').waitFor();
  await page.locator('.intercom').waitFor();
  await page.keyboard.press('Escape');
  assert.equal(await button.getAttribute('aria-expanded'), 'false');
  assert.equal(await button.evaluate(el=>el===document.activeElement),true);
  assert.ok(await light.isVisible());
  assert.equal(model.requests.some(r=>r.method==='POST'),false);
  assert.deepEqual(model.errors,[]);
});

test('guest can return to live without leaving the camera or entering a password', async t => {
  const {page, model, origin} = await cameraPage(browser,t,{editable:false});
  await page.route('**/api/history', route => route.fulfill({status:403,json:{}}));
  await page.goto(origin);
  await page.locator('#surface img').waitFor();
  await page.locator('#view-playback').click();
  await page.getByRole('link',{name:'Đăng nhập'}).waitFor();
  assert.equal(await page.locator('#player').isVisible(),false);
  assert.equal(await page.locator('#view-playback').getAttribute('aria-pressed'),'true');
  await page.locator('#view-live').click();
  await page.locator('#surface img').waitFor();
  assert.equal(await page.locator('#view-live').getAttribute('aria-pressed'),'true');
  assert.deepEqual(model.errors,[]);
});

test('a cooling camera never looks live and offers one tap to recordings', async t => {
  const {page, model, origin} = await cameraPage(browser,t,{editable:false});
  Object.assign(model.status,{state:'idle', thermal:'hot', light:'unavailable', lightReason:'thermal'});
  await page.route('**/api/history', route => route.fulfill({status:403,json:{}}));
  await page.setViewportSize({width:360,height:760});
  await page.goto(origin);
  await page.locator('#see-recordings').waitFor();
  assert.equal(await page.locator('#feed-state').isVisible(),false);
  assert.equal(await page.locator('#expand-live').isVisible(),false);
  await page.getByRole('button',{name:'Xem video đã ghi'}).click();
  await page.locator('#history-login').waitFor();
  assert.equal(await page.locator('#view-playback').getAttribute('aria-pressed'),'true');
  assert.deepEqual(model.errors,[]);
});

test('the viewer loses the live badge while hot and returns to a fresh picture without reloading', async t => {
  const {page, model, origin} = await cameraPage(browser,t,{editable:false});
  await page.goto(origin);
  await page.locator('#feed-state[data-tone="live"]').waitFor();
  const initial = await page.locator('#surface img').getAttribute('src');
  const active = {...model.status};
  Object.assign(model.status,{state:'cooling',thermal:'hot',light:'unavailable',lightReason:'thermal'});
  await page.locator('#see-recordings').waitFor();
  assert.equal(await page.locator('#feed-state').isVisible(),false);
  assert.equal(await page.locator('#surface img').isVisible(),false);
  Object.assign(model.status,active);
  await page.locator('#feed-state[data-tone="live"]').waitFor();
  assert.notEqual(await page.locator('#surface img').getAttribute('src'),initial);
  assert.equal(await page.locator('#see-recordings').isVisible(),false);
  assert.deepEqual(model.errors,[]);
});

test('full screen in the tab keeps the two call and light controls and has a keyboard exit',async t=>{
  const {page,model,origin} = await cameraPage(browser,t,{editable:false});
  await page.addInitScript(()=>Object.defineProperty(document,'fullscreenEnabled',{value:false}));
  await page.setViewportSize({width:390,height:812});
  await page.goto(origin);
  await page.locator('#expand-live').click();
  await page.locator('.monitor.expanded').waitFor();
  for (const id of ['light-toggle','audio-call','expand-live']) {
    const box=await page.locator('#'+id).boundingBox();
    assert.ok(box.height>=44 && box.y+box.height<=812);
  }
  assert.equal(await page.locator('#view-live').evaluate(b=>!!b.closest('[inert]')),true);
  await page.keyboard.press('Escape');
  assert.equal(await page.locator('.monitor.expanded').count(),0);
  assert.equal(await page.locator('#expand-live').evaluate(b=>document.activeElement===b),true);
  assert.deepEqual(model.errors,[]);
});
