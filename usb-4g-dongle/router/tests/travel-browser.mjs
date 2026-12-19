import assert from 'node:assert/strict';

// Runs on the signed-in owner's dashboard. A fresh check sends a small public
// DNS/HTTPS probe. The warning form is only edited locally and then reloaded.
export async function checkTravelDashboard({evaluate,wait,send,screenshot,login,explain=false}) {
  const current="fetch('/api/status').then(r=>r.json())";
  const oldId=await evaluate(current+".then(s=>s.connection_check?.id||'')");
  await evaluate("document.querySelector('[data-page=overview]').click()");
  await wait("!document.getElementById('trip-check').disabled");
  await evaluate("document.getElementById('trip-check').click()");
  await wait("!document.getElementById('trip-results').hidden && !document.getElementById('trip-check').disabled",45000);
  const report=await evaluate(current+".then(s=>s.connection_check)");
  assert.ok(report?.id&&report.id!==oldId,'a new local report is required');
  const dnsLabel=({pass:'Hotspot gateway DNS',fail:'Hotspot gateway DNS',skipped:'Router DNS'})[report.hotspot.state]||'DNS lookup';
  assert.equal(await evaluate("document.getElementById('trip-dns-label').textContent"),dnsLabel);
  assert.match(await evaluate("document.getElementById('trip-dns-scope').textContent"),/phone.*private DNS/);
  if(report.hotspot.state!=='fail'&&report.dns.state==='pass'&&report.https.state==='pass')assert.match(await evaluate("document.getElementById('trip-summary').textContent"),/^Router reached the internet/);
  for(const key of ['hotspot','dns','https']){
    const row=await evaluate("['state','detail','time'].map(field=>document.getElementById('trip-"+key+"-'+field).textContent)");
    assert.equal(row[0].toLowerCase(),({pass:'passed',fail:'failed',skipped:'skipped',unknown:'unknown'})[report[key].state]);
    assert.equal(row[1],report[key].detail||'');
    assert.match(row[2],report.clock_synced===false?/unsynchronized/i:/UTC\+7/);
  }
  assert.equal(await evaluate('document.documentElement.scrollWidth<=innerWidth'),true,'mobile report overflows');
  if(explain){
    await wait("!document.getElementById('trip-explain').disabled");
    await evaluate("document.getElementById('trip-explain').click()");
    await wait("!document.getElementById('trip-explanation').hidden && !!document.getElementById('trip-explanation').textContent",60000);
  }
  await screenshot('travel-report-mobile.png');
  await send('Network.emulateNetworkConditions',{offline:true,latency:0,downloadThroughput:-1,uploadThroughput:-1});
  try{
    await wait("document.getElementById('trip-check').disabled && document.getElementById('trip-status').textContent.includes('last results')",18000);
    assert.equal(await evaluate("document.getElementById('trip-https-detail').textContent"),report.https.detail||'');
  }finally{
    await send('Network.emulateNetworkConditions',{offline:false,latency:0,downloadThroughput:-1,uploadThroughput:-1});
  }
  await wait("!document.getElementById('trip-check').disabled");
  await evaluate("document.querySelector('[data-page=allowance]').click()");
  const saved=await evaluate(current+".then(s=>({threshold:s.allowance_alert.threshold_mb,enabled:s.allowance_alert.sms_enabled}))");
  assert.ok(Number.isInteger(saved.threshold));
  assert.deepEqual(await evaluate("[Number(document.getElementById('alert-threshold').value),document.getElementById('alert-sms').checked]"),[saved.threshold,saved.enabled]);
  assert.deepEqual(await evaluate("['from','to'].map(k=>document.getElementById('alert-'+k).value)"),['','']);
  assert.equal(await evaluate('document.documentElement.scrollWidth<=innerWidth'),true,'mobile warnings form overflows');
  await screenshot('travel-allowance-mobile.png');
  const draft=saved.threshold===500?501:500;
  await evaluate("(()=>{const el=document.getElementById('alert-threshold');el.value="+draft+";el.dispatchEvent(new Event('input',{bubbles:true}));})()");
  await wait("!document.getElementById('alert-save').disabled");
  await send('Page.reload',{ignoreCache:true});
  await wait("!!document.getElementById('login-form')");await login();
  await wait("document.getElementById('alert-threshold').value==="+JSON.stringify(String(saved.threshold))+" && document.getElementById('alert-save').disabled");
  assert.equal(await evaluate(current+".then(s=>s.allowance_alert.sms_enabled)"),saved.enabled);
  return {on_demand_connection_check:true,dated_probe_rows:3,retained_offline_results:true,alert_form_no_write:true,telnyx_explanation:explain};
}
