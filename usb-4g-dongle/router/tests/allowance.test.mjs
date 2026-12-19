import test from 'node:test';
import assert from 'node:assert/strict';
import {allowanceGraph,allowanceTime,allowanceReplyView} from '../web/allowance.mjs';

const sample=(day,remaining_mb,status='ok')=>({day,remaining_mb,status,package:'TEST4G'});

test('one reading produces a visible point and preserves the carrier MB value',()=>{
  const chart=allowanceGraph([sample('2026-11-17',4095)]);
  assert.equal(chart.points.length,1);
  assert.equal(chart.points[0].remaining_mb,4095);
  assert.equal(chart.points[0].x,320);
  assert.equal(chart.firstDay,'2026-11-17');
  assert.equal(chart.lastDay,'2026-11-17');
});

test('missing calendar days and unreadable responses break the line',()=>{
  const chart=allowanceGraph([
    sample('2026-11-17',4095),sample('2026-11-18',null,'failed'),
    sample('2026-11-19',3900),sample('2026-11-21',3800)
  ]);
  assert.equal(chart.points.length,3);
  assert.equal((chart.path.match(/M/g)||[]).length,3);
  assert.equal((chart.path.match(/L/g)||[]).length,0);
  assert.ok(chart.points.every(point=>point.remaining_mb>0));
});

test('a reported zero and a later renewal remain real measurements',()=>{
  const chart=allowanceGraph([sample('2026-11-17',0),sample('2026-11-18',4096)]);
  assert.deepEqual(chart.points.map(point=>point.remaining_mb),[0,4096]);
  assert.equal((chart.path.match(/L/g)||[]).length,1);
  assert.ok(chart.points[1].y<chart.points[0].y);
});

test('failed numeric rows, invalid dates and unsafe values never become graph data',()=>{
  const chart=allowanceGraph([
    sample('2026-02-30',4),sample('invalid',10),sample('2026-11-15',NaN),
    sample('2026-11-16',-1),sample('2026-11-17',12,'failed'),
    sample('2026-11-18',Number.MAX_SAFE_INTEGER+1),sample('2026-11-19','0'),
    sample('2026-11-20',null,'unplottable')
  ]);
  assert.deepEqual(chart.points,[]);
  assert.equal(chart.path,'');
});

test('daily rows sort by date and only the latest row per day is drawn',()=>{
  const chart=allowanceGraph([sample('2026-11-18',3800),sample('2026-11-17',4095),sample('2026-11-18',3750)]);
  assert.deepEqual(chart.points.map(point=>point.remaining_mb),[4095,3750]);
  assert.ok(chart.points[0].x<chart.points[1].x);
});

test('empty history has no invented zero or date',()=>{
  for(const input of [undefined,null,[]])assert.deepEqual(allowanceGraph(input),{points:[],path:'',firstDay:'',lastDay:'',maxMB:0});
});

test('timestamps use Vietnam time and do not display invalid dates',()=>{
  assert.match(allowanceTime('2026-11-17T02:00:00Z'),/17 Nov 2026.*09:00/);
  assert.equal(allowanceTime(''), 'Not checked');
  assert.equal(allowanceTime('not-a-date'),'Not checked');
});

const noOperation={operation:null,message:'No lookup',reply:'',tone:'muted'};
test('after restart an open carrier session is distinguished from loss of mobile data',()=>{
  const view=allowanceReplyView({latest_status:'failed',latest_attempt_error:'cellular_balance_busy',latest_reply:'Older balance'},noOperation);
  assert.equal(view.reply,'');
  assert.match(view.message,/carrier session/i);
  assert.match(view.message,/mobile data/i);
});
test('a helper restart restores the last carrier text with its actual observation time',()=>{
  const view=allowanceReplyView({latest_status:'ok',latest_reply:'Carrier balance',latest_reply_at:'2026-11-17T02:00:00Z'},noOperation);
  assert.equal(view.reply,'Carrier balance');assert.match(view.message,/17 Nov 2026.*09:00/);
});
test('a failed latest daily check hides the prior reply instead of presenting it as current',()=>{
  const view=allowanceReplyView({latest_status:'failed',latest_reply:'Old balance'},noOperation);
  assert.equal(view.reply,'');assert.match(view.message,/failed/i);
});
test('pending or failed manual requests take precedence over the durable reply',()=>{
  for(const state of ['queued','running','failed']){
    const operationView={operation:{state},reply:'',message:'Current request',tone:'warning'};
    assert.deepEqual(allowanceReplyView({latest_status:'ok',latest_reply:'Old balance'},operationView),operationView);
  }
});
test('unsupported quota units remain visible as carrier text without pretending to be numeric',()=>{
  const view=allowanceReplyView({latest_status:'unplottable',latest_reply:'2 GB plus bonus'},noOperation);
  assert.equal(view.reply,'2 GB plus bonus');assert.match(view.message,/not.*plotted/i);
});
