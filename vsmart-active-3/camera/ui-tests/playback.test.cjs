const {after, before, test} = require('node:test');
const assert = require('node:assert/strict');
const {chromium} = require('playwright-core');
const {cameraPage, gate} = require('./camera-fixture.cjs');

let browser;
before(async () => {
  browser = await chromium.launch(process.env.CHROME_BIN ? {executablePath:process.env.CHROME_BIN} : {channel:'chrome'});
});
after(async () => browser?.close());

const checked = Date.parse('2026-12-14T00:03:00+07:00');
const item = (minutesAgo, duration=60000, audio=true) => {
  const start = checked - minutesAgo * 60000;
  return {start, duration, name:start+'-'+duration+'-'+(audio ? 'a' : 'v')+'.mp4', audio};
};
async function playback(t, items, options={}) {
  const {page, model, origin} = await cameraPage(browser,t,{editable:false, timezoneId:'America/New_York',...options});
  await page.setViewportSize({width:320, height:750});
  const status = {checked,items,state:'recording',audio:true,fps:2};
  let code = 200;
  await page.addInitScript(() => {
    // Control media events independently of test runner codec support.
    const proto = HTMLMediaElement.prototype;
    Object.defineProperties(proto, {
      paused:{get(){ return this.dataset.started !== 'yes'; }},
      ended:{get(){ return this.dataset.ended === 'yes'; }},
      currentTime:{get(){ return Number(this.dataset.seconds || 0); },set(seconds){ this.dataset.seconds = String(seconds); }},
    });
    proto.play = async function () {
      this.dataset.started='yes';
      this.dataset.ended='no';
      this.dispatchEvent(new Event('play'));
    };
    proto.pause = function () {
      this.dataset.started='no';
      this.dispatchEvent(new Event('pause'));
    };
    proto.load = () => {};
  });
  await page.route('**/api/history', route => route.fulfill({status:code,json:status}));
  await page.route('**/api/history/*.mp4', () => {}); // Leave media requests pending.
  await page.goto(origin);
  await page.click('#view-playback');
  await page.locator('#player').waitFor();
  const video = page.locator('video');
  const end = () => video.evaluate(node => {
    node.dataset.ended='yes';
    node.dispatchEvent(new Event('ended'));
  });
  const refresh = async (responseCode=200) => {
    code = responseCode;
    const response = page.waitForResponse(r=>new URL(r.url()).pathname==='/api/history');
    await page.evaluate(()=>document.dispatchEvent(new Event('visibilitychange')));
    await response;
  };
  return {page, video, model, status, end, refresh};
}

test('Vietnam midnight, preset and explicit dates, auto-advance, gaps and HDD removal', async t => {
  const {page,video,model,status,end,refresh} = await playback(t,[item(6),item(5),item(2)]);
  assert.notEqual(await video.getAttribute('data-started'),'yes');
  assert.match(await page.locator('#when').textContent(),/Hôm nay · 00:01/);
  assert.match(await page.locator('#day-label').textContent(),/14\/12/);
  assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth <= innerWidth),true);
  await page.click('#pick-time');
  assert.equal(await page.locator('[data-minutes="15"]').isVisible(),false);
  await page.getByRole('button',{name:'5 phút trước',exact:true}).click();
  assert.match(await page.locator('#when').textContent(),/Hôm qua · 23:58/);
  assert.match(await page.locator('#day-label').textContent(),/13\/12/);
  assert.equal(await video.getAttribute('data-started'),'yes');
  await end();
  assert.match(await page.locator('#guidance').textContent(),/ngừng ghi/);
  await page.click('#pick-time');
  assert.equal(await page.locator('#day').inputValue(),'1');
  await page.fill('#clock','23:57');
  await page.click('#search button[type=submit]');
  assert.equal(await page.locator('#rewind').isDisabled(),true);
  await end();
  assert.match(await page.locator('#when').textContent(),/23:58/);
  await page.click('#pick-time');
  await page.selectOption('#day','0');
  await page.fill('#clock','00:00');
  await page.click('#search button[type=submit]');
  assert.match(await page.locator('#guidance').textContent(),/Không có video/);
  assert.equal(await video.isVisible(),false);
  assert.equal(await page.locator('#play').isDisabled(),true);
  await page.click('#next');
  assert.match(await page.locator('#when').textContent(),/00:01/);
  status.items = [];
  status.state = 'offline';
  await refresh();
  await page.getByText(/Chưa kết nối được ổ cứng/).waitFor();
  assert.equal(await video.getAttribute('src'),null);
  assert.equal(await page.locator('#period-list button').count(),0);
  assert.deepEqual(model.errors,[]);
});

test('the clock and skip buttons cross file boundaries, and scrubbing commits once', async t => {
  const {page,video,model} = await playback(t,[item(3),item(2),item(1)], {editable:true});
  assert.equal(await page.locator('#period-list button').count(),1);
  assert.equal(await page.locator('#coverage rect').count(),1);
  await page.getByRole('button',{name:'Back 10 sec',exact:true}).click();
  assert.equal(await video.getAttribute('src'),'/api/history/'+item(2).name);
  assert.equal(await video.getAttribute('data-seconds'),'50');
  assert.equal(await page.locator('#when').textContent(),'Today · 00:01:50');
  await page.getByRole('button',{name:'Forward 10 sec',exact:true}).click();
  assert.equal(await video.getAttribute('src'),'/api/history/'+item(1).name);
  assert.equal(await page.locator('#when').textContent(),'Today · 00:02:00');
  await page.click('#play');
  assert.equal(await video.getAttribute('data-started'),'no');
  await page.locator('#seek').evaluate(s=>{
    s.value = 25;
    s.dispatchEvent(new Event('input'));
  });
  assert.equal(await video.getAttribute('src'),'/api/history/'+item(1).name);
  await page.locator('#seek').dispatchEvent('change');
  assert.equal(await video.getAttribute('src'),'/api/history/'+item(3).name);
  assert.equal(await video.getAttribute('data-seconds'),'25');
  await page.locator('#seek').press('ArrowRight');
  assert.equal(await page.locator('#seek').getAttribute('aria-valuetext'),'Today · 00:00:26');
  await page.click('#sound');
  assert.equal(await video.evaluate(v=>v.muted),true);
  assert.deepEqual(model.errors,[]);
});

test('a cooling recorder offers only real time ranges, maintains the cursor, and clears private data on revocation', async t => {
  const {page,video,model,status,refresh} = await playback(t,[item(90),item(89),item(75,40000,false)]);
  status.state='cooling';
  await refresh();
  await page.getByText(/sẽ ghi tiếp/).waitFor();
  assert.equal(await page.locator('#period-list button').count(),2);
  assert.equal(await page.locator('#coverage rect').count(),2);
  assert.equal(await page.locator('#silent').isVisible(),true);
  assert.equal(await page.locator('#sound').isVisible(),false);
  await page.click('#pick-time');
  assert.equal(await page.locator('#presets').isVisible(),false);
  await page.locator('#period-list button').last().click();
  await page.click('#forward');
  assert.equal(await page.locator('#sound').isVisible(),true);
  status.items.push(item(2));
  await refresh();
  await page.locator('#period-list button').nth(2).waitFor();
  assert.equal(await video.getAttribute('src'),'/api/history/'+item(90).name);
  assert.equal(await video.getAttribute('data-seconds'),'10');
  await refresh(403);
  await page.locator('#history-login').waitFor();
  assert.equal(await video.getAttribute('src'),null);
  assert.equal(await page.locator('#period-list').textContent(),'');
  assert.equal(await page.locator('#coverage rect').count(),0);
  assert.equal(await page.locator('#when').textContent(),'');
  assert.deepEqual(model.errors,[]);
});

test('returning to live cancels outstanding history requests and late replies cannot reopen the player', async t=>{
  const {page,model,origin} = await cameraPage(browser,t);
  const waiting = gate();
  await page.route('**/api/history',async route=>{
    await waiting.promise;
    await route.fulfill({json:{checked,items:[item(1)],state:'recording',audio:true,fps:2}}).catch(()=>{});
  });
  await page.goto(origin);
  const started = page.waitForRequest('**/api/history');
  await page.click('#view-playback');
  await started;
  await page.click('#view-live');
  waiting.release();
  await page.locator('#surface img').waitFor();
  assert.equal(await page.locator('#recording').getAttribute('src'),null);
  assert.equal(await page.locator('#period-list button').count(),0);
  assert.deepEqual(model.errors,[]);
});

test('playback fits narrow screens, enlarged text and both orientations without sideways scrolling',async t=>{
  const {page,model}=await playback(t,[item(8,15000),item(2)]);
  await page.click('#pick-time');
  for (const [width,height,scale] of [[320,640,100],[360,780,200],[390,844,100],[844,390,100],[1200,800,100]]) {
    await page.setViewportSize({width,height});
    await page.evaluate(scale=>{ document.documentElement.style.fontSize = scale+'%'; },scale);
    const overflow=await page.evaluate(()=>[...document.querySelectorAll('body *')].filter(el=>{
      const box=el.getBoundingClientRect();
      return box.width && (box.x < -1 || box.right>innerWidth+1);
    }).map(el=>el.id || el.tagName));
    assert.deepEqual(overflow,[],width+' at '+scale+'%');
    for (const id of ['play','rewind','forward','seek','pick-time','sound','expand-history','view-live']) {
      const box = await page.locator('#'+id).boundingBox();
      assert.ok(box.height>=44 && box.width>=44, id+' touch target at '+width);
    }
  }
  assert.deepEqual(model.errors,[]);
});

test('latest includes the preceding continuous minute when the last file is short, without crossing a gap', async t => {
  const previous = item(2);
  const final = item(1,5000);
  const {page,video,model,status,end,refresh} = await playback(t,[item(6),previous,final]);
  assert.equal(await video.getAttribute('src'),'/api/history/'+previous.name);
  assert.equal(await video.getAttribute('data-seconds'),'5');
  assert.notEqual(await video.getAttribute('data-started'),'yes');
  await page.click('#latest');
  assert.equal(await video.getAttribute('data-started'),'yes');
  await end();
  assert.equal(await video.getAttribute('src'),'/api/history/'+final.name);
  status.items = [item(6),final];
  await refresh();
  await page.locator('#coverage rect').waitFor();
  await page.click('#latest');
  assert.equal(await video.getAttribute('src'),'/api/history/'+final.name);
  assert.deepEqual(model.errors,[]);
});

test('over a full day, time jumps reveal the selected hour without moving the list during browsing', async t => {
  const items = Array.from({length:1440}, (_,i) => item(1440-i));
  const {page,video,model} = await playback(t,items);
  const list = page.locator('#period-list');
  const visible = () => list.evaluate(node => {
    const row = node.querySelector('[aria-current]').getBoundingClientRect();
    const box = node.getBoundingClientRect();
    return row.top >= box.top - 1 && row.bottom <= box.bottom + 1;
  });
  assert.equal(await list.locator('button').count(),25);
  await list.locator('button').last().click();
  assert.equal(await page.locator('#when').textContent(),'Hôm qua · 00:03:00');
  await page.click('#latest');
  assert.equal(await page.locator('#when').textContent(),'Hôm nay · 00:02:00');
  assert.ok(await visible());
  await page.click('#pick-time');
  await page.selectOption('#day','1');
  await page.fill('#clock','12:30');
  await page.click('#search [type=submit]');
  assert.equal(await page.locator('#when').textContent(),'Hôm qua · 12:30:00');
  assert.ok(await visible());
  await list.evaluate(node => { node.scrollTop=0; });
  await video.dispatchEvent('timeupdate');
  assert.equal(await list.evaluate(node => node.scrollTop),0);
  assert.deepEqual(model.errors,[]);
});
