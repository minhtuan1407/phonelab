import test from 'node:test';
import assert from 'node:assert/strict';
import { validateConfig, parseImport, cellularView, cellularBalanceView, freshness, operationMessage, formatBytes, formatDuration, chartPath } from '../web/model.mjs';

const config=()=>({version:1,wifi:{ssid:'UFI-Test',channel:1},cellular:{auto_config:true,apn:'',auto_connect:false}});

test('redacted exports can be imported without inventing a password',()=>{
  const c=parseImport(JSON.stringify(config()));assert.deepEqual(c,config());assert.equal(c.wifi.password,undefined);
});
test('invalid imports cannot become configuration or commands',()=>{
  for(const text of ['{} {}',JSON.stringify({...config(),command:'reboot'}),' '.repeat(20000)]) assert.throws(()=>parseImport(text));
});
test('SSID length is UTF-8 bytes and control characters are refused',()=>{
  for(const ssid of ['', 'a'.repeat(33),'😀'.repeat(9),'bad\nname']) {const c=config();c.wifi.ssid=ssid;assert.throws(()=>validateConfig(c));}
  const c=config();c.wifi.ssid='Lab $(true); :\\wifi';assert.doesNotThrow(()=>validateConfig(c));
});
test('passwords and APNs share server validation rules',()=>{
  for(const password of ['short','passwordé']){const c=config();c.wifi.password=password;assert.throws(()=>validateConfig(c));}
  const c=config();c.cellular.auto_config=false;c.cellular.apn='$(unsafe)';assert.throws(()=>validateConfig(c));
  c.cellular.apn='example.apn';assert.doesNotThrow(()=>validateConfig(c));
});
test('registration does not imply mobile data or internet',()=>{
  const view=cellularView({state:'registered',registration:'home',technologies:['umts'],data_connected:false,internet:'not_tested',signal_quality:0,signal_recent:true});
  assert.equal(view.data,'Disconnected');assert.equal(view.internet,'Not tested');assert.equal(view.technology,'UMTS');assert.equal(view.signal,'0%');
});
test('missing observations remain unknown',()=>{
  const view=cellularView({data_connected:null,signal_quality:null});assert.equal(view.data,'Unknown');assert.equal(view.signal,'Unavailable');
  assert.equal(formatBytes(null),'Unavailable');assert.equal(formatBytes(0),'0 B');
});
test('freshness includes network delay and stale-source flags',()=>{
  assert.equal(freshness({age_seconds:2,stale:false},3).stale,false);
  assert.equal(freshness({age_seconds:2,stale:false},14).stale,true);
  assert.equal(freshness({age_seconds:0,stale:true},0).stale,true);
});
test('queued, pending confirmation and scheduled reboot are not success',()=>{
  for(const op of [{state:'queued'},{state:'running'},{state:'completed',result:'pending_confirmation'},{state:'completed',result:'reboot_scheduled'}]) assert.notEqual(operationMessage(op).tone,'success');
  assert.equal(operationMessage({state:'failed',error_code:'apply_failed'}).tone,'error');
  assert.equal(operationMessage({state:'completed',result:'confirmed'}).tone,'success');
});
test('invalid or missing chart samples do not create SVG numbers',()=>{
  const path=chartPath([{uptime_seconds:1,v:0},{uptime_seconds:2,v:NaN},{uptime_seconds:3,v:80}],p=>p.v);
  assert.equal(path.includes('NaN'),false);assert.equal(path.includes('Infinity'),false);assert.equal((path.match(/M/g)||[]).length,2);
});
test('uptime labels preserve absence instead of an invented zero',()=>{
  assert.equal(formatDuration(null),'Unavailable');assert.equal(formatDuration(0),'0s');assert.equal(formatDuration(3661),'1h 1m');
});

test('existing-network settings accept redacted credentials and reject unsupported fields',()=>{
  const c={...config(),wifi_client:{enabled:true,ssid:'Home network'}};
  assert.doesNotThrow(()=>validateConfig(c));
  assert.deepEqual(parseImport(JSON.stringify(c)),c);
  for(const edit of [{ssid:''},{ssid:'bad\nnetwork'},{password:'short'},{password:'passwordé'},{enabled:'yes'},{command:'reboot'}]){
    assert.throws(()=>validateConfig({...c,wifi_client:{...c.wifi_client,...edit}}));
  }
});
test('staged Wi-Fi and queued cold restoration do not claim an active connection',()=>{
  const staged=operationMessage({state:'completed',result:'pending_restart'});
  assert.equal(staged.tone,'pending');assert.match(staged.message,/restart/i);assert.doesNotMatch(staged.message,/connection active|settings saved/i);
  const restoring=operationMessage({state:'completed',result:'restart_restoring'});
  assert.notEqual(restoring.tone,'success');assert.match(restoring.message,/restart|restor/i);
});

test('completed allowance has its own success message without interpreting quota',()=>{
 const view=operationMessage({kind:'cellular_balance',state:'completed',result:'4095 MB;0.Quaylai'});
 assert.equal(view.tone,'success');assert.match(view.message,/carrier reply/i);assert.doesNotMatch(view.message,/expires|remaining.*4095/i);
});
test('busy allowance explains refusal without suggesting session interference',()=>{
 const view=operationMessage({kind:'cellular_balance',state:'failed',error_code:'cellular_balance_busy'});
 assert.equal(view.tone,'error');assert.match(view.message,/session.*(active|busy)/i);
});

const oldAllowance={id:'old',kind:'cellular_balance',state:'completed',result:'Old allowance'};
test('allowance view chooses the latest lookup and keeps carrier HTML literal',()=>{
 const latest={id:'new',kind:'cellular_balance',state:'completed',result:"<img src=x onerror='bad()'>\n4095 MB"};
 const view=cellularBalanceView([oldAllowance,latest,{kind:'reboot',state:'queued'}]);
 assert.equal(view.reply,latest.result);assert.equal(view.tone,'success');
});
test('pending latest allowance hides previous reply',()=>{
 for(const state of ['queued','running']) {
  const view=cellularBalanceView([oldAllowance,{id:'new',kind:'cellular_balance',state}]);
  assert.equal(view.reply,'');assert.equal(view.tone,'pending');
 }
});
test('failed latest allowance never falls back to an old success',()=>{
 const view=cellularBalanceView([oldAllowance,{id:'new',kind:'cellular_balance',state:'failed',error_code:'cellular_balance_failed'}]);
 assert.equal(view.reply,'');assert.equal(view.tone,'error');assert.match(view.message,/lookup.*failed|could not.*lookup/i);
});
test('new request hides history before acceptance and an older status cannot replace it',()=>{
 for(const current of [{kind:'cellular_balance',state:'queued'},{id:'new',kind:'cellular_balance',state:'running'},{kind:'cellular_balance',state:'failed',error_code:'cellular_balance_failed'}]) {
  const view=cellularBalanceView([oldAllowance],current);
  assert.equal(view.reply,'');assert.notEqual(view.tone,'success');assert.equal(view.operation,current);
 }
});
test('late running status does not regress completed allowance',()=>{
 const completed={id:'new',kind:'cellular_balance',state:'completed',result:'Current reply'};
 const view=cellularBalanceView([{...completed,state:'running',result:''}],completed);
 assert.equal(view.reply,'Current reply');assert.equal(view.tone,'success');
});
test('allowance absent from RAM history is clearly absent',()=>{
 const view=cellularBalanceView([]);assert.equal(view.reply,'');assert.match(view.message,/no.*lookup/i);assert.notEqual(view.tone,'success');
});
test('a later authoritative result resolves an unknown request with the same id',()=>{
 const unknown={id:'new',kind:'cellular_balance',state:'failed',error_code:'cellular_balance_unknown'};
 const view=cellularBalanceView([{id:'new',kind:'cellular_balance',state:'completed',result:'Current reply'}],unknown);
 assert.equal(view.reply,'Current reply');assert.equal(view.tone,'success');
});

test('hotspot DNS accepts automatic and four private or public unicast IPv4 servers',()=>{
 for(const dns of [undefined,[],['192.0.2.53','192.168.50.53','10.0.0.53','203.0.113.53']]){
  const c=config();if(dns!==undefined)c.wifi.dns=dns;assert.doesNotThrow(()=>validateConfig(c));
 }
 for(const dns of [['127.0.0.1'],['0.0.0.0'],['224.0.0.1'],['255.255.255.255'],['https://192.0.2.53'],['::1'],['192.0.2.053'],['192.0.2.53','192.0.2.53'],Array(5).fill('192.0.2.53'),'192.0.2.53',null]){
  const c=config();c.wifi.dns=dns;assert.throws(()=>validateConfig(c));
 }
});
