import {operationMessage} from './model.mjs';

// Dates are carrier observation days in Vietnam, not billing periods.
export function allowanceGraph(history){
  const empty={points:[],path:'',firstDay:'',lastDay:'',maxMB:0},byDay=new Map();
  for(const row of Array.isArray(history)?history:[]){
    if(!row||typeof row.day!=='string'||!/^\d{4}-\d{2}-\d{2}$/.test(row.day))continue;
    const timestamp=Date.parse(`${row.day}T00:00:00Z`);
    if(!Number.isFinite(timestamp)||new Date(timestamp).toISOString().slice(0,10)!==row.day)continue;
    byDay.set(row.day,{...row,timestamp});
  }
  const rows=[...byDay.values()].sort((a,b)=>a.timestamp-b.timestamp).slice(-400);
  const valid=row=>row.status==='ok'&&Number.isSafeInteger(row.remaining_mb)&&row.remaining_mb>=0;
  const values=rows.filter(valid);if(!values.length)return empty;
  const maxMB=Math.max(1,Math.ceil(Math.max(...values.map(row=>row.remaining_mb))/1024)*1024);
  const first=rows[0].timestamp,last=rows.at(-1).timestamp,span=last-first;
  const points=[];let path='',previous=null;
  for(const row of rows){
    if(!valid(row)){previous=null;continue;}
    const x=span?16+(row.timestamp-first)/span*608:320,y=16+(1-row.remaining_mb/maxMB)*168;
    const continuous=previous!==null&&row.timestamp-previous===86400000;
    path+=`${continuous?'L':'M'}${x.toFixed(1)},${y.toFixed(1)} `;
    points.push({...row,x,y});previous=row.timestamp;
  }
  return {points,path:path.trim(),firstDay:rows[0].day,lastDay:rows.at(-1).day,maxMB};
}

export function allowanceTime(value){
  if(typeof value!=='string'||!value)return 'Not checked';
  const date=new Date(value);if(!Number.isFinite(date.getTime()))return 'Not checked';
  return new Intl.DateTimeFormat('en-GB',{timeZone:'Asia/Ho_Chi_Minh',day:'2-digit',month:'short',year:'numeric',hour:'2-digit',minute:'2-digit',hour12:false}).format(date)+' (UTC+7)';
}

export function allowanceReplyView(allowance,operationView){
  if(operationView.operation||!allowance)return operationView;
  const base={operation:null,reply:'',tone:'muted'};
  switch(allowance.latest_status){
    case 'interrupted':return {...base,tone:'warning',message:'The previous allowance lookup was interrupted. Its result is unknown. No automatic retry was made.'};
    case 'checking':return {...base,tone:'pending',message:'Checking remaining data… This can take up to 150 seconds.'};
    case 'failed':
      if(allowance.latest_attempt_error==='cellular_balance_busy')return {...base,...operationMessage({kind:'cellular_balance',state:'failed',error_code:allowance.latest_attempt_error})};
      return {...base,tone:'error',message:'The latest allowance lookup failed. Previous graph points remain historical readings.'};
    case 'clock_untrusted':return {...base,reply:allowance.latest_reply||'',tone:'warning',message:'The clock was not trustworthy for this check. No dated graph point was added.'};
    case 'unplottable':return {...base,reply:allowance.latest_reply||'',tone:'warning',message:'Carrier reply received. This allowance format is not plotted.'};
    case 'ok':return {...base,reply:allowance.latest_reply||'',tone:'success',message:`Carrier reply received · ${allowanceTime(allowance.latest_reply_at)}`};
    default:return operationView;
  }
}
