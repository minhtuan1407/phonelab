import {allowanceTime} from './allowance.mjs';

const uplinks={cellular:'Cellular',wifi:'Wi-Fi',none:'No default route',other:'Other interface',unknown:'Unknown'};
const outcomes={pass:'Passed',fail:'Failed',skipped:'Skipped',unknown:'Unknown'};
const dayMS=86400000;
const vietnamDay=ms=>Math.floor((ms+7*3600000)/dayMS);
const timeLabel=value=>typeof value==='string'&&Date.parse(value)>0?allowanceTime(value):'Time unavailable';

export function tripView(report) {
  if(!report)return {summary:'Run a check to test the hotspot, DNS and internet.',cellular:'Not tested',uplink:'Untested',dnsLabel:'DNS lookup',rows:[]};
  const uplink=uplinks[report.uplink]||uplinks.unknown;
  const dnsLabel=({pass:'Hotspot gateway DNS',fail:'Hotspot gateway DNS',skipped:'Router DNS'})[report.hotspot?.state]||'DNS lookup';
  const rows=['hotspot','dns','https'].map(key=>{
    const p=report[key]||{};
    const time=report.clock_synced===false?'Clock unsynchronized at check':timeLabel(p.at);
    return {key,state:outcomes[p.state]||outcomes.unknown,detail:p.detail||'',time};
  });
  let summary='Check incomplete';
  if(report.uplink==='none')summary='No internet route found';
  else if(report.hotspot?.state==='fail')summary='Hotspot check failed';
  else if(report.dns?.state==='fail')summary='DNS lookup failed';
  else if(report.https?.state==='fail')summary='Internet check failed';
  else if(report.https?.state==='pass' && report.dns?.state==='pass')summary='Router reached the internet over '+(report.uplink==='cellular'?'cellular':uplink);
  let cellular='Cellular path untested';
  if(report.uplink==='cellular')cellular='Last cellular HTTPS check · '+rows[2].state+' · '+rows[2].time;
  else if(report.uplink==='wifi'||report.uplink==='other')cellular+=' · last check used '+uplink;
  return {summary,cellular,uplink,dnsLabel,rows};
}

function ageLabel(seconds) {
  if(seconds<60)return 'under a minute ago';
  const [n,unit]=seconds<3600?[Math.floor(seconds/60),'minute']:seconds<86400?[Math.floor(seconds/3600),'hour']:[Math.floor(seconds/86400),'day'];
  return n+' '+unit+(n===1?'':'s')+' ago';
}

export function balanceSummary(allowance,alert,now) {
  const p=allowance?.history?.at(-1);
  const valid=p?.status==='ok'&&Number.isSafeInteger(p.remaining_mb)&&p.remaining_mb>=0&&Number.isFinite(p.checked_at)&&p.checked_at>0;
  const ms=valid?p.checked_at*1000:NaN;
  const age=(now-ms)/1000;
  const ageKnown=Number.isFinite(age)&&age>=0;
  const today=ageKnown&&vietnamDay(ms)===vietnamDay(now);
  const amount=valid?p.remaining_mb.toLocaleString('en-GB')+' MB':'No reading yet';
  const when=valid?timeLabel(new Date(ms).toISOString())+(ageKnown?' · '+ageLabel(age):''):'';
  const status=allowance?.latest_status;
  const sameReading=!alert?.checked_at||Date.parse(alert.checked_at)===ms;
  const low=!!(valid&&today&&status==='ok'&&alert?.low&&sameReading&&p.remaining_mb<=alert.threshold_mb&&!alert.storage_error&&!allowance?.history_error);
  let note='';
  if(status==='failed'||status==='interrupted'){
    note=status==='failed'?'Latest lookup failed':'Latest lookup interrupted';
    if(allowance.latest_attempt_error==='cellular_balance_busy')note='An open carrier session blocked the latest lookup';
    if(allowance.latest_attempt_at)note+=' · '+timeLabel(allowance.latest_attempt_at);
  }
  else if(status==='clock_untrusted'||(valid&&!ageKnown))note='Reading age is unavailable until the router clock is verified.';
  else if(status==='unplottable')note='The latest reply contained no recognized balance.';
  else if(status==='checking')note='A carrier lookup is in progress.';
  else if(valid&&!today)note='Last confirmed balance is from an earlier day.';
  if(low)note='Low data · at or below your '+alert.threshold_mb.toLocaleString('en-GB')+' MB threshold';
  return {amount,when,note,low};
}

export function alertInput(value,sms,from,to,saved) {
  const threshold=Number(value);
  if(!/^\d+$/.test(String(value))||!Number.isSafeInteger(threshold)||threshold<1||threshold>1000000)throw new Error('Enter a threshold from 1 to 1,000,000 MB.');
  const config={threshold_mb:threshold,sms_enabled:sms};
  if(!sms)return config;
  if(!saved?.sms_available)throw new Error('Telnyx messaging is unavailable.');
  for(const [name,label,number] of [['from','sender',from.trim()],['to','recipient',to.trim()]]){
    if(number){
      if(!/^\+[1-9][0-9]{6,14}$/.test(number))throw new Error('Enter the '+label+' number with +, the country code and digits only.');
      config[name]=number;
    }else if(!saved[name+'_hint'])throw new Error('Enter the '+label+' phone number.');
  }
  return config;
}

const messages={
  control_busy:'Another request is running. Try again after it finishes.',
  connection_check_changed:'A newer check is available. Review its results before asking for an explanation.',
  telnyx_unavailable:'Telnyx inference is unavailable.',
  connection_explain_failed:'Telnyx could not explain this check. The local results are still available.',
  invalid_alert_threshold:'Enter a threshold from 1 to 1,000,000 MB.',
  invalid_alert_phone:'Check the sender and recipient phone numbers.',
  alert_sms_unavailable:'Telnyx messaging is unavailable.',
  allowance_history_unavailable:'The dongle could not save the warning settings.'
};
const deliveryText={
  none:'No SMS attempt',pending:'Latest SMS pending',accepted:'Last SMS accepted by Telnyx',
  failed:'Last SMS request failed',unknown:'Last SMS outcome unknown',expired:'Last SMS expired before sending'
};
const hint=(value)=>{const last=String(value||'').match(/\d{1,4}$/);return last?'Saved number ending in '+last[0]:'Include + and country code';};

export function mountTravel({get,post,refresh,expired}) {
  let status=null, online=false, otherLocked=false, elapsed=0, session=0, dirty=false;
  let connection=null, preference=null, tripError='', alertMessage='';
  const text=(id,value)=>{const n=get(id);if(n.textContent!==value)n.textContent=value;};
  function paint(){
    const report=status?.connection_check, alert=status?.allowance_alert, v=tripView(report);
    const task=status?.connection_task||connection?.kind;
    text('trip-summary',v.summary);
    text('trip-uplink',v.uplink);
    text('trip-dns-label',v.dnsLabel);
    get('trip-results').hidden=!report;
    for(const r of v.rows){
      text('trip-'+r.key+'-state',r.state);text('trip-'+r.key+'-detail',r.detail);text('trip-'+r.key+'-time',r.time);
    }
    const message=!online&&report?'Showing the last results. Reconnect to the router to run a new check.':task==='connection_check'?'Checking the connection…':task==='connection_explain'?'Waiting for Telnyx…':tripError||messages[report?.explain_error]||'';
    text('trip-status',message);
    text('trip-explanation',report?.explanation||'');
    get('trip-explanation').hidden=!report?.explanation;
    get('trip-check').disabled=!online||!!task;
    get('trip-explain').hidden=!report;
    get('trip-explain').disabled=!online||!!task||!status?.telnyx_available||!!report?.explanation;
    text('trip-explain-info',!report?'':status.telnyx_available?'Explain sends these check results to Telnyx.':'Telnyx inference is unavailable.');
    text('cell-internet',v.cellular);
    const s=status?.snapshot;
    const now=online&&s?.clock_synced&&!s.stale?Date.parse(s.observed_at)+elapsed:NaN;
    const b=balanceSummary(status?.allowance,alert,now);
    text('trip-balance',b.amount);text('trip-balance-at',b.when);
    text('trip-balance-note',!online&&b.when?'Last observed while connected.':b.note);
    get('trip-balance-note').className=b.low?'hint warning':'hint';
    if(!dirty&&!preference){
      get('alert-threshold').value=String(alert?.threshold_mb??500);
      get('alert-sms').checked=!!alert?.sms_enabled;
    }
    const sms=get('alert-sms').checked;
    const locked=!online||otherLocked||!alert||!!preference||!!alert.storage_error;
    get('alert-threshold').disabled=locked;
    get('alert-sms').disabled=locked||(!alert.sms_available&&!sms);
    get('alert-numbers').hidden=!sms;
    for(const k of ['from','to']){
      get('alert-'+k).disabled=locked||!sms;
      get('alert-'+k).placeholder=hint(alert?.[k+'_hint']);
    }
    get('alert-save').disabled=locked||!dirty;
    text('alert-sms-state',!alert?'Warning settings unavailable.':!alert.sms_available?'Telnyx messaging is unavailable. Your local threshold still applies.':deliveryText[alert.delivery]||'SMS status unavailable.');
    text('alert-feedback',alert?.storage_error?messages.allowance_history_unavailable:preference?'Saving warning settings…':alertMessage);
  }
  function update(next,connected,locked,elapsedMS=0){
    status=next;online=connected;otherLocked=locked;elapsed=elapsedMS;
    // Only a new successful readback can finish an accepted operation.
    if(online&&status){
      for(const p of [connection,preference]){
        if(!p?.id||p.before===status)continue;
        const op=status.operations?.find(o=>o.id===p.id);
        if(op?.state==='queued'||op?.state==='running')continue;
        if(p===connection){
          if(status.connection_task)continue;
          connection=null;
          if(op?.state==='failed')tripError=messages[op.error_code]||'The check could not finish.';
          else if(!op&&status.connection_check?.id!==p.id&&!(p.kind==='connection_explain'&&status.connection_check?.id===p.reportID&&(status.connection_check.explanation||status.connection_check.explain_error)))tripError='The check result is unavailable. Run a new check.';
        }else{
          if(!op&&status.busy)continue;
          preference=null;
          if(op?.state==='completed'){
            dirty=false;get('alert-from').value='';get('alert-to').value='';alertMessage='Warning settings saved.';
          }else alertMessage=messages[op?.error_code]||'The save result is unavailable. Check the saved settings before retrying.';
        }
      }
    }
    paint();
  }
  async function send(kind,action){
    const prefs=kind==='alert_settings';
    if(!online||(prefs?preference:connection))return;
    const generation=session;
    const p={kind,id:'',reportID:action.check_id,before:status};
    if(prefs){preference=p;alertMessage='';}else{connection=p;tripError='';}
    paint();
    try{
      const op=await post(action);
      if(generation!==session)return;
      p.id=op.id;p.before=status;
      await refresh();
    }catch(error){
      if(generation!==session)return;
      if(prefs)preference=null;else connection=null;
      if(error?.status===401){expired();return;}
      const message=messages[error?.message]||'Request outcome unavailable. Refresh the router status before retrying.';
      if(prefs)alertMessage=message;else tripError=message;
      paint();
    }
  }
  get('trip-check').addEventListener('click',()=>send('connection_check',{kind:'connection_check'}));
  get('trip-explain').addEventListener('click',()=>{
    const id=status?.connection_check?.id;
    if(id&&!get('trip-explain').disabled)return send('connection_explain',{kind:'connection_explain',check_id:id});
  });
  get('alert-form').addEventListener('input',()=>{dirty=true;alertMessage='';paint();});
  get('alert-form').addEventListener('submit',event=>{
    event.preventDefault();
    if(get('alert-save').disabled)return;
    try{
      const config=alertInput(get('alert-threshold').value,get('alert-sms').checked,get('alert-from').value,get('alert-to').value,status?.allowance_alert);
      return send('alert_settings',{kind:'alert_settings',alert:config});
    }catch(e){alertMessage=e.message;paint();}
  });
  function reset(){
    session++;status=null;online=false;dirty=false;connection=null;preference=null;tripError='';alertMessage='';
    get('alert-from').value='';get('alert-to').value='';paint();
    for(const k of ['hotspot','dns','https'])for(const part of ['state','detail','time'])text('trip-'+k+'-'+part,'');
  }
  return {update,reset};
}
