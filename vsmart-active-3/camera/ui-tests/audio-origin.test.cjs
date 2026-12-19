const {test} = require('node:test');
const assert = require('node:assert/strict');
const {createServer} = require('node:http');
const {existsSync} = require('node:fs');
const {readFile} = require('node:fs/promises');
const {join} = require('node:path');
const {chromium, firefox, webkit} = require('playwright-core');

// Use a real HTTP listener. Request interception can change the headers Playwright reports.
for (const [engine, executablePath] of [
  [chromium, process.env.CHROME_BIN], [firefox, process.env.FIREFOX_BIN], [webkit, process.env.WEBKIT_BIN],
]) {
  const name = engine.name();
  const available = engine === chromium || executablePath || existsSync(engine.executablePath());
  test(`the camera accepts private audio requests from ${name} without a Referer`, {
    skip: available ? false : `Install the Playwright ${name} browser to run this check`,
  }, async t => {
    const script = await readFile(join(__dirname, '../web/static/intercom.js'));
    const requests = [];
    const server = createServer((req, res) => {
      if (req.url === '/') {
        res.writeHead(200, {'Content-Type': 'text/html', 'Referrer-Policy': 'no-referrer'});
        res.end('<script src="/static/intercom.js"></script>');
      } else if (req.url === '/static/intercom.js') {
        res.writeHead(200, {'Content-Type': 'text/javascript'}).end(script);
      } else if (req.url.startsWith('/api/audio/')) {
        requests.push({origin: req.headers.origin, referer: req.headers.referer, id: req.headers['x-talk-id'],
          call: req.headers['x-camera-call'], stream: req.headers['x-camera-listen-stream'], accept: req.headers.accept});
        if (req.method !== 'POST' || req.headers.origin !== origin || req.headers['x-camera-request'] !== '1') {
          res.writeHead(403).end();
        } else if (req.url.startsWith('/api/audio/listen?')) {
          res.writeHead(200, {'Content-Type': 'application/octet-stream'}).end(Buffer.alloc(6404));
        } else {
          res.writeHead(200, {'Content-Type': 'application/json'}).end('{"ok":true}');
        }
      } else {
        res.writeHead(404).end();
      }
    });
    await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
    const origin = 'http://127.0.0.1:' + server.address().port;
    t.after(() => new Promise(resolve => { server.close(resolve); server.closeAllConnections(); }));
    const options = {executablePath};
    if (engine === chromium && !executablePath) options.channel = 'chrome';
    const browser = await engine.launch(options);
    t.after(() => browser.close());
    const page = await browser.newPage();
    await page.goto(origin);
    const statuses = await page.evaluate(async () => {
      const id = '0123456789abcdef';
      const results = [];
      for (const [path, options] of [
        ['talk/start', {id}], ['listen?after=0', {id, onPacket() {}}], ['talk/data', {id, data: new Uint8Array(6400)}],
        ['talk/stop', {id, keepalive: true}],
      ]) {
        try { await postCameraAudio(path, options); results.push(200); }
        catch (error) { results.push(error.status); }
      }
      return results;
    });
    assert.deepEqual(requests.map(r => r.origin), Array(4).fill(origin));
    assert.deepEqual(requests.map(r => r.referer), Array(4).fill(undefined));
    assert.deepEqual(requests.map(r => r.id), Array(4).fill('0123456789abcdef'));
    assert.deepEqual(requests.map(r => r.call), ['1', '1', undefined, undefined]);
    assert.deepEqual(requests.map(r => r.stream), [undefined, '1', undefined, undefined]);
    assert.equal(requests[1].accept, 'application/octet-stream');
    assert.deepEqual(statuses, [200, 200, 200, 200]);
  });
}
