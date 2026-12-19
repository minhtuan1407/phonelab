const unavailable='Unavailable';
const object=value=>value!==null && typeof value==='object' && !Array.isArray(value);
const fail=message=>{throw new Error(message);};
function keys(value,allowed){if(!object(value)||Object.keys(value).some(key=>!allowed.includes(key))) fail('Unsupported configuration fields.');}
function ascii(value,max){return typeof value==='string'&&value.length<=max&&/^[\x20-\x7e]*$/.test(value);}
function validDNS(value){
  if(typeof value!=='string'||!/^\d+\.\d+\.\d+\.\d+$/.test(value))return false;
  const parts=value.split('.');if(parts.some(part=>String(Number(part))!==part||Number(part)>255))return false;
  const octets=parts.map(Number);
  return octets[0]!==127&&!(octets[0]>=224&&octets[0]<=239)&&!(octets[0]===169&&octets[1]===254)&&!octets.every(n=>n===0)&&!octets.every(n=>n===255);
}

export function validateConfig(config){
  keys(config,['version','wifi','wifi_client','cellular']);if(config.version!==1) fail('This configuration version is not supported.');
  keys(config.wifi,['ssid','password','channel','dns']);keys(config.cellular,['auto_config','apn','username','password','clear_password','auto_connect']);
  const w=config.wifi,c=config.cellular;
  if(w.dns!==undefined&&(!Array.isArray(w.dns)||w.dns.length>4||w.dns.some(value=>!validDNS(value))||new Set(w.dns).size!==w.dns.length))fail('Enter up to four distinct unicast IPv4 DNS addresses for hotspot clients.');
  if(typeof w.ssid!=='string'||!w.ssid.length||new TextEncoder().encode(w.ssid).length>32||/[\p{Cc}\p{Zl}\p{Zp}]/u.test(w.ssid)||w.ssid.isWellFormed?.()===false) fail('Wi-Fi name must contain 1–32 UTF-8 bytes with no control characters.');
  if(!Number.isInteger(w.channel)||w.channel<1||w.channel>11) fail('Choose a Wi-Fi channel from 1 to 11.');
  if(w.password!==undefined&&(typeof w.password!=='string'||w.password!==''&&(!ascii(w.password,63)||w.password.length<8))) fail('Wi-Fi password must contain 8–63 ASCII characters, or stay blank to keep the current password.');
  if(config.wifi_client!==undefined){
    const client=config.wifi_client;keys(client,['enabled','ssid','password']);
    if(typeof client.enabled!=='boolean'||typeof client.ssid!=='string')fail('Existing-network fields are invalid.');
    if((client.enabled||client.ssid!=='')&&(!client.ssid.length||new TextEncoder().encode(client.ssid).length>32||/[\p{Cc}\p{Zl}\p{Zp}]/u.test(client.ssid)||client.ssid.isWellFormed?.()===false))fail('Network name must contain 1–32 UTF-8 bytes with no control characters.');
    if(client.password!==undefined&&(typeof client.password!=='string'||client.password!==''&&(!client.ssid||!ascii(client.password,63)||client.password.length<8)))fail('Network password must contain 8–63 ASCII characters, or stay blank for the same saved network.');
  }
  if(typeof c.auto_config!=='boolean'||typeof c.auto_connect!=='boolean'||typeof c.apn!=='string') fail('Cellular profile fields are invalid.');
  if(c.username!==undefined&&!ascii(c.username,64)||c.password!==undefined&&!ascii(c.password,128)||c.clear_password!==undefined&&typeof c.clear_password!=='boolean') fail('Cellular credentials contain invalid characters.');
  if(c.clear_password&&c.password) fail('Enter a new password or clear the stored password.');
  if(c.auto_config){if(c.apn!=='') fail('Leave APN empty when using automatic configuration.');}
  else if(c.apn.length<1||c.apn.length>100||c.apn.split('.').some(label=>!label.length||label.length>63||!/^[a-z\d](?:[a-z\d-]*[a-z\d])?$/i.test(label))) fail('Enter a valid APN using letters, numbers, dots and hyphens.');
  return config;
}

export function parseImport(text){if(typeof text!=='string'||new TextEncoder().encode(text).length>16384) fail('Configuration file is too large.');let value;try{value=JSON.parse(text);}catch{fail('The file is not valid JSON.');}return validateConfig(value);}
export function formatBytes(value){if(typeof value!=='number'||!Number.isFinite(value)||value<0)return unavailable;if(value===0)return '0 B';const units=['B','KiB','MiB','GiB','TiB'];let i=0;while(value>=1024&&i<units.length-1){value/=1024;i++;}return `${value.toFixed(i?1:0)} ${units[i]}`;}
export function formatDuration(value){if(typeof value!=='number'||!Number.isFinite(value)||value<0)return unavailable;const n=Math.floor(value),days=Math.floor(n/86400),hours=Math.floor(n%86400/3600),minutes=Math.floor(n%3600/60);if(days)return `${days}d ${hours}h`;if(hours)return `${hours}h ${minutes}m`;if(minutes)return `${minutes}m ${n%60}s`;return `${n}s`;}
export function formatPercent(value){return typeof value==='number'&&Number.isFinite(value)?`${value.toFixed(value%1?1:0)}%`:unavailable;}
export function cellularView(c={}){
  const q=c.signal_quality,reported=typeof q==='number'&&Number.isFinite(q)&&q>=0&&q<=100;
  return {state:c.state||'Unknown',registration:c.registration||'Unknown',technology:Array.isArray(c.technologies)&&c.technologies.length?c.technologies.join(', ').toUpperCase():'Not reported',data:c.data_connected===true?'Connected':c.data_connected===false?'Disconnected':'Unknown',internet:c.internet==='verified'?'Verified':'Not tested',signal:reported?`${q}%${c.signal_recent?'':' (last report)'}`:unavailable};
}
export function freshness(snapshot={},elapsed=0){const age=typeof snapshot.age_seconds==='number'?snapshot.age_seconds+Math.max(0,elapsed):Infinity;return {age,stale:!!snapshot.stale||!Number.isFinite(age)||age<0||age>15};}

const errors={cellular_balance_busy:'A carrier session was already active. Mobile data can still work. Finish that session before checking the balance again.',cellular_balance_failed:'The allowance lookup failed. No automatic retry was made.',cellular_balance_unknown:'The lookup result is unknown. No automatic retry was made.',apply_failed:'The settings could not be applied.',readback_mismatch:'The observed settings did not match the request.',rollback_failed:'Previous settings could not be fully restored. USB access remains available.',cellular_control_failed:'The data connection could not be changed. Check the SIM, signal and APN.',reboot_schedule_failed:'The restart could not be scheduled.',settings_change_rejected:'The change was rejected.'};
export function operationMessage(op={}){
  if(op.kind==='cellular_balance'){
    if(['queued','running'].includes(op.state))return {tone:'pending',message:'Checking remaining data… This can take up to 150 seconds.'};
    if(op.state==='completed')return {tone:'success',message:'Carrier reply received.'};
  }
  if(op.state==='queued')return {tone:'pending',message:'Request queued.'};
  if(op.state==='running')return {tone:'pending',message:'Applying the request…'};
  if(op.state==='failed')return {tone:'error',message:errors[op.error_code]||'The request failed. Check the current router state before retrying.'};
  if(op.state==='completed')switch(op.result){
    case 'pending_restart':return {tone:'pending',message:'Wi-Fi settings prepared. Restart the router to connect.'};
    case 'restart_restoring':return {tone:'warning',message:'The router is restarting to restore previous settings.'};
    case 'pending_confirmation':return {tone:'pending',message:'New Wi-Fi settings are active. Confirm to keep them.'};
    case 'confirmed':case 'applied':return {tone:'success',message:'Settings saved.'};
    case 'rolled_back':return {tone:'warning',message:'Previous settings restored.'};
    case 'data_connected':return {tone:'success',message:'Mobile-data connection active. Internet availability is unverified.'};
    case 'data_disconnected':return {tone:'success',message:'Mobile data disconnected.'};
    case 'reboot_scheduled':return {tone:'pending',message:'Restart scheduled. Reconnect and sign in when the router returns.'};
  }
  return {tone:'warning',message:'The result is unknown. Reconnect to check the router.'};
}

export function chartPath(points,getValue,width=560,height=110){
  const list=(Array.isArray(points)?points:[]).slice(-120);if(!list.length)return '';
  const first=list[0].uptime_seconds,last=list.at(-1).uptime_seconds,span=Math.max(1,last-first);let path='',draw=false;
  for(let i=0;i<list.length;i++){
    const value=getValue(list[i]);if(typeof value!=='number'||!Number.isFinite(value)||value<0||value>100){draw=false;continue;}
    const x=Number.isFinite(list[i].uptime_seconds)?(list[i].uptime_seconds-first)/span*width:i/Math.max(1,list.length-1)*width;
    if(!Number.isFinite(x)){draw=false;continue;}
    const y=height-value/100*height;path+=`${draw?'L':'M'}${x.toFixed(1)},${y.toFixed(1)} `;draw=true;
  }
  return path.trim();
}

// Current requests hide older replies, including before HTTP acceptance. Keep
// terminal results if a slower poll still reports that same request running.
export function cellularBalanceView(operations=[],current=null,authoritative=false,observation=null){
  const lookups=operations.filter(op=>op.kind==='cellular_balance');
  let operation=lookups.at(-1)||null;
  if(current){
    const index=current.id?lookups.findIndex(op=>op.id===current.id):-1;
    const terminal=['completed','failed'].includes(current.state);
    // Local failures have no durable receipt. Keep them over the same old
    // history, but allow a newer automatic attempt or summary to replace them.
    const advanced=current.observed
      ? operation&&operation.id!==current.observed.operationID||observation?.summary&&observation.summary!==current.observed.summary
      : current.id&&current.error_code!=='cellular_balance_unknown';
    const obsolete=authoritative&&terminal&&advanced;
    if(index<0&&!obsolete||operation&&operation.id===current.id&&terminal&&current.error_code!=='cellular_balance_unknown')operation=current;
  }
  if(!operation)return {operation:null,tone:'muted',message:'No allowance lookup is available.',reply:''};
  return {operation,...operationMessage(operation),reply:operation.state==='completed'?operation.result||'':''};
}
