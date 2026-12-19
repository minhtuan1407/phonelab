const {chromium} = require('playwright-core');
const assert = require('node:assert/strict');

(async () => {
  const url = new URL(process.argv[2]);
  assert.equal(url.hostname, '127.0.0.1');
  const origin = 'https://camera.lab.example.org';
  const browser = await chromium.launch(process.env.CHROME_BIN ?
    {executablePath: process.env.CHROME_BIN} : {channel: 'chrome'});
  try {
    const context = await browser.newContext({serviceWorkers: 'block'});
    let network = 'home';
    await context.route('**/*', async route => {
      const req = route.request(), target = new URL(req.url());
      if (target.origin !== origin) return route.abort();
      // Avoid capture and media UI. The browser enrollment script runs as deployed.
      if (target.pathname === '/static/app.js') {
        return route.fulfill({contentType: 'text/javascript', body: ''});
      }
      const headers = {...await req.allHeaders(), 'x-fixture-route': network};
      delete headers.host;
      const response = await route.fetch({url: url.origin + target.pathname,
        headers, maxRedirects: 0});
      await route.fulfill({response});
    });
    const page = await context.newPage();
    page.setDefaultTimeout(6000);
    const check = async (path, navigate) => {
      const [resp] = await Promise.all([
        page.waitForResponse(r => r.url().endsWith('/api/browser/' + path)),
        navigate(),
      ]);
      assert.equal(resp.status(), 204, path);
    };
    await check('pair', () => page.goto(origin + '/'));
    await context.clearCookies();
    network = 'public';
    await check('resume', () => page.goto(origin + '/login'));
    await page.waitForURL(origin + '/');
    assert.equal(await page.locator('html').getAttribute('lang'), 'vi');
    assert.equal(await page.locator('#surface').count(), 1);
    // A remembered browser keeps its role even when it qualifies as a guest.
    await context.clearCookies();
    network = 'guest';
    await check('resume', () => page.goto(origin + '/'));
    await page.waitForSelector('html:not(:has(meta[name="camera-browser"])) body.camera-page');
    assert.equal(await page.locator('meta[name="camera-browser"]').count(), 0);
    network = 'public';
    const status = await page.evaluate(async () => {
      const r = await fetch('/api/logout', {method: 'POST',
        headers: {'X-Camera-Request':'1', 'Content-Type':'application/json'}, body:'{}'});
      return r.status;
    });
    assert.equal(status, 200);
    await context.clearCookies();
    const denied = page.waitForResponse(r => r.url().endsWith('/api/browser/challenge'));
    await page.goto(origin + '/login');
    assert.equal((await denied).status(), 403);
    assert.equal(await page.locator('#login-form').count(), 1);
  } finally {
    await browser.close();
  }
})().catch(err => {console.error(err);process.exitCode = 1;});
