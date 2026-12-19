// Real browser check against the actual device through its HTTPS USB tunnel.
// Use a dedicated Chromium profile/DevTools port; credentials stay in memory.
import fs from 'node:fs/promises';
import path from 'node:path';
import assert from 'node:assert/strict';
import {checkTravelDashboard} from './travel-browser.mjs';
import {execFile} from 'node:child_process';
import {promisify} from 'node:util';

const root=path.resolve(import.meta.dirname,'../..'),port=Number(process.env.UFI_CDP_PORT||9228),url=process.env.UFI_UI_URL||'https://127.0.0.1:8449/';
const targets=await(await fetch(`http://127.0.0.1:${port}/json/list`)).json();
const target=targets.find(value=>value.type==='page'&&value.url.startsWith(new URL(url).origin));assert.ok(target,'Open the real dashboard in the dedicated browser first.');
const ws=new WebSocket(target.webSocketDebuggerUrl);await new Promise((resolve,reject)=>{ws.addEventListener('open',resolve,{once:true});ws.addEventListener('error',reject,{once:true});});
let sequence=0,holdStatus=false,failSettings=false;const pending=new Map(),exceptions=[],heldStatus=[];
ws.addEventListener('message',event=>{const value=JSON.parse(event.data);if(value.id){const waiter=pending.get(value.id);if(waiter){pending.delete(value.id);value.error?waiter.reject(new Error(value.error.message)):waiter.resolve(value.result);}}else if(value.method==='Runtime.exceptionThrown')exceptions.push(value.params.exceptionDetails.text);
  else if(value.method==='Fetch.requestPaused'){
    const p=value.params;
    if(holdStatus&&new URL(p.request.url).pathname==='/api/status')heldStatus.push(p.requestId);
    else if(failSettings&&new URL(p.request.url).pathname==='/api/settings'){failSettings=false;send('Fetch.fulfillRequest',{requestId:p.requestId,responseCode:503,responseHeaders:[{name:'Content-Type',value:'application/json'}],body:Buffer.from('{"error":"control_unavailable"}').toString('base64')}).catch(error=>exceptions.push(error.message));}
    else send('Fetch.continueRequest',{requestId:p.requestId}).catch(error=>exceptions.push(error.message));
  }
});
function send(method,params={}){const id=++sequence;return new Promise((resolve,reject)=>{const timer=setTimeout(()=>{pending.delete(id);reject(new Error(`DevTools timeout: ${method}`));},15000);pending.set(id,{resolve:value=>{clearTimeout(timer);resolve(value);},reject:error=>{clearTimeout(timer);reject(error);}});ws.send(JSON.stringify({id,method,params}));});}
async function evaluate(expression){const result=await send('Runtime.evaluate',{expression,returnByValue:true,awaitPromise:true});if(result.exceptionDetails)throw new Error('Browser evaluation failed; inspect the private browser console.');return result.result?.value;}
const travel=process.argv.includes('--travel')||process.argv.includes('--travel-explain');
const changes=process.argv.includes('--changes');
const dnsChanges=process.argv.includes('--hotspot-dns');
const recovery=process.argv.includes('--recovery');
const sleep=ms=>new Promise(resolve=>setTimeout(resolve,ms));
async function wait(expression,timeout=20000){const end=Date.now()+timeout;while(Date.now()<end){if(await evaluate(expression))return;await sleep(150);}throw new Error('Expected browser state did not appear.');}
async function screenshot(name){const shot=await send('Page.captureScreenshot',{format:'png',captureBeyondViewport:false});await fs.writeFile(path.join(output,name),Buffer.from(shot.data,'base64'),{mode:0o600});}
const access=JSON.parse(await fs.readFile(path.join(root,'secrets/service-access.json'),'utf8')),output=path.join(root,travel?'cache/screenshots/travel':'cache/screenshots');await fs.mkdir(output,{recursive:true,mode:0o700});
async function login(){
  if(await evaluate(`!document.getElementById('login-screen').hidden`)){
    const input=JSON.stringify({username:access.web_username,password:access.web_password});
    await evaluate(`(()=>{const input=${input};document.getElementById('username').value=input.username;document.getElementById('password').value=input.password;document.getElementById('login-form').requestSubmit();return true;})()`);
  }
  await wait(`!document.getElementById('app-shell').hidden && document.getElementById('overview-data').textContent!=='Unavailable'`);
}

try{
  await send('Runtime.enable');await send('Page.enable');await send('Network.enable');
  await send('Page.navigate',{url});await wait(`document.readyState==='complete' && !!document.getElementById('login-form')`);await login();
  const actual=await evaluate(`fetch('/api/status').then(r=>r.json()).then(r=>({cores:r.snapshot.cpu.cores,memory:r.snapshot.memory?.total_bytes,stale:r.snapshot.stale}))`);
  assert.equal(actual.cores,4);assert.ok(actual.memory>300*1024*1024);assert.equal(actual.stale,false);
  assert.match(await evaluate(`document.getElementById('cpu-cores').textContent`),/4 CPU cores/);
  const services=await evaluate(`Object.fromEntries([...document.querySelectorAll('#system-info>div')].map(row=>[row.querySelector('dt').textContent,row.querySelector('dd').textContent]))`);
  assert.equal(services['Web management'],'HTTPS · port 443');
  assert.equal(services['HTTP access'],'Port 80 → HTTPS 443');
  assert.match(services.SSH,/Port 22/);
  await send('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});await screenshot('overview-desktop.png');
  for(const page of ['cellular','allowance','wifi','system','logs','configuration','terminal','overview']){
    await evaluate(`document.querySelector('[data-page="${page}"]').click()`);await wait(`!document.getElementById('view-${page}').hidden`);
    assert.equal(await evaluate(`document.documentElement.scrollWidth<=innerWidth`),true,`desktop overflow: ${page}`);
  }
  await send('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  for(const page of ['overview','cellular','allowance','wifi','system','logs','configuration','terminal']){
    await evaluate(`document.querySelector('[data-page="${page}"]').click()`);await wait(`!document.getElementById('view-${page}').hidden`);
    assert.equal(await evaluate(`document.documentElement.scrollWidth<=innerWidth`),true,`mobile overflow: ${page}`);
  }
  await evaluate(`document.querySelector('[data-page="overview"]').click()`);await screenshot('overview-mobile.png');
  await send('Network.emulateNetworkConditions',{offline:true,latency:0,downloadThroughput:-1,uploadThroughput:-1});
  await wait(`document.getElementById('link-state').textContent==='Connection unavailable'`,15000);
  await send('Network.emulateNetworkConditions',{offline:false,latency:0,downloadThroughput:-1,uploadThroughput:-1});
  await wait(`document.getElementById('link-state').textContent==='Local connection active'`,15000);
  let mutationChecks={};
  if(travel){
    mutationChecks=await checkTravelDashboard({evaluate,wait,send,screenshot,login,explain:process.argv.includes('--travel-explain')});
  }
  if(process.argv.includes('--wifi-modes')){
    const before=await evaluate(`Promise.all([fetch('/api/settings').then(r=>r.json()),fetch('/api/status').then(r=>r.json())]).then(([settings,s])=>({settings,boot:s.snapshot.boot_id,wifi:s.snapshot.wifi}))`);
    await evaluate(`document.querySelector('[data-page="wifi"]').click()`);
    const selected=!!before.settings.wifi_client?.enabled;
    assert.equal(await evaluate(`document.getElementById('wifi-client-enabled').checked`),selected);
    await evaluate(`for(const[id,value]of Object.entries({'wifi-ssid':'Hotspot draft','wifi-password':'hotspot-draft-secret','wifi-client-ssid':'Client draft','wifi-client-password':'client-draft-secret'})){const input=document.getElementById(id);input.value=value;input.dispatchEvent(new Event('input',{bubbles:true}));}`);
    for(const client of [!selected,selected,!selected]){
      await evaluate(`document.getElementById(${JSON.stringify(client?'wifi-client-enabled':'wifi-hotspot-enabled')}).click()`);
      const visible=await evaluate(`(()=>{const client=document.getElementById('wifi-client-enabled').checked;return {client,hotspot:document.getElementById('wifi-hotspot-enabled').checked,clientHidden:document.getElementById('wifi-client-settings').hidden,hotspotHidden:document.getElementById('wifi-hotspot-settings').hidden,inactiveDisabled:[...document.querySelectorAll(client?'#wifi-form input,#wifi-form select,#wifi-form button':'#wifi-client-form input,#wifi-client-form button')].every(input=>input.disabled),activeHeight:document.getElementById(client?'wifi-client-settings':'wifi-hotspot-settings').getBoundingClientRect().height};})()`);
      assert.equal(visible.client,client);assert.equal(visible.hotspot,!client);
      assert.equal(visible.clientHidden,!client);assert.equal(visible.hotspotHidden,client);
      assert.equal(visible.inactiveDisabled,true);assert.ok(visible.activeHeight>100);
    }
    const drafts=await evaluate(`Object.fromEntries(['wifi-ssid','wifi-password','wifi-client-ssid','wifi-client-password'].map(id=>[id,document.getElementById(id).value]))`);
    assert.deepEqual(drafts,{'wifi-ssid':'Hotspot draft','wifi-password':'hotspot-draft-secret','wifi-client-ssid':'Client draft','wifi-client-password':'client-draft-secret'});
    const after=await evaluate(`Promise.all([fetch('/api/settings').then(r=>r.json()),fetch('/api/status').then(r=>r.json())]).then(([settings,s])=>({settings,boot:s.snapshot.boot_id,wifi:s.snapshot.wifi}))`);
    assert.deepEqual(after,before,'browsing Wi-Fi modes must not change saved profiles, boot or running network');
    await send('Page.reload',{ignoreCache:true});await wait(`!!document.getElementById('login-form')`);await login();
    mutationChecks.wifi_modes_exclusive_drafts_preserved=true;
  }
  if(process.argv.includes('--restored-allowance')){
    const restored=await evaluate(`fetch('/api/status').then(r=>r.json()).then(s=>({operations:s.operations||[],allowance:s.allowance}))`);
    assert.equal(restored.operations.filter(o=>o.kind==='cellular_balance').length,0,'helper restart must not repeat today’s automatic lookup');
    assert.equal(restored.allowance.latest_status,'ok');assert.ok(restored.allowance.history.length>0);
    await evaluate(`document.querySelector('[data-page="allowance"]').click()`);
    await wait(`!document.getElementById('cell-balance-reply').hidden && document.querySelectorAll('#allowance-chart-points circle').length>0`);
    assert.ok(await evaluate(`document.getElementById('allowance-chart').getBoundingClientRect().height`)>50,'restored allowance graph must be visibly rendered');
    assert.equal(await evaluate(`document.getElementById('cell-balance-reply').textContent`),restored.allowance.latest_reply);
    mutationChecks.allowance_restored_without_new_lookup=true;await screenshot('allowance-after-helper-restart.png');
  }
  if(recovery){
    failSettings=true;
    await send('Fetch.enable',{patterns:[{urlPattern:'*/api/settings',requestStage:'Request'}]});
    await send('Page.reload',{ignoreCache:true});
    await wait(`!document.getElementById('app-shell').hidden`);
    await wait(`!document.querySelector('#view-cellular [data-action="cellular_disconnect"]').disabled`);
    assert.equal(failSettings,false,'one real settings request was rejected by browser fault injection');
    await send('Fetch.disable');
    holdStatus=true;
    await send('Fetch.enable',{patterns:[{urlPattern:'*/api/status',requestStage:'Request'}]});
    await evaluate(`document.querySelector('[data-page="cellular"]').click();document.querySelector('#view-cellular [data-action="cellular_disconnect"]').click()`);
    await wait(`document.getElementById('toast-message').textContent.includes('Request queued')`);
    const heldDeadline=Date.now()+10000;while(!heldStatus.length&&Date.now()<heldDeadline)await sleep(100);assert.ok(heldStatus.length);
    await promisify(execFile)('ssh',['-F',path.join(root,'secrets/ssh-config'),'ufi-router','if test -x /sbin/openrc; then /sbin/rc-service ufi-router-helper restart; else systemctl restart ufi-router-helper.service; fi'],{timeout:60000});
    holdStatus=false;
    await Promise.allSettled(heldStatus.splice(0).map(requestId=>send('Fetch.continueRequest',{requestId})));
    await send('Fetch.disable');
    await wait(`!document.querySelector('#view-cellular [data-action="cellular_disconnect"]').disabled`,30000);
    assert.match(await evaluate(`document.getElementById('toast-message').textContent`),/result is no longer available/);
    mutationChecks={initial_settings_failure_recovers:true,helper_restart_after_acceptance_controls_recover:true};
  }
  if(changes||dnsChanges){
    await send('Emulation.clearDeviceMetricsOverride');
    await evaluate(`document.querySelector('[data-page="wifi"]').click();document.getElementById('wifi-hotspot-enabled').click()`);
    await wait(`!document.getElementById('wifi-ssid').disabled`);
    const original=await evaluate(`document.getElementById('wifi-ssid').value`);
    const originalDNS=await evaluate(`fetch('/api/settings').then(r=>r.json()).then(r=>r.wifi.dns||[])`);
    const liveBefore=await evaluate(`fetch('/api/status').then(r=>r.json()).then(r=>({ssid:r.snapshot.wifi.ssid,mode:r.snapshot.wifi.mode}))`);
    await evaluate(`(()=>{const input=document.getElementById('wifi-ssid');input.value=${JSON.stringify(changes?'UFI-Browser-Check':original)};input.dispatchEvent(new Event('input',{bubbles:true}));${dnsChanges?"document.getElementById('wifi-dns-mode').value='custom';document.getElementById('wifi-dns-mode').dispatchEvent(new Event('change',{bubbles:true}));document.getElementById('wifi-dns').value='192.0.2.53, 198.51.100.53';":''}document.getElementById('wifi-form').requestSubmit();return true;})()`);
    await wait(`!document.getElementById('pending-banner').hidden && !document.getElementById('restart-settings').hidden`,20000);
    assert.match(await evaluate(`document.getElementById('toast-message').textContent`),/Restart/i);
    const staged=await evaluate(`fetch('/api/status').then(r=>r.json()).then(r=>({ssid:r.snapshot.wifi.ssid,mode:r.snapshot.wifi.mode,state:r.settings_change.state}))`);
    assert.equal(staged.ssid,liveBefore.ssid);assert.equal(staged.mode,liveBefore.mode);assert.equal(staged.state,'pending_restart');
    if(dnsChanges)assert.deepEqual(await evaluate(`fetch('/api/settings').then(r=>r.json()).then(r=>r.wifi.dns)`),['192.0.2.53','198.51.100.53']);
    await evaluate(`document.getElementById('rollback-settings').click()`);
    await wait(`document.getElementById('pending-banner').hidden`,20000);
    await wait(`document.getElementById('wifi-ssid').value===${JSON.stringify(original)}`,20000);
    const restored=await evaluate(`fetch('/api/status').then(r=>r.json()).then(r=>({ssid:r.snapshot.wifi.ssid,mode:r.snapshot.wifi.mode,state:r.settings_change.state}))`);
    assert.equal(restored.ssid,liveBefore.ssid);assert.equal(restored.mode,liveBefore.mode);assert.equal(restored.state,'rolled_back');
    assert.deepEqual(await evaluate(`fetch('/api/settings').then(r=>r.json()).then(r=>r.wifi.dns||[])`),originalDNS);
    mutationChecks={...mutationChecks,wifi_staged_without_radio_change:true,wifi_staged_cancel_restored:true};
    if(dnsChanges)mutationChecks.hotspot_dns_staged_and_restored=true;
  }
  if(process.argv.includes('--allowance')){
    await evaluate(`document.querySelector('[data-page="allowance"]').click()`);
    await wait(`!document.getElementById('cell-balance-check').disabled`,30000);
    await evaluate(`document.getElementById('cell-balance-check').click()`);
    await wait(`!document.getElementById('cell-balance-check').disabled && !document.getElementById('cell-balance-reply').hidden`,170000);
    assert.match(await evaluate(`document.getElementById('cell-balance-reply').textContent`),/Goi quy khach dang su dung:/);
    assert.match(await evaluate(`document.getElementById('allowance-schedule').textContent`),/09:00.*UTC\+7/);
    assert.ok(await evaluate(`document.querySelectorAll('#allowance-chart-points circle').length`)>0);
    assert.equal(await evaluate(`document.getElementById('allowance-chart').hasAttribute('hidden')`),false);
    assert.ok(await evaluate(`document.getElementById('allowance-chart').getBoundingClientRect().height`)>50,'allowance graph must be visibly rendered');
    await screenshot('allowance-desktop.png');
    await send('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
    assert.equal(await evaluate(`document.documentElement.scrollWidth<=innerWidth`),true,'allowance mobile overflow');
    await screenshot('allowance-mobile.png');
    mutationChecks.allowance_real_query_and_graph=true;
  }
  if(process.argv.includes('--helper-respawn')){
    assert.ok(process.argv.includes('--allowance'),'--helper-respawn requires --allowance to retain a real completed result');
    const before=await evaluate(`fetch('/api/status').then(r=>r.json()).then(s=>({busy:s.busy,change:s.settings_change.state,boot:s.snapshot.boot_id,reply:s.allowance.latest_reply}))`);
    assert.equal(before.busy,false);assert.ok(['idle','rolled_back','confirmed'].includes(before.change));
    await promisify(execFile)('ssh',['-F',path.join(root,'secrets/ssh-config'),'ufi-router','RC_SVCNAME=ufi-router-helper /sbin/supervise-daemon ufi-router-helper --signal TERM'],{timeout:15000});
    await wait(`fetch('/api/status').then(r=>r.ok?r.json():null).then(s=>s && !s.busy && !(s.operations||[]).length).catch(()=>false)`,40000);
    await wait(`document.getElementById('cell-balance-status').textContent.includes('UTC+7')`,20000);
    const after=await evaluate(`fetch('/api/status').then(r=>r.json()).then(s=>({boot:s.snapshot.boot_id,reply:s.allowance.latest_reply}))`);
    assert.deepEqual(after,{boot:before.boot,reply:before.reply});
    assert.equal(await evaluate(`document.getElementById('app-shell').hidden`),false,'web session survives helper-only respawn');
    assert.equal(await evaluate(`document.getElementById('cell-balance-reply').textContent`),before.reply);
    mutationChecks.open_page_reconciled_after_helper_respawn=true;
    await screenshot('allowance-after-helper-respawn.png');
  }
  if(process.argv.includes('--cellular')){
    await evaluate(`document.querySelector('[data-page="cellular"]').click();document.querySelector('#view-cellular [data-action="cellular_connect"]').click()`);
    await wait(`!document.querySelector('#view-cellular [data-action="cellular_disconnect"]').disabled`,80000);
    const cellular=await evaluate(`fetch('/api/status').then(r=>r.json()).then(r=>r.operations.filter(o=>o.kind==='cellular_connect').at(-1))`);
    assert.ok(['completed','failed'].includes(cellular.state));
    if(cellular.state==='failed')assert.match(await evaluate(`document.getElementById('toast-message').textContent`),/could not be changed|request failed/);
    else {assert.equal(cellular.result,'data_connected');assert.match(await evaluate(`document.getElementById('toast-message').textContent`),/Internet availability is unverified/);}
    await evaluate(`document.querySelector('#view-cellular [data-action="cellular_disconnect"]').click()`);
    await wait(`document.getElementById('toast-message').textContent==='Mobile data disconnected.'`,80000);
    mutationChecks={...mutationChecks,cellular_action_state:cellular.state,cellular_disconnected_after_test:true};
  }
  if(process.argv.includes('--network-switches')){
    const before=await evaluate(`Promise.all([fetch('/api/settings').then(r=>r.json()),fetch('/api/status').then(r=>r.json())]).then(([c,s])=>({enabled:c.cellular.auto_connect,connected:s.snapshot.cellular.data_connected,boot:s.snapshot.boot_id,ssid:s.snapshot.wifi.ssid,mode:s.snapshot.wifi.mode}))`);
    assert.equal(before.enabled,true,'switch test needs the working cellular profile enabled');assert.equal(before.connected,true);
    let restored=false;
    try{
      await evaluate(`document.querySelector('[data-page="wifi"]').click();const input=document.getElementById('wifi-ssid');input.value='Unsaved browser draft';input.dispatchEvent(new Event('input',{bubbles:true}));document.querySelector('[data-page="cellular"]').click()`);
      for(const enabled of [false,true]){
        await wait(`!document.getElementById('cell-enabled').disabled`);
        await evaluate(`document.getElementById('cell-enabled').click()`);
        await wait(`!document.getElementById('cell-enabled').disabled && document.getElementById('cell-enabled').checked===${enabled} && document.getElementById('cell-data').textContent===${JSON.stringify(enabled?'Connected':'Disconnected')}`,80000);
        const observed=await evaluate(`Promise.all([fetch('/api/settings').then(r=>r.json()),fetch('/api/status').then(r=>r.json())]).then(([c,s])=>({enabled:c.cellular.auto_connect,boot:s.snapshot.boot_id,ssid:s.snapshot.wifi.ssid,mode:s.snapshot.wifi.mode}))`);
        assert.equal(observed.enabled,enabled);assert.equal(observed.boot,before.boot);assert.equal(observed.ssid,before.ssid);assert.equal(observed.mode,before.mode);
        assert.equal(await evaluate(`document.getElementById('wifi-ssid').value`),'Unsaved browser draft');
      }
      restored=true;
      mutationChecks.cellular_switch_persistent_off_on=true;mutationChecks.cellular_switch_retained_dirty_draft=true;
    }finally{
      // This test starts with data enabled. Restore it even after a browser assertion fails.
      if(!restored){
        const exec=promisify(execFile),ssh=['-F',path.join(root,'secrets/ssh-config'),'ufi-router'];
        await exec('ssh',[...ssh,'nmcli connection modify id ufi-cellular connection.autoconnect yes'],{timeout:20000});
        await exec('ssh',[...ssh,'nmcli --wait 45 connection up id ufi-cellular'],{timeout:55000});
      }
      await send('Page.reload',{ignoreCache:true});await wait(`!!document.getElementById('login-form')`);await login();
    }
  }
  await send('Network.clearBrowserCookies');await wait(`!document.getElementById('login-screen').hidden`,15000);await login();
  await send('Emulation.clearDeviceMetricsOverride');await send('Page.bringToFront');
  assert.deepEqual(exceptions,[],'uncaught browser exceptions');
  const result={...mutationChecks,device:'UFI003_MB_V02',real_device_api:true,login:true,desktop_pages:8,mobile_pages:8,mobile_width:390,network_loss_and_reconnect:true,expired_session_relogin:true,uncaught_exceptions:exceptions.length,checked_utc:new Date().toISOString()};
  await fs.writeFile(path.join(root,`cache/browser${travel?'-travel':recovery?'-recovery':changes?'-change':''}-check.json`),JSON.stringify(result,null,2)+'\n',{mode:0o600});console.log(JSON.stringify(result));
}finally{try{await send('Fetch.disable');await send('Network.emulateNetworkConditions',{offline:false,latency:0,downloadThroughput:-1,uploadThroughput:-1});}catch{}ws.close();}
