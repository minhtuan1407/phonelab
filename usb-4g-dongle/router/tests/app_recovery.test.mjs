import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs/promises';
import vm from 'node:vm';
import * as model from '../web/model.mjs';
import {mountTerminal} from '../web/terminal.mjs';
import {mountTravel} from '../web/travel.mjs';
import * as allowance from '../web/allowance.mjs';

const source=(await fs.readFile(new URL('../web/app.mjs',import.meta.url),'utf8'))
  .replace(/^import .*\n/gm,'')
  .replace("request('/api/session').then(showApp).catch(()=>showLogin());",'');
const config={version:1,wifi:{ssid:'Original',channel:1},cellular:{auto_config:true,apn:'',auto_connect:false}};

// DOM and timers are external boundaries. Execute the real app's state,
// request reconciliation, settings loader and control gating in each VM.
function app(){
  const elements=new Map();
  const element=id=>{
    if(!elements.has(id))elements.set(id,{id,value:'',textContent:'',checked:false,disabled:false,hidden:false,
      dataset:id==='cell-balance-check'?{action:'cellular_balance'}:{},listeners:{},addEventListener(type,callback){this.listeners[type]=callback;},showModal(){this.open=true;},close(){this.open=false;},setAttribute(){},removeAttribute(){},replaceChildren(){},classList:{toggle(){}}});
    return elements.get(id);
  };
  const context=vm.createContext({...model,...allowance,mountTerminal,mountTravel,document:{getElementById:element,querySelectorAll:s=>s==='.mutation'?[element('mutation'),element('cell-balance-check')]:s==='[data-action]'?[element('cell-balance-check')]:[]},
    window:{addEventListener(){}},location:{hash:''},performance:{now:()=>10000},
    setTimeout:()=>1,setInterval:()=>1,clearTimeout(){},structuredClone,TextEncoder,console});
  vm.runInContext(source+'\nrender=()=>{};',context);
  return {run:code=>vm.runInContext(code,context),element,context};
}

test('recovered helper with lost operation history releases controls without inventing success',async()=>{
  const a=app();a.context.fixture=config;
  await a.run(`(async()=>{
    state.authenticated=true;state.waiting=true;state.operation='aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';state.settings=fixture;
    request=async path=>path==='/api/settings'?fixture:{operations:[],settings_change:{state:'idle'},busy:false};
    await refresh();updateControls();
  })()`);
  assert.equal(a.run('state.waiting'),false);
  assert.equal(a.element('mutation').disabled,false);
  assert.match(a.element('toast-message').textContent,/result.*(unavailable|no longer available|unknown)/i);
  assert.doesNotMatch(a.element('toast-message').textContent,/settings saved|connection active/i);
});

test('healthy status retries an initial settings-fetch failure and enables controls',async()=>{
  const a=app();a.context.fixture=config;
  await a.run(`(async()=>{
    globalThis.settingsCalls=0;
    request=async path=>{
      if(path==='/api/settings'){if(++settingsCalls===1)throw new APIError('control_unavailable',503);return fixture;}
      return {operations:[],settings_change:{state:'idle'},busy:false};
    };
    await showApp({csrf_token:'test'});await refresh();updateControls();
  })()`);
  assert.ok(a.run('settingsCalls')>=2,'the missing settings must be retried');
  assert.equal(a.run('state.online'),true);
  assert.equal(a.element('mutation').disabled,false);
  assert.equal(a.element('wifi-ssid').value,'Original');
});

test('retrying missing settings retains an unsaved form draft',async()=>{
  const a=app();a.context.fixture=config;
  await a.run(`(async()=>{
    state.authenticated=true;state.settings=null;state.dirty=true;document.getElementById('wifi-ssid').value='My unsaved draft';
    request=async path=>path==='/api/settings'?fixture:{operations:[],settings_change:{state:'idle'},busy:false};
    await refresh();updateControls();
  })()`);
  assert.equal(a.element('wifi-ssid').value,'My unsaved draft');
  assert.equal(a.element('mutation').disabled,false);
  assert.equal(a.run('state.settings.wifi.ssid'),'Original');
});

test('temporary settings readback failure after a completed change is retried',async()=>{
  const a=app();a.context.fixture=config;
  await a.run(`(async()=>{
    state.authenticated=true;state.waiting=true;state.operation='aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa';state.settings=fixture;
    document.getElementById('wifi-ssid').value='Original';globalThis.settingsCalls=0;
    request=async path=>{
      if(path==='/api/settings'){if(++settingsCalls===1)throw new APIError('control_unavailable',503);return {...fixture,wifi:{...fixture.wifi,ssid:'Applied'}};}
      return {operations:[{id:state.operation,kind:'settings',state:'completed',result:'applied'}],settings_change:{state:'confirmed'},busy:false};
    };
    await refresh();await refresh();updateControls();
  })()`);
  assert.equal(a.element('wifi-ssid').value,'Applied');
  assert.equal(a.element('mutation').disabled,false);
});

test('existing-network form submits a separate client profile and clears the password field',async()=>{
  const a=app();a.context.fixture=config;
  a.run(`state.settings=fixture;state.online=true;submit=async(path,body)=>{globalThis.submitted={path,body};return true;};`);
  a.element('wifi-client-ssid').value='Home network';a.element('wifi-client-password').value='fixture-client-secret';
  a.element('wifi-client-enabled').checked=true;
  const submit=a.element('wifi-client-form').listeners.submit;assert.equal(typeof submit,'function','existing-network form must be wired');
  await submit({preventDefault(){}});
  assert.equal(a.run('submitted.path'),'/api/settings');
  assert.equal(a.run('submitted.body.wifi_client.enabled'),true);
  assert.equal(a.run('submitted.body.wifi_client.ssid'),'Home network');
  assert.equal(a.run('submitted.body.wifi.ssid'),'Original');
  assert.equal(a.element('wifi-client-password').value,'');
});

test('a new client SSID requires a password before submitting',async()=>{
  const a=app();a.context.fixture=config;
  a.run(`state.settings=fixture;state.online=true;submit=async()=>{globalThis.called=true;return true;};`);
  a.element('wifi-client-ssid').value='Another network';
  a.element('wifi-client-enabled').checked=true;
  const submit=a.element('wifi-client-form').listeners.submit;assert.equal(typeof submit,'function');
  await submit({preventDefault(){}});
  assert.equal(a.run('globalThis.called'),undefined);
  assert.match(a.element('wifi-client-error').textContent,/password/i);
});

test('staged settings expose restart and cancel without claiming association',()=>{
  const a=app();a.run(`state.online=true;state.status={settings_change:{state:'pending_restart',ssid:'Home network',wifi_mode:'client'}};renderPending();`);
  assert.equal(a.element('pending-banner').hidden,false);
  assert.equal(a.element('restart-settings').hidden,false);
  assert.equal(a.element('confirm-settings').hidden,true);
  assert.equal(a.element('rollback-settings').hidden,false);
  assert.match(a.element('pending-description').textContent,/restart/i);
  assert.doesNotMatch(a.element('pending-description').textContent,/are active|connection active/i);
});

test('hotspot form returns to AP mode while retaining the saved client network',async()=>{
  const a=app();a.context.fixture={...config,wifi_client:{enabled:true,ssid:'Home network'}};
  a.run(`state.settings=fixture;submit=async(path,body)=>{globalThis.submitted={path,body};return true;};`);
  a.element('wifi-ssid').value='Original';a.element('wifi-channel').value='1';
  await a.element('wifi-form').listeners.submit({preventDefault(){}});
  assert.equal(a.run('submitted.body.wifi_client.enabled'),false);
  assert.equal(a.run('submitted.body.wifi_client.ssid'),'Home network');
});


test('allowance button posts only the fixed action and hides an old reply immediately',async()=>{
  const a=app();a.context.fixture=config;
  a.run(`state.authenticated=true;state.settings=fixture;state.online=true;state.status={operations:[{id:'old',kind:'cellular_balance',state:'completed',result:'Old allowance'}]};renderBalance();
    request=async(path,options)=>{globalThis.sent={path,body:options.body};return new Promise(resolve=>{globalThis.accept=resolve;});};`);
  assert.equal(a.element('cell-balance-reply').textContent,'Old allowance');
  const pending=a.element('cell-balance-check').listeners.click();
  assert.equal(a.run('sent.path'),'/api/action');assert.equal(a.run('JSON.stringify(sent.body)'),'{"kind":"cellular_balance"}');
  assert.equal(a.element('cell-balance-reply').textContent,'');assert.match(a.element('cell-balance-status').textContent,/checking/i);
  assert.equal(a.element('cell-balance-check').disabled,true);
  a.run(`refresh=async()=>{};accept({id:'new',kind:'cellular_balance',state:'queued'});`);await pending;
});
test('allowance reply rendering uses literal text',()=>{
  const a=app();
  Object.defineProperty(a.element('cell-balance-reply'),'innerHTML',{set(){throw new Error('Carrier reply used as markup');}});
  a.context.carrierText='<b>4095 MB</b>\n0.Quaylai';
  a.run(`state.status={operations:[{id:'new',kind:'cellular_balance',state:'completed',result:carrierText}]};renderBalance();`);
  assert.equal(a.element('cell-balance-reply').textContent,'<b>4095 MB</b>\n0.Quaylai');
  assert.equal(a.element('cell-balance-reply').hidden,false);
});
test('rejected new allowance request replaces old success with failure',async()=>{
  const a=app();a.context.fixture=config;
  await a.run(`(async()=>{state.authenticated=true;state.settings=fixture;state.online=true;state.status={operations:[{id:'old',kind:'cellular_balance',state:'completed',result:'Old allowance'}]};
    request=async()=>{throw new APIError('control_busy',409);};await submit('/api/action',{kind:'cellular_balance'});})()`);
  assert.equal(a.element('cell-balance-reply').textContent,'');assert.match(a.element('cell-balance-status').textContent,/lookup failed/i);
});
test('lost allowance operation history shows unknown instead of pending forever',async()=>{
  const a=app();a.context.fixture=config;
  await a.run(`(async()=>{state.authenticated=true;state.settings=fixture;state.waiting=true;state.operation='new';
    state.balanceOperation={id:'new',kind:'cellular_balance',state:'running'};
    request=async()=>({operations:[],settings_change:{state:'idle'},busy:false});await refresh();renderBalance();})()`);
  assert.equal(a.element('cell-balance-reply').textContent,'');assert.match(a.element('cell-balance-status').textContent,/unknown/i);
});
test('an unknown allowance keeps its id so a later status can resolve it',async()=>{
  const a=app();a.context.fixture=config;
  await a.run(`(async()=>{state.authenticated=true;state.settings=fixture;state.waiting=true;state.operation='new';
    state.balanceOperation={id:'new',kind:'cellular_balance',state:'running'};
    request=async()=>({operations:[],settings_change:{state:'idle'},busy:false});await refresh();renderBalance();})()`);
  assert.equal(a.run('state.balanceOperation.id'),'new');
  await a.run(`(async()=>{request=async()=>({operations:[{id:'new',kind:'cellular_balance',state:'completed',result:'Current reply'}],settings_change:{state:'idle'},busy:false});await refresh();renderBalance();})()`);
  assert.equal(a.element('cell-balance-reply').textContent,'Current reply');
});

test('choosing hotspot retains the saved client profile and stages only hotspot settings',async()=>{
 const a=app();a.context.fixture={...config,wifi_client:{enabled:true,ssid:'Saved home'}};
 a.run(`state.settings=fixture;submit=async(path,body)=>{globalThis.submitted={path,body};return true;};`);
 a.element('wifi-client-enabled').checked=false;
 a.element('wifi-client-ssid').value='Unsaved edit';
 a.element('wifi-ssid').value='Original';a.element('wifi-channel').value='1';
 await a.element('wifi-form').listeners.submit({preventDefault(){}});
 assert.equal(a.run('submitted.path'),'/api/settings');
 assert.equal(a.run('submitted.body.wifi_client.enabled'),false);
 assert.equal(a.run('submitted.body.wifi_client.ssid'),'Saved home');
});

for(const client of [false,true])test(`saved ${client?'client':'hotspot'} mode exposes exactly one settings panel`,async()=>{
 const a=app();a.context.fixture={...config,wifi_client:{enabled:client,ssid:'Saved home'}};
 await a.run('(async()=>{state.online=true;request=async()=>fixture;await loadSettings(true);})()');
 assert.equal(a.element('wifi-client-enabled').checked,client);
 assert.equal(a.element('wifi-hotspot-enabled').checked,!client);
 assert.equal(a.element('wifi-client-settings').hidden,!client);
 assert.equal(a.element('wifi-hotspot-settings').hidden,client);
});

test('mode selection preserves both drafts and sends no configuration until prepare',()=>{
 const a=app();a.context.fixture=config;
 a.run(`state.online=true;state.settings=fixture;request=()=>{throw new Error('Mode selection wrote configuration');};`);
 a.element('wifi-ssid').value='Hotspot draft';a.element('wifi-password').value='hotspot-draft-secret';
 a.element('wifi-client-ssid').value='Client draft';a.element('wifi-client-password').value='client-draft-secret';
 const chooseClient=a.element('wifi-client-enabled').listeners.change,chooseHotspot=a.element('wifi-hotspot-enabled').listeners.change;
 assert.equal(typeof chooseClient,'function');assert.equal(typeof chooseHotspot,'function');
 for(const client of [true,false,true]){
  a.element('wifi-client-enabled').checked=client;a.element('wifi-hotspot-enabled').checked=!client;
  (client?chooseClient:chooseHotspot)();
  assert.equal(a.element('wifi-client-settings').hidden,!client);assert.equal(a.element('wifi-hotspot-settings').hidden,client);
  assert.equal(a.element('wifi-client-enabled').checked,client);assert.equal(a.element('wifi-hotspot-enabled').checked,!client);
 }
 for(const [id,value]of Object.entries({'wifi-ssid':'Hotspot draft','wifi-password':'hotspot-draft-secret','wifi-client-ssid':'Client draft','wifi-client-password':'client-draft-secret'}))assert.equal(a.element(id).value,value);
 assert.equal(a.run('state.dirty'),true);
});

test('inactive Wi-Fi form cannot prepare the other mode',async()=>{
 for(const client of [true,false]){
  const a=app();a.context.fixture=config;
  a.run(`state.settings=fixture;submit=async()=>{globalThis.submitted=true;return true;};`);
  a.element('wifi-client-enabled').checked=client;
  a.element('wifi-ssid').value='Original';a.element('wifi-channel').value='1';
  a.element('wifi-client-ssid').value='Another network';a.element('wifi-client-password').value='fixture-password';
  await a.element(client?'wifi-form':'wifi-client-form').listeners.submit({preventDefault(){}});
  assert.equal(a.run('globalThis.submitted'),undefined);
 }
});

test('configuration import review names the selected mode and hotspot DNS without passwords',async()=>{
 const a=app(),imported={...config,wifi:{...config.wifi,dns:['192.0.2.53'],password:'fixture-hotspot-password'},wifi_client:{enabled:true,ssid:'Imported home',password:'fixture-client-password'}};
 a.element('config-file').files=[{size:512,text:async()=>JSON.stringify(imported)}];
 await a.element('config-file').listeners.change();
 assert.match(a.element('config-preview').textContent,/Join existing Wi-Fi.*Imported home/);
 assert.match(a.element('config-preview').textContent,/Hotspot.*DNS.*192\.0\.2\.53/);
 assert.doesNotMatch(a.element('config-preview').textContent,/fixture-(hotspot|client)-password/);
});

test('hotspot custom DNS submits only the hotspot policy and Auto clears it',async()=>{
 const a=app();a.context.fixture=config;
 a.run(`state.settings=fixture;submit=async(path,body)=>{globalThis.submitted={path,body};return true;};`);
 a.element('wifi-ssid').value='Original';a.element('wifi-channel').value='1';
 a.element('wifi-dns-mode').value='custom';a.element('wifi-dns').value='192.0.2.53, 192.168.50.53';
 await a.element('wifi-form').listeners.submit({preventDefault(){}});
 assert.equal(a.run('JSON.stringify(submitted.body.wifi.dns)'),JSON.stringify(['192.0.2.53','192.168.50.53']));
 assert.equal(a.run('submitted.body.cellular.dns'),undefined);
 a.element('wifi-dns-mode').value='auto';await a.element('wifi-form').listeners.submit({preventDefault(){}});
 assert.equal(a.run('JSON.stringify(submitted.body.wifi.dns)'),'[]');
});

test('an empty custom DNS setting is refused before submission',async()=>{
 const a=app();a.context.fixture=config;
 a.run(`state.settings=fixture;submit=async()=>{globalThis.called=true;return true;};`);
 a.element('wifi-ssid').value='Original';a.element('wifi-channel').value='1';a.element('wifi-dns-mode').value='custom';
 await a.element('wifi-form').listeners.submit({preventDefault(){}});
 assert.equal(a.run('globalThis.called'),undefined);assert.match(a.element('wifi-form-error').textContent,/DNS/i);
});

test('cellular enable switch uses the existing action without changing Wi-Fi',async()=>{
 const a=app();a.context.fixture=config;
 a.run(`state.settings=fixture;submit=async(path,body)=>{globalThis.submitted={path,body};return true;};`);
 const change=a.element('cell-enabled').listeners.change;assert.equal(typeof change,'function');
 for(const enabled of [true,false]){
  a.element('cell-enabled').checked=enabled;await change();
  assert.equal(a.run('submitted.path'),'/api/action');assert.equal(a.run('submitted.body.kind'),enabled?'cellular_connect':'cellular_disconnect');
 }
});

for(const enabled of [true,false])test(`completed cellular ${enabled?'enable':'disable'} keeps dirty drafts and reconciles saved policy`,async()=>{
 const a=app();a.context.fixture={...config,cellular:{...config.cellular,auto_connect:!enabled}};
 a.context.saved={...config,cellular:{...config.cellular,auto_connect:enabled}};
 a.context.enabled=enabled;
 await a.run(`(async()=>{
  state.authenticated=true;state.settings=fixture;state.online=true;state.waiting=true;state.operation='switch';state.dirty=true;
  $('wifi-ssid').value='Unsaved hotspot';$('wifi-password').value='new-hotspot-password';
  $('wifi-client-ssid').value='Unsaved network';$('wifi-client-password').value='new-client-password';
  $('wifi-dns-mode').value='custom';$('wifi-dns').value='192.168.50.53';
  $('cell-auto').checked=false;$('cell-apn').value='draft.apn';$('cell-user').value='draft-user';$('cell-password').value='new-apn-password';
  $('cell-autoconnect').checked=!enabled;
  request=async path=>path==='/api/settings'?saved:{operations:[{id:'switch',kind:enabled?'cellular_connect':'cellular_disconnect',state:'completed',result:enabled?'data_connected':'data_disconnected'}],settings_change:{state:'idle'},busy:false};
  await refresh();updateControls();
 })()`);
 for(const [id,value]of Object.entries({'wifi-ssid':'Unsaved hotspot','wifi-password':'new-hotspot-password','wifi-client-ssid':'Unsaved network','wifi-client-password':'new-client-password','wifi-dns-mode':'custom','wifi-dns':'192.168.50.53','cell-apn':'draft.apn','cell-user':'draft-user','cell-password':'new-apn-password'}))assert.equal(a.element(id).value,value,`${id} draft must survive`);
 assert.equal(a.run('state.dirty'),true);
 assert.equal(a.run('state.settings.cellular.auto_connect'),enabled);
 assert.equal(a.element('cell-enabled').checked,enabled);
 assert.equal(a.element('cell-autoconnect').checked,enabled);
 assert.equal(a.element('cell-auto').checked,false);
});

for(const enabled of [true,false])test(`cellular ${enabled?'enable':'disable'} readback failure preserves drafts and waits for saved policy`,async()=>{
 const a=app();a.context.fixture={...config,cellular:{...config.cellular,auto_connect:!enabled}};
 a.context.saved={...config,cellular:{...config.cellular,auto_connect:enabled}};a.context.enabled=enabled;
 await a.run(`(async()=>{
  state.authenticated=true;state.settings=fixture;state.online=true;state.waiting=true;state.operation='switch';state.dirty=true;
  $('wifi-ssid').value='Unsaved hotspot';$('wifi-password').value='new-hotspot-password';
  $('cell-apn').value='draft.apn';$('cell-password').value='new-apn-password';$('cell-autoconnect').checked=!enabled;
  updateControls();globalThis.settingsReads=0;
  request=async path=>{
   if(path==='/api/settings'){if(++settingsReads===1)throw new APIError('control_unavailable',503);return saved;}
   return {operations:[{id:'switch',kind:enabled?'cellular_connect':'cellular_disconnect',state:'failed',error_code:'cellular_control_failed'}],settings_change:{state:'idle'},busy:false};
  };
  await refresh();updateControls();
 })()`);
 assert.equal(a.run('state.settings'),null);
 assert.match(a.element('cell-enabled-policy').textContent,/unavailable/i);
 assert.equal(a.element('cell-enabled').checked,!enabled,'no requested-policy claim before readback');
 assert.equal(a.element('cell-autoconnect').checked,!enabled);
 assert.equal(a.element('wifi-password').value,'new-hotspot-password');
 assert.equal(a.element('cell-password').value,'new-apn-password');
 await a.run('(async()=>{await refresh();updateControls();})()');
 assert.equal(a.run('settingsReads'),2);
 assert.equal(a.run('state.settings.cellular.auto_connect'),enabled);
 assert.equal(a.element('cell-enabled').checked,enabled);
 assert.equal(a.element('cell-autoconnect').checked,enabled);
 assert.equal(a.element('wifi-ssid').value,'Unsaved hotspot');
 assert.equal(a.element('wifi-password').value,'new-hotspot-password');
 assert.equal(a.element('cell-apn').value,'draft.apn');
 assert.equal(a.element('cell-password').value,'new-apn-password');
 assert.equal(a.run('state.dirty'),true);
});

for(const lost of ['restart','eviction'])for(const result of ['ok','failed'])test(`open allowance page adopts ${result} after history ${lost}`,async()=>{
 const a=app();a.context.fixture=config;
 a.run(`state.authenticated=true;state.settings=fixture;
  state.status={operations:[{id:'old',kind:'cellular_balance',state:'completed',result:'Old quota'}]};renderBalance();`);
 assert.equal(a.element('cell-balance-reply').textContent,'Old quota');
 a.context.next={operations:lost==='restart'?[]:Array.from({length:32},(_,i)=>({id:`settings-${i}`,kind:'settings',state:'completed'})),busy:false,
  allowance:{latest_status:result,latest_reply:result==='ok'?'Durable new quota':'Old quota',history:[]}};
 await a.run(`(async()=>{request=async()=>next;await refresh();renderBalance();})()`);
 assert.equal(a.element('cell-balance-reply').textContent,result==='ok'?'Durable new quota':'');
 assert.match(a.element('cell-balance-status').className,result==='ok'?/success/:/error/);
 a.context.next={...a.context.next,operations:[{id:'automatic-new',kind:'cellular_balance',state:result==='ok'?'completed':'failed',result:result==='ok'?'Automatic new quota':'',error_code:result==='failed'?'cellular_balance_failed':''}]};
 await a.run(`(async()=>{await refresh();renderBalance();})()`);
 assert.equal(a.element('cell-balance-reply').textContent,result==='ok'?'Automatic new quota':'');
 assert.match(a.element('cell-balance-status').className,result==='ok'?/success/:/error/);
});

test('interrupted durable reservation is terminal without presenting an old quota',()=>{
 const a=app();a.run(`state.status={operations:[],allowance:{latest_status:'interrupted',latest_reply:'Old quota',history:[]}};renderBalance();`);
 assert.match(a.element('cell-balance-status').textContent,/interrupted|unknown/i);
 assert.doesNotMatch(a.element('cell-balance-status').textContent,/checking|150 seconds/i);
 assert.equal(a.element('cell-balance-reply').textContent,'');
});

for(const accepted of [false,true])test(`in-flight status cannot replace ${accepted?'accepted':'pre-acceptance'} local allowance`,async()=>{
 const a=app();a.context.fixture=config;
 a.run(`state.authenticated=true;state.settings=fixture;state.status={operations:[{id:'old',kind:'cellular_balance',state:'completed',result:'Old quota'}]};renderBalance();
 request=async()=>new Promise(resolve=>{globalThis.pollReply=resolve;});globalThis.poll=refresh();`);
 a.context.accepted=accepted;
 a.run(`state.waiting=true;state.operation=accepted?'new':'';state.balanceOperation={kind:'cellular_balance',state:'queued',...(accepted?{id:'new'}:{})};renderBalance();
 pollReply({operations:[{id:'old',kind:'cellular_balance',state:'completed',result:'Old quota'}],busy:false});`);
 await a.run('poll');a.run('renderBalance();');
 assert.equal(a.element('cell-balance-reply').textContent,'');
 assert.match(a.element('cell-balance-status').textContent,/checking/i);
});

test('same-ID stale running poll cannot regress a completed allowance',async()=>{
 const a=app();a.context.fixture=config;
 await a.run(`(async()=>{state.authenticated=true;state.settings=fixture;
 state.balanceOperation={id:'done',kind:'cellular_balance',state:'completed',result:'Current quota'};
 request=async()=>({operations:[{id:'done',kind:'cellular_balance',state:'running'}],busy:true});
 await refresh();renderBalance();})()`);
 assert.equal(a.element('cell-balance-reply').textContent,'Current quota');
 assert.match(a.element('cell-balance-status').className,/success/);
});

test('unknown local result never revives an older success on a later poll',async()=>{
 const a=app();a.context.fixture=config;
 await a.run(`(async()=>{state.authenticated=true;state.settings=fixture;state.waiting=true;state.operation='new';state.balanceOperation={id:'new',kind:'cellular_balance',state:'running'};
 request=async()=>({operations:[{id:'old',kind:'cellular_balance',state:'completed',result:'Old quota'}],busy:false});
 await refresh();renderBalance();await refresh();renderBalance();})()`);
 assert.equal(a.element('cell-balance-reply').textContent,'');
 assert.match(a.element('cell-balance-status').textContent,/unknown/i);
 await a.run(`(async()=>{request=async()=>({operations:[{id:'automatic',kind:'cellular_balance',state:'completed',result:'New quota'}],busy:false});await refresh();renderBalance();})()`);
 assert.equal(a.element('cell-balance-reply').textContent,'New quota');
});

test('local rejection remains visible until a newer authoritative allowance arrives',async()=>{
 const a=app();a.context.fixture=config;
 await a.run(`(async()=>{state.authenticated=true;state.settings=fixture;state.status={operations:[{id:'old',kind:'cellular_balance',state:'completed',result:'Old quota'}]};
 request=async()=>{throw new APIError('control_busy',409);};await submit('/api/action',{kind:'cellular_balance'});
 request=async()=>state.status;await refresh();renderBalance();})()`);
 assert.equal(a.element('cell-balance-reply').textContent,'');
 assert.match(a.element('cell-balance-status').textContent,/lookup failed/i);
 await a.run(`(async()=>{request=async()=>({operations:[],allowance:{latest_status:'ok',latest_reply:'New durable quota'},busy:false});await refresh();renderBalance();})()`);
 assert.equal(a.element('cell-balance-reply').textContent,'New durable quota');
});

test('a delayed status poll cannot replace a newer connection report or revive an ended session',async()=>{
  const a=app();a.context.fixture=config;
  a.run(`state.authenticated=true;state.csrf='owner';state.settings=fixture;globalThis.polls=[];
    request=async path=>new Promise(resolve=>polls.push(resolve));`);
  const old=a.run('refresh()'),recent=a.run('refresh()');
  a.run(`polls[1]({operations:[],settings_change:{},connection_check:{id:'new'}})`);await recent;
  a.run(`polls[0]({operations:[],settings_change:{},connection_check:{id:'old'}})`);await old;
  assert.equal(a.run('state.status.connection_check.id'),'new');
  const ended=a.run('refresh()');a.run('showLogin()');
  a.run(`polls[2]({operations:[],connection_check:{id:'private'}})`);await ended;
  assert.equal(a.run('state.status'),null);
});
