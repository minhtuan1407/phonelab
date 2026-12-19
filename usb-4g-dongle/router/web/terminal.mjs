async function loadLibraries(){
 const [{Terminal},{FitAddon}]=await Promise.all([import('./vendor/xterm.mjs'),import('./vendor/addon-fit.mjs')]);
 return {Terminal,FitAddon};
}

export function mountTerminal({root=document,getSession,origin=globalThis.location?.origin,load=loadLibraries,Socket=globalThis.WebSocket,Observe=globalThis.ResizeObserver}){
 const $=id=>root.getElementById(id),host=$('terminal-host');
 let term,fit,observer,socket,generation=0,visible=false,loading=false,ready=false,pendingOutput=0;
 const status=message=>{$('terminal-status').textContent=message;};
 function controls(){
  $('terminal-connect').disabled=loading||!!socket;
  $('terminal-disconnect').disabled=!socket;
  for(const id of ['terminal-interrupt','terminal-escape','terminal-tab'])$(id).disabled=!ready;
 }
 function disconnect(message='Disconnected'){
  generation++;loading=false;ready=false;
  const old=socket;socket=null;old?.close();controls();status(message);
 }
 function destroyRenderer(){
  observer?.disconnect();term?.dispose();term=fit=observer=null;pendingOutput=0;host.replaceChildren();
 }
 function renderOutput(data){
  const bytes=new Uint8Array(data),renderer=term;
  if(!renderer||bytes.length===0||bytes.length>4096||pendingOutput+bytes.length>262144){
   disconnect('Output is too fast. Session closed; reconnect to continue.');destroyRenderer();return;
  }
  pendingOutput+=bytes.length;
  try{renderer.write(bytes,()=>{if(term===renderer)pendingOutput=Math.max(0,pendingOutput-bytes.length);});}
  catch{disconnect('Terminal output failed. Reconnect to continue.');destroyRenderer();}
 }
 function send(data){
  if(!ready||!socket||socket.readyState!==1)return;
  for(let offset=0;offset<data.length;offset+=4096){
   if(socket.bufferedAmount>262144){disconnect('Connection too slow. Reconnect to continue.');return;}
   socket.send(data.slice(offset,offset+4096));
  }
 }
 function sendText(text){send(new TextEncoder().encode(text));}
 function resize(){
  if(!term||!visible)return;
  fit.fit();
  const cols=Math.max(20,Math.min(240,term.cols)),rows=Math.max(5,Math.min(120,term.rows));
  if(cols!==term.cols||rows!==term.rows)term.resize(cols,rows);
  if(ready&&socket?.readyState===1)socket.send(JSON.stringify({type:'resize',columns:cols,rows}));
 }
 async function connect(){
  if(!visible||loading||socket||!getSession().authenticated)return;
  const turn=++generation;loading=true;status('Opening terminal…');controls();
  try{
   const {Terminal,FitAddon}=await load();
   if(turn!==generation||!visible||!getSession().authenticated)return;
   if(!term){
    term=new Terminal({cursorBlink:true,fontSize:13,lineHeight:1.2,scrollback:1000,theme:{background:'#0d1820',foreground:'#d9e7ec',cursor:'#8ee0bc'},allowProposedApi:false});
    fit=new FitAddon();term.loadAddon(fit);term.open(host);
    term.onData(sendText);term.onBinary?.(text=>send(Uint8Array.from(text,ch=>ch.charCodeAt(0))));
    observer=new Observe(resize);observer.observe(host);
   }
   resize();
   const url=new URL('/api/terminal',origin);if(url.protocol!=='https:')throw new Error('https_required');url.protocol='wss:';
   url.searchParams.set('columns',String(term.cols));url.searchParams.set('rows',String(term.rows));
   const current=new Socket(url.href,['ufi-terminal','csrf.'+getSession().csrf]);socket=current;current.binaryType='arraybuffer';
   current.onmessage=event=>{
    if(turn!==generation)return;
    if(typeof event.data==='string'){
     let message;try{message=JSON.parse(event.data);}catch{disconnect('Invalid terminal response. Reconnect.');return;}
     if(message.type==='ready'){ready=true;status('Connected · root');controls();term.focus();}
     else if(message.type==='error')disconnect(message.code==='terminal_busy'?'Terminal is in use. Close the other session first.':'Terminal unavailable. Reconnect to try again.');
    }else renderOutput(event.data);
   };
   current.onerror=()=>{if(turn===generation)disconnect('Connection failed. Sign in again or reconnect.');};
   current.onclose=()=>{if(turn===generation){socket=null;ready=false;controls();status('Disconnected. Select Connect to start a new shell.');}};
  }catch{if(turn===generation){disconnect('Terminal could not load. Check the connection and try again.');destroyRenderer();}}
  finally{if(turn===generation){loading=false;controls();}}
 }
 $('terminal-connect').addEventListener('click',connect);
 $('terminal-disconnect').addEventListener('click',()=>disconnect());
 $('terminal-clear').addEventListener('click',()=>{term?.clear();term?.focus();});
 for(const [id,key]of [['terminal-interrupt','\x03'],['terminal-escape','\x1b'],['terminal-tab','\t']])$(id).addEventListener('click',()=>{sendText(key);term?.focus();});
 controls();status('Disconnected');
 return {
  setVisible(value){visible=value;if(!visible)disconnect();else resize();},
  reset(){disconnect('Sign in to use the terminal.');destroyRenderer();}
 };
}
