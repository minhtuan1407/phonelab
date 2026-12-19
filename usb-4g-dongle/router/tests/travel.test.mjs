import test from 'node:test';
import assert from 'node:assert/strict';
import { tripView, balanceSummary, alertInput, mountTravel } from '../web/travel.mjs';

const stamp='2026-11-18T06:51:54Z', now=Date.parse(stamp);
const pass={state:'pass',at:stamp,detail:'Reached test endpoint'};
const report={id:'abc',uplink:'cellular',hotspot:pass,dns:pass,https:pass};
const point={status:'ok',day:'2026-11-18',remaining_mb:0,checked_at:now/1000};
const a={latest_status:'ok',latest_attempt_at:stamp,history:[point]};
const alert={threshold_mb:500,low:true,sms_available:true,sms_enabled:false,delivery:'none'};

test('report gives each test a time and qualifies which path was checked',()=>{
  const v=tripView(report);
  assert.match(v.summary,/internet.*cellular/i);
  assert.match(v.cellular,/passed.*13:51/i);
  assert.match(v.rows[2].time,/18 Nov 2026/);
  assert.match(tripView({...report,uplink:'wifi'}).cellular,/Wi-Fi/);
  assert.doesNotMatch(tripView({...report,uplink:'wifi'}).cellular,/passed|verified/i);
  assert.match(tripView({...report,dns:{state:'fail',at:stamp},https:pass}).summary,/DNS.*failed/i);
  assert.match(tripView(null).summary,/check/i);
});

test('zero is a valid balance and a later failed lookup never makes it a current warning',()=>{
  assert.deepEqual(balanceSummary(a,alert,now).low,true);
  assert.equal(balanceSummary(a,alert,now).amount,'0 MB');
  const previous=balanceSummary({...a,latest_status:'failed',latest_attempt_at:'2026-11-19T07:11:12Z'},alert,now+86400000);
  assert.equal(previous.low,false);assert.match(previous.note,/failed.*14:11/);
  assert.match(previous.when,/18 Nov 2026/);assert.match(previous.when,/1 day/);
  assert.equal(balanceSummary(a,alert,now+86400000).low,false);
  assert.equal(balanceSummary(a,alert,NaN).low,false);
  assert.equal(balanceSummary({...a,latest_status:'clock_untrusted'},alert,now).low,false);
  assert.equal(balanceSummary({history:[]},alert,now).amount,'No reading yet');
});
test('overview identifies the carrier session that blocked an allowance lookup',()=>{
  const previous=balanceSummary({...a,latest_status:'failed',latest_attempt_error:'cellular_balance_busy',latest_attempt_at:'2026-11-19T07:11:12Z'},alert,now+86400000);
  assert.equal(previous.amount,'0 MB');
  assert.equal(previous.low,false);
  assert.match(previous.note,/carrier session/i);
  assert.match(previous.note,/19 Nov 2026/);
});

test('SMS form validates international numbers and retains masked saved numbers with blank edits',()=>{
  const saved={...alert,from_hint:'•••0140',to_hint:'•••0141'};
  assert.deepEqual(alertInput('500',true,'','',saved),{threshold_mb:500,sms_enabled:true});
  assert.deepEqual(alertInput('500',false,'ignore','ignore',saved),{threshold_mb:500,sms_enabled:false});
  assert.throws(()=>alertInput('1.4',false,'','',saved),/threshold/i);
  assert.throws(()=>alertInput('0',false,'','',saved),/threshold/i);
  assert.throws(()=>alertInput('1000001',false,'','',saved),/threshold/i);
  assert.throws(()=>alertInput('500',true,'555','',saved),/number/i);
  assert.throws(()=>alertInput('500',true,'','',alert),/sender/i);
});

function fixture() {
  const elements=new Map();
  const el=id=>{
    if(!elements.has(id))elements.set(id,{id,hidden:false,value:'',checked:false,disabled:false,textContent:'',events:{},addEventListener(k,fn){this.events[k]=fn;}});
    return elements.get(id);
  };
  const posts=[];
  const panel=mountTravel({get:el,post:async body=>{posts.push(body);return {id:'new'};}, refresh:async()=>{}, expired:()=>{}});
  const raw={snapshot:{clock_synced:true,observed_at:stamp},connection_task:'',connection_check:report,telnyx_available:true,allowance:a,allowance_alert:alert,operations:[]};
  const show=(data=raw,online=true)=>panel.update(data,online,false);
  return {el,posts,panel,raw,show};
}

test('rendering never calls Telnyx, explanations are tied to the report and retained during loss of access',async()=>{
  const f=fixture();
  f.show();f.show();assert.equal(f.posts.length,0);
  await f.el('trip-explain').events.click();
  assert.deepEqual(f.posts,[{kind:'connection_explain',check_id:'abc'}]);
  f.show({...f.raw,connection_check:{...report,explanation:'<b>Local result</b>'},operations:[{id:'new',state:'completed'}]});
  assert.equal(f.el('trip-explanation').textContent,'<b>Local result</b>');
  f.show({...f.raw,connection_check:{...report,explanation:'<b>Local result</b>'}},false);
  assert.equal(f.el('trip-check').disabled,true);
  assert.match(f.el('trip-status').textContent,/last|saved|offline/i);
  assert.equal(f.el('trip-explanation').textContent,'<b>Local result</b>');
  f.panel.reset();assert.equal(f.el('trip-explanation').textContent,'');
});

test('alert forms keep drafts over polling, show failures, and clear raw numbers on success or logout',async()=>{
  const f=fixture();f.show();
  f.el('alert-threshold').value='350';f.el('alert-sms').checked=true;
  f.el('alert-from').value='+12025550140';f.el('alert-to').value='+12025550141';
  f.el('alert-form').events.input();f.show();
  assert.equal(f.el('alert-threshold').value,'350');
  await f.el('alert-form').events.submit({preventDefault(){}});
  assert.deepEqual(f.posts[0],{kind:'alert_settings',alert:{threshold_mb:350,sms_enabled:true,from:'+12025550140',to:'+12025550141'}});
  f.show({...f.raw,operations:[{id:'new',state:'failed',error_code:'invalid_alert_phone'}]});
  assert.match(f.el('alert-feedback').textContent,/number/i);assert.equal(f.el('alert-from').value,'+12025550140');
  await f.el('alert-form').events.submit({preventDefault(){}});
  f.show({...f.raw,operations:[{id:'new',state:'completed'}],allowance_alert:{...alert,threshold_mb:350,sms_enabled:true,from_hint:'•••0140',to_hint:'•••0141'}});
  assert.equal(f.el('alert-from').value,'');assert.equal(f.el('alert-to').value,'');
  assert.match(f.el('alert-feedback').textContent,/saved/i);
  f.el('alert-to').value='x';f.panel.reset();assert.equal(f.el('alert-to').value,'');
});

test('observations from a check with an unsynchronized clock never get an authoritative wall time',()=>{
  const v=tripView({...report,clock_synced:false});
  for(const row of v.rows){assert.match(row.time,/unsynchronized/i);assert.equal(row.state,'Passed');}
  assert.match(v.cellular,/unsynchronized/i);assert.doesNotMatch(v.cellular,/13:51|Nov/);
});

test('a low flag which refers to another observation cannot relabel this reading',()=>{
  assert.equal(balanceSummary(a,{...alert,checked_at:'2026-11-18T01:01:00Z'},now).low,false);
  assert.equal(balanceSummary({...a,history:[{...point,remaining_mb:1000}]},alert,now).low,false);
});

test('the check names the router and the DNS service actually observed',()=>{
  const f=fixture();
  for(const [state,label] of [['pass','Hotspot gateway DNS'],['fail','Hotspot gateway DNS'],['skipped','Router DNS'],['unknown','DNS lookup']]){
    f.show({...f.raw,connection_check:{...report,hotspot:{...pass,state}}});
    assert.equal(f.el('trip-dns-label').textContent,label);
  }
  f.show();assert.match(f.el('trip-summary').textContent,/^Router reached the internet over cellular/i);
});
