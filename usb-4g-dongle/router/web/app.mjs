import {validateConfig,parseImport,cellularView,cellularBalanceView,freshness,operationMessage,formatBytes,formatDuration,formatPercent,chartPath} from './model.mjs';
import {mountTravel} from './travel.mjs';
import {mountTerminal} from './terminal.mjs';
import {allowanceGraph,allowanceTime,allowanceReplyView} from './allowance.mjs';

const $=id=>document.getElementById(id),all=selector=>[...document.querySelectorAll(selector)];
const state={csrf:'',authenticated:false,online:false,status:null,settings:null,received:0,page:'overview',operation:'',operationKey:'',waiting:false,uncertain:false,dirty:false,replaceForms:false,refreshCellularPolicy:false,imported:null,balanceOperation:null};
const pages={overview:'Overview',cellular:'Cellular',allowance:'Allowance',wifi:'Wi-Fi & clients',system:'System',logs:'Logs',configuration:'Configuration',terminal:'Terminal'};
const terminalPanel=mountTerminal({root:document,origin:location.origin,getSession:()=>({authenticated:state.authenticated,csrf:state.csrf})});
const travelPanel=mountTravel({
  get:$,post:body=>request('/api/action',{method:'POST',body}),refresh:()=>refresh(),
  expired:()=>showLogin('Your session expired. Sign in again.')
});
let refreshTimer,toastTimer,logsRefreshed=0,statusSequence=0;

function text(id,value){$(id).textContent=value??'Unavailable';}
function toast(message,tone='warning'){clearTimeout(toastTimer);text('toast-message',message);$('toast').className=`notice ${tone}`;$('toast').hidden=false;if(tone==='success')toastTimer=setTimeout(()=>{$('toast').hidden=true;},7000);}
class APIError extends Error{constructor(code,status){super(code);this.code=code;this.status=status;}}
async function request(path,{method='GET',body}={}){
  const controller=new AbortController(),timer=setTimeout(()=>controller.abort(),9000);
  try{
    const headers={};if(body!==undefined){headers['Content-Type']='application/json';headers['X-CSRF-Token']=state.csrf;}
    const response=await fetch(path,{method,headers,body:body===undefined?undefined:JSON.stringify(body),credentials:'same-origin',cache:'no-store',signal:controller.signal});
    let value;try{value=await response.json();}catch{throw new APIError('invalid_response',response.status);}
    if(!response.ok)throw new APIError(value.error||'request_failed',response.status);return value;
  }finally{clearTimeout(timer);}
}

function showLogin(message=''){
  statusSequence++;
  terminalPanel.reset();travelPanel.reset();
  state.authenticated=false;state.csrf='';state.status=null;state.settings=null;state.online=false;state.waiting=false;state.operation='';state.balanceOperation=null;renderBalance();state.replaceForms=false;state.refreshCellularPolicy=false;state.imported=null;
  $('app-shell').hidden=true;$('login-screen').hidden=false;$('password').value='';$('logs-text').textContent='Sign in to load logs.';$('clients-body').replaceChildren();text('login-error',message);
  clearTimeout(refreshTimer);
}
async function showApp(session){
  state.csrf=session.csrf_token;state.authenticated=true;$('login-screen').hidden=true;$('app-shell').hidden=false;$('password').value='';
  setPage(pages[location.hash.slice(1)]?location.hash.slice(1):'overview');
  try{await loadSettings(true);}catch(error){handleError(error);}
  await refresh();
}
function handleError(error){if(error instanceof APIError&&error.status===401){showLogin('Your session expired. Sign in again.');return;}toast(error?.message==='control_busy'?'Another request is still running.':error?.message==='settings_recovery_required'?'Confirm or restore the pending settings first.':'The request could not be completed. Check the current router state.','error');}

$('login-form').addEventListener('submit',async event=>{
  event.preventDefault();$('login-submit').disabled=true;text('login-error','');
  try{const session=await request('/api/login',{method:'POST',body:{username:$('username').value,password:$('password').value}});await showApp(session);}
  catch(error){text('login-error',error instanceof APIError&&error.status===429?'Too many attempts. Wait one minute before trying again.':error instanceof APIError&&error.status===401?'Administrator or password is incorrect.':'Cannot reach the router. Check your local connection.');}
  finally{$('login-submit').disabled=false;}
});
$('logout').addEventListener('click',async()=>{try{await request('/api/logout',{method:'POST',body:{}});}catch{}showLogin();});
$('toast-dismiss').addEventListener('click',()=>{$('toast').hidden=true;});

function setPage(page){
  if(!pages[page])return;state.page=page;location.hash=page;text('page-title',pages[page]);
  all('.page').forEach(element=>element.hidden=element.id!==`view-${page}`);
  terminalPanel.setVisible(page==='terminal');
  all('[data-page]').forEach(button=>{const active=button.dataset.page===page;button.classList.toggle('active',active);if(active)button.setAttribute('aria-current','page');else button.removeAttribute('aria-current');});
  if(page==='logs')loadLogs();
}
all('[data-page]').forEach(button=>button.addEventListener('click',()=>setPage(button.dataset.page)));
all('[data-go]').forEach(button=>button.addEventListener('click',()=>setPage(button.dataset.go)));
window.addEventListener('hashchange',()=>{const page=location.hash.slice(1);if(pages[page]&&page!==state.page)setPage(page);});

async function loadSettings(force=false){
  state.settings=await request('/api/settings');state.replaceForms=false;
  if(state.refreshCellularPolicy){$('cell-autoconnect').checked=state.settings.cellular.auto_connect;state.refreshCellularPolicy=false;}
  if(state.dirty&&!force)return;
  const c=state.settings;text('wifi-form-error','');text('wifi-client-error','');text('cell-form-error','');$('wifi-client-enabled').checked=!!c.wifi_client?.enabled;$('wifi-client-ssid').value=c.wifi_client?.ssid||'';$('wifi-client-password').value='';$('wifi-ssid').value=c.wifi.ssid;$('wifi-channel').value=String(c.wifi.channel);$('wifi-password').value='';
  $('wifi-dns-mode').value=c.wifi.dns?.length?'custom':'auto';$('wifi-dns').value=(c.wifi.dns||[]).join(', ');
  $('cell-auto').checked=c.cellular.auto_config;$('cell-apn').value=c.cellular.apn||'';$('cell-user').value=c.cellular.username||'';$('cell-password').value='';$('cell-clear-password').checked=false;$('cell-autoconnect').checked=c.cellular.auto_connect;state.dirty=false;updateControls();
}
for(const id of ['wifi-form','wifi-client-form','cellular-form'])$(id).addEventListener('input',()=>{state.dirty=true;updateControls();});
for(const id of ['wifi-client-enabled','wifi-hotspot-enabled'])$(id).addEventListener('change',()=>{
  if(!$(id).checked)return;
  $('wifi-client-enabled').checked=id==='wifi-client-enabled';state.dirty=true;updateControls();
});
$('cell-auto').addEventListener('change',updateControls);

function row(values){const tr=document.createElement('tr');for(const value of values){const td=document.createElement('td');td.textContent=value??'Unavailable';tr.append(td);}return tr;}
function table(id,values,empty,columns){const body=$(id);body.replaceChildren();if(!values.length){const tr=document.createElement('tr'),td=document.createElement('td');td.colSpan=columns;td.className='table-empty';td.textContent=empty;tr.append(td);body.append(tr);return;}for(const valuesRow of values)body.append(row(valuesRow));}
function details(id,values){const target=$(id);target.replaceChildren();for(const[label,value]of values){const div=document.createElement('div'),dt=document.createElement('dt'),dd=document.createElement('dd');dt.textContent=label;dd.textContent=value??'Unavailable';div.append(dt,dd);target.append(div);}}

function render(){
  const r=state.status;if(!r)return;const s=r.snapshot,c=s.cellular||{},view=cellularView(c),w=s.wifi||{},memory=s.memory,storage=s.storage;
  text('overview-data',view.data);text('overview-cell-detail',`${view.technology} · ${view.state}`);text('overview-operator',c.operator||'Operator not reported');
  text('overview-wifi',w.state==='connected'?(w.mode==='AP'?'Hotspot active':w.mode==='managed'&&w.ipv4_addresses?.length?'Wi-Fi joined':'Waiting for address'):w.state||'Unavailable');text('overview-ssid',w.ssid||'SSID unavailable');
  text('overview-clients',w.mode==='managed'?'Existing network':Array.isArray(s.clients)?`${s.clients.length}${s.unavailable?.clients_more?'+':''} station${s.clients.length===1?'':'s'}`:'Station information unavailable');
  text('overview-uptime',formatDuration(s.uptime_seconds));text('overview-os',s.system?.distribution||'Operating system unavailable');text('overview-hostname',s.system?.hostname||'');text('overview-temp',typeof s.temperature_c==='number'?`${s.temperature_c.toFixed(0)}°C · highest sensor`:'Temperature unavailable');
  text('cpu-value',formatPercent(s.cpu?.busy_percent));text('cpu-cores',s.cpu?.cores?`${s.cpu.cores} CPU cores`:'Core count unavailable');
  const memoryPercent=memory?.total_bytes?100*(memory.total_bytes-memory.available_bytes)/memory.total_bytes:null;
  text('ram-value',formatPercent(memoryPercent));text('ram-available',memory?`${formatBytes(memory.available_bytes)} available`:'Available memory unknown');text('ram-total',memory?`${formatBytes(memory.total_bytes)} total`:'');
  $('cpu-chart-path').setAttribute('d',chartPath(r.history,p=>p.cpu_busy_percent));$('ram-chart-path').setAttribute('d',chartPath(r.history,p=>memory?.total_bytes?100*(memory.total_bytes-p.memory_available_bytes)/memory.total_bytes:null));
  table('traffic-body',[['Cellular',s.traffic?.cellular],['Wi-Fi',s.traffic?.wifi],['USB',s.traffic?.usb]].map(([name,counters])=>[name,formatBytes(counters?.rx_bytes),formatBytes(counters?.tx_bytes)]),'Traffic information unavailable',3);
  for(const[id,value]of Object.entries({'cell-state':view.state,'cell-registration':view.registration,'cell-operator':c.operator||'Not reported','cell-technology':view.technology,'cell-data':view.data,'cell-internet':view.internet,'cell-signal':view.signal,'wifi-state':w.state||'Unavailable','wifi-mode':w.mode||'Unavailable','wifi-live-channel':w.channel??'Unavailable'}))text(id,value);
  text('wifi-mode-label',w.mode==='managed'?'Existing Wi-Fi network':w.mode==='AP'?'Hotspot':'Unavailable');text('wifi-ipv4',w.ipv4_addresses?.join(', ')||'Not assigned');
  const clients=Array.isArray(s.clients)?s.clients:[];text('clients-count',Array.isArray(s.clients)?`${clients.length}${s.unavailable?.clients_more?'+':''}`:'Unavailable');
  table('clients-body',clients.map(client=>[client.hostname||'Unnamed station',client.ip||'No active DHCP lease',client.mac,typeof client.signal_dbm==='number'?`${client.signal_dbm} dBm`:'Unavailable',client.authorized===true?'Authorized':client.authorized===false?'Not authorized':'Not reported']),w.mode==='managed'?'Client mode does not serve hotspot stations.':Array.isArray(s.clients)?'No Wi-Fi stations are currently reported.':'Station information is unavailable.',5);
  details('system-health',[['Uptime',formatDuration(s.uptime_seconds)],['CPU usage',formatPercent(s.cpu?.busy_percent)],['CPU cores',s.cpu?.cores||'Unavailable'],['Memory total',formatBytes(memory?.total_bytes)],['Memory available',formatBytes(memory?.available_bytes)],['Swap total',formatBytes(memory?.swap_total_bytes)],['Disk available',formatBytes(storage?.available_bytes)],['Disk total',formatBytes(storage?.total_bytes)],['Highest thermal sensor',typeof s.temperature_c==='number'?`${s.temperature_c.toFixed(1)}°C`:'Unavailable']]);
  details('system-info',[['Hostname',s.system?.hostname],['Operating system',s.system?.distribution],['Kernel',s.system?.kernel],['Architecture',s.system?.architecture],['Modem firmware',c.firmware],['Clock synchronization',s.clock_synced?'Synchronized':'Not synchronized'],['Web management','HTTPS · port 443'],['HTTP access','Port 80 → HTTPS 443'],['SSH','Port 22 · administrator key required']]);
  renderBalance();renderPending();renderConnection();updateControls();
}

function balanceObservation(status){
  const a=status?.allowance;
  return {operationID:status?.operations?.filter(op=>op.kind==='cellular_balance').at(-1)?.id||'',
    summary:a?JSON.stringify([a.latest_attempt_at,a.latest_status,a.latest_attempt_error,a.latest_reply_at,a.latest_reply]):''};
}

function renderBalance(){
  const operationView=cellularBalanceView(state.status?.operations||[],state.balanceOperation),a=state.status?.allowance;
  state.balanceOperation=operationView.operation;
  const view=allowanceReplyView(a,operationView);
  text('cell-balance-status',view.message);$('cell-balance-status').className=`hint ${view.tone}`;
  text('cell-balance-reply',view.reply);$('cell-balance-reply').hidden=!view.reply;
  text('allowance-reply-at',view.reply&&a?.latest_reply===view.reply?`Last received · ${allowanceTime(a.latest_reply_at)}`:'');
  text('allowance-schedule',a?.enabled?`${a.schedule} · Vietnam (UTC+7)`:'Unavailable');
  text('allowance-attempt',allowanceTime(a?.latest_attempt_at));
  text('allowance-history-error',a?.history_error?'History storage is unavailable. Existing records were preserved; daily automatic checks are paused.':'');
  $('allowance-history-error').hidden=!a?.history_error;
  const chart=allowanceGraph(a?.history),last=chart.points.at(-1);
  text('allowance-last-reading',last?`${last.remaining_mb.toLocaleString('en-GB')} MB · ${last.package} · ${last.day}`:'No numeric reading yet');
  text('allowance-chart-scale',last?`0–${chart.maxMB.toLocaleString('en-GB')} MB`:'');
  text('allowance-first-day',chart.firstDay);text('allowance-last-day',chart.lastDay);
  if(last)$('allowance-chart').removeAttribute('hidden');else $('allowance-chart').setAttribute('hidden','');
  $('allowance-chart-empty').hidden=!!last;
  $('allowance-chart-path').setAttribute('d',chart.path);
  const dots=$('allowance-chart-points');dots.replaceChildren();
  for(const point of chart.points){
    const dot=document.createElementNS('http://www.w3.org/2000/svg','circle'),title=document.createElementNS('http://www.w3.org/2000/svg','title');
    dot.setAttribute('cx',point.x);dot.setAttribute('cy',point.y);dot.setAttribute('r','3.5');
    title.textContent=`${point.day} · ${point.package} · ${point.remaining_mb} MB`;dot.append(title);dots.append(dot);
  }
}

function renderConnection(){
  if(!state.authenticated)return;const elapsed=(performance.now()-state.received)/1000;const value=state.status?freshness(state.status.snapshot,elapsed):{stale:true};const unhealthy=!state.online||value.stale;
  text('link-state',!state.online?'Connection unavailable':value.stale?'Observations are stale':'Local connection active');$('link-dot').className=`status-dot${unhealthy?' warning':''}`;
  $('connection-warning').hidden=!unhealthy;
  if(unhealthy)text('connection-warning',!state.online?'The router cannot be reached. Displayed values may be out of date. Wi-Fi startup recovery may request a restart; check USB access if it does not return.':'The router is responding, but some observations are old. Check current state before making changes.');
}

function renderPending(){
  const p=state.status?.settings_change||{},visible=['applying','pending_restart','pending_confirmation','rolling_back','restart_restoring','recovery_failed'].includes(p.state);$('pending-banner').hidden=!visible;
  $('restart-settings').hidden=p.state!=='pending_restart';$('confirm-settings').hidden=p.state!=='pending_confirmation';$('rollback-settings').hidden=!['pending_restart','pending_confirmation','recovery_failed'].includes(p.state);
  if(p.state==='applying'){text('pending-title','Applying settings');text('pending-description','The router is changing its profile and checking the observed result. Wi-Fi may disconnect briefly.');}
  if(p.state==='pending_restart'){text('pending-title','Wi-Fi settings prepared');text('pending-description',`Restart the router to ${p.wifi_mode==='client'?'join':'start'} “${p.ssid||'the saved network'}”. The running connection has not changed. USB management remains available.`);}
  if(p.state==='restart_restoring'){text('pending-title','Restarting to restore previous Wi-Fi');text('pending-description','The previous profile is saved for startup. If USB access does not return, a physical power cycle may be required.');}
  if(p.state==='pending_confirmation'){
    const remaining=Math.max(0,(p.remaining_seconds||0)-Math.floor((performance.now()-state.received)/1000));text('pending-title',remaining?`Confirm Wi-Fi settings · ${remaining}s`:'Confirmation window elapsed');
    text('pending-description',remaining?(p.wifi_mode==='client'?`The router joined “${p.ssid||'the saved network'}”. Select Keep settings after checking access. Unconfirmed changes restore the previous mode through a restart.`:`Join “${p.ssid||'the new network'}”, then select Keep settings. Unconfirmed changes restore the previous mode through a restart.`):'Waiting for the router to restore previous settings. USB access remains available.');
  }
  if(p.state==='rolling_back'){text('pending-title','Restoring previous settings');text('pending-description','The router is restoring the saved Wi-Fi profile. A restart may follow.');}
  if(p.state==='recovery_failed'){text('pending-title','Settings recovery needs attention');text('pending-description','The previous profile or its restart could not be verified. USB management remains available; a physical power cycle may be required.');}
  for(const id of ['restart-settings','confirm-settings','rollback-settings'])$(id).disabled=!state.online||state.waiting||!!state.status?.busy;
}

function updateControls(){
  const pending=['applying','pending_restart','pending_confirmation','rolling_back','restart_restoring','recovery_failed'].includes(state.status?.settings_change?.state),disabled=!state.online||!state.settings||state.waiting||state.uncertain||!!state.status?.busy||pending,client=$('wifi-client-enabled').checked;
  travelPanel.update(state.status,state.online,state.waiting||state.uncertain||!!state.status?.busy||pending,performance.now()-state.received);
  $('wifi-hotspot-enabled').checked=!client;
  $('wifi-client-settings').hidden=!client;$('wifi-hotspot-settings').hidden=client;
  for(const id of ['wifi-client-enabled','wifi-hotspot-enabled'])$(id).disabled=disabled;
  all('.mutation').forEach(button=>button.disabled=disabled||(button.id==='config-import'&&!state.imported));
  all('#wifi-form input,#wifi-form select,#wifi-form button').forEach(input=>input.disabled=disabled||client);
  all('#wifi-client-form input,#wifi-client-form button').forEach(input=>input.disabled=disabled||!client);
  all('#cellular-form input').forEach(input=>input.disabled=disabled);
  const auto=$('cell-auto').checked;for(const id of ['cell-apn','cell-user','cell-password','cell-clear-password'])$(id).disabled=disabled||auto;
  for(const id of ['wifi-client-ssid','wifi-client-password'])$(id).disabled=disabled||!$('wifi-client-enabled').checked;
  $('wifi-dns').disabled=disabled||client||$('wifi-dns-mode').value!=='custom';
  $('wifi-dns-fields').hidden=$('wifi-dns-mode').value!=='custom';
  if(state.settings){$('cell-enabled').checked=state.settings.cellular.auto_connect;text('cell-enabled-policy',state.settings.cellular.auto_connect?'Saved policy: enabled at startup.':'Saved policy: disabled at startup.');}
  else text('cell-enabled-policy','Saved policy unavailable. Waiting for settings readback.');
}

async function refresh(){
  clearTimeout(refreshTimer);if(!state.authenticated)return;
  const sequence=++statusSequence;
  const requestedOperation=state.operation,requestedBalance=state.balanceOperation;
  try{
    const r=await request('/api/status');
    if(sequence!==statusSequence||!state.authenticated)return;
    state.status=r;state.received=performance.now();state.online=true;state.uncertain=false;
    // Only a poll begun after the retained result may retire it. A local
    // submission or completion during this poll still owns its pending/result view.
    if(requestedBalance===state.balanceOperation)state.balanceOperation=cellularBalanceView(r.operations||[],state.balanceOperation,true,balanceObservation(r)).operation;
    const op=r.operations?.find(value=>value.id===state.operation);
    if(requestedOperation===state.operation){
      if(op){const key=[op.id,op.state,op.result,op.error_code].join(':');if(key!==state.operationKey){state.operationKey=key;const view=operationMessage(op);toast(view.message,view.tone);if(['completed','failed'].includes(op.state)){state.waiting=false;if(['settings','confirm','rollback'].includes(op.kind)){state.settings=null;state.replaceForms=true;}else if(['cellular_connect','cellular_disconnect'].includes(op.kind)){state.settings=null;state.refreshCellularPolicy=true;}}}}
      else if(state.waiting&&requestedOperation&&!r.busy){
        state.waiting=false;state.operation='';state.settings=null;
        if(state.balanceOperation?.id===requestedOperation)state.balanceOperation={id:requestedOperation,kind:'cellular_balance',state:'failed',error_code:'cellular_balance_unknown',observed:balanceObservation(r)};
        toast('The previous request result is no longer available. Check the current settings before retrying.','warning');
      }
    }
    const change=r.settings_change;if(change?.state==='rolled_back'&&state.lastRollback!==change.id){state.lastRollback=change.id;toast('Previous settings restored. The change was not kept.','warning');state.settings=null;state.replaceForms=true;}
    if(!state.settings&&!r.busy){try{await loadSettings(state.replaceForms);}catch(error){if(error instanceof APIError&&error.status===401)throw error;}}
    render();
    if(state.page==='logs'&&$('logs-auto').checked&&performance.now()-logsRefreshed>15000)loadLogs();
  }catch(error){if(sequence!==statusSequence||!state.authenticated)return;if(error instanceof APIError&&error.status===401){showLogin('Your session expired. Sign in again.');return;}state.online=false;renderConnection();updateControls();}
  if(state.authenticated&&sequence===statusSequence)refreshTimer=setTimeout(refresh,4000);
}

async function submit(path,body){
  const balance=body?.kind==='cellular_balance';
  if(balance){state.balanceOperation={kind:'cellular_balance',state:'queued'};renderBalance();}
  state.waiting=true;state.operation='';state.operationKey='';updateControls();
  try{const op=await request(path,{method:'POST',body});state.operation=op.id;state.operationKey='';if(balance){state.balanceOperation=op;renderBalance();}toast('Request queued. Waiting for the observed result.','pending');await refresh();return true;}
  catch(error){state.waiting=false;if(balance){state.balanceOperation={kind:'cellular_balance',state:'failed',error_code:error instanceof APIError?'cellular_balance_failed':'cellular_balance_unknown',observed:balanceObservation(state.status)};renderBalance();}if(error instanceof APIError){handleError(error);}else{state.uncertain=true;toast('The result is unknown. Reconnect to check the router before retrying.','warning');}updateControls();return false;}
}
all('[data-action]').forEach(button=>button.addEventListener('click',()=>submit('/api/action',{kind:button.dataset.action})));
$('cell-enabled').addEventListener('change',()=>submit('/api/action',{kind:$('cell-enabled').checked?'cellular_connect':'cellular_disconnect'}));
$('wifi-dns-mode').addEventListener('change',updateControls);
$('wifi-form').addEventListener('submit',async event=>{
  event.preventDefault();if(!state.settings||$('wifi-client-enabled').checked)return;const c=structuredClone(state.settings);c.wifi={ssid:$('wifi-ssid').value,password:$('wifi-password').value,channel:Number($('wifi-channel').value)};
  c.wifi_client={...(c.wifi_client||{ssid:''}),enabled:false};
  try{c.wifi.dns=$('wifi-dns-mode').value==='custom'?$('wifi-dns').value.trim().split(/[\s,]+/):[];if(c.wifi.dns.length&&!c.wifi.dns[0])throw new Error('Enter at least one custom DNS address.');validateConfig(c);text('wifi-form-error','');if(await submit('/api/settings',c))$('wifi-password').value='';}catch(error){text('wifi-form-error',error.message);}
});
$('wifi-client-form').addEventListener('submit',async event=>{
  event.preventDefault();if(!state.settings||!$('wifi-client-enabled').checked)return;const c=structuredClone(state.settings),ssid=$('wifi-client-ssid').value,password=$('wifi-client-password').value;
  try{
    if(!password&&ssid!==state.settings.wifi_client?.ssid)throw new Error('Enter the password for a new network.');
    c.wifi_client={enabled:true,ssid,password};validateConfig(c);text('wifi-client-error','');
    if(await submit('/api/settings',c))$('wifi-client-password').value='';
  }catch(error){text('wifi-client-error',error.message);}
});
$('restart-settings').addEventListener('click',()=>$('reboot-dialog').showModal());
$('cellular-form').addEventListener('submit',async event=>{
  event.preventDefault();if(!state.settings)return;const c=structuredClone(state.settings),auto=$('cell-auto').checked;
  c.cellular={auto_config:auto,apn:auto?'':$('cell-apn').value,username:auto?'':$('cell-user').value,password:auto?'':$('cell-password').value,clear_password:auto||$('cell-clear-password').checked,auto_connect:$('cell-autoconnect').checked};
  try{validateConfig(c);text('cell-form-error','');if(await submit('/api/settings',c))$('cell-password').value='';}catch(error){text('cell-form-error',error.message);}
});
for(const[id,kind]of [['confirm-settings','confirm'],['rollback-settings','rollback']])$(id).addEventListener('click',()=>{const transaction=state.status?.settings_change?.id;if(transaction)submit('/api/action',{kind,transaction_id:transaction});});

async function loadLogs(){if(!state.authenticated)return;try{const value=await request('/api/logs');text('logs-text',value.text||'No recent entries.');text('logs-limit',value.truncated?'Output is limited. Only the most recent bounded entries are shown.':'Up to 100 recent service entries.');logsRefreshed=performance.now();}catch(error){if(error instanceof APIError&&error.status===401)showLogin('Your session expired. Sign in again.');else text('logs-text','Logs are unavailable while the controller is busy or disconnected.');}}
$('logs-refresh').addEventListener('click',loadLogs);
$('config-export').addEventListener('click',async()=>{try{const value=await request('/api/configuration'),url=URL.createObjectURL(new Blob([JSON.stringify(value,null,2)+'\n'],{type:'application/json'})),link=document.createElement('a');link.href=url;link.download='ufi-router-config.json';link.click();setTimeout(()=>URL.revokeObjectURL(url),1000);}catch(error){handleError(error);}});
$('config-file').addEventListener('change',async()=>{
  state.imported=null;text('config-error','');const file=$('config-file').files[0];if(!file){text('config-preview','No file selected.');updateControls();return;}
  try{if(file.size>16384)throw new Error('Configuration file is too large.');state.imported=parseImport(await file.text());const c=state.imported,mode=c.wifi_client?.enabled?`Join existing Wi-Fi “${c.wifi_client.ssid}”`:`Hotspot “${c.wifi.ssid}”`;text('config-preview',`Wi-Fi mode: ${mode}. Saved hotspot: ${c.wifi.ssid} · channel ${c.wifi.channel}. Hotspot client DNS: ${c.wifi.dns?.length?c.wifi.dns.join(', '):'Automatic'}. APN: ${c.cellular.auto_config?'automatic':c.cellular.apn}. Wi-Fi changes require restart and confirmation.`);}catch(error){text('config-error',error.message);text('config-preview','The file has not been applied.');}updateControls();
});
$('config-import').addEventListener('click',async()=>{if(state.imported&&await submit('/api/configuration',state.imported)){state.imported=null;$('config-file').value='';text('config-preview','Request submitted. Check its observed result above.');updateControls();}});
$('reboot-open').addEventListener('click',()=>$('reboot-dialog').showModal());$('reboot-cancel').addEventListener('click',()=>$('reboot-dialog').close());$('reboot-confirm').addEventListener('click',()=>{$('reboot-dialog').close();submit('/api/action',{kind:'reboot'});});
setInterval(()=>{if(state.authenticated){renderPending();renderConnection();}},1000);

request('/api/session').then(showApp).catch(()=>showLogin());
