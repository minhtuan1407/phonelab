import test from 'node:test';
import assert from 'node:assert/strict';
import {mountTerminal} from '../web/terminal.mjs';

function fixture(loadOverride){
 const elements=new Map();const get=id=>{if(!elements.has(id))elements.set(id,{textContent:'',disabled:false,listeners:{},addEventListener(type,fn){this.listeners[type]=fn;},replaceChildren(){this.cleared=true;}});return elements.get(id);};
 class Term {static instance;constructor(){Term.instance=this;this.cols=80;this.rows=24;this.output=[];}loadAddon(){}open(){}onData(fn){this.data=fn;}onBinary(fn){this.binary=fn;}onResize(fn){this.resized=fn;}write(data){this.output.push(data);}focus(){}clear(){this.output=[];}dispose(){this.disposed=true;}resize(cols,rows){this.cols=cols;this.rows=rows;this.resized?.({cols,rows});}}
 class Fit {fit(){} }
 class Socket {static instances=[];constructor(url,protocols){this.url=url;this.protocols=protocols;this.readyState=1;this.bufferedAmount=0;this.sent=[];Socket.instances.push(this);}send(data){this.sent.push(data);}close(){this.closed=true;this.readyState=3;this.onclose?.({});}}
 class Observe {observe(){}disconnect(){}}
 let login={authenticated:true,csrf:'fixture-csrf-token'};
 const panel=mountTerminal({root:{getElementById:get},getSession:()=>login,origin:'https://192.0.2.1',Socket,Observe,load:loadOverride||(async()=>({Terminal:Term,FitAddon:Fit}))});
 panel.setVisible(true);
 return {panel,get,Term,Socket,setLogin(value){login=value;}};
}

test('terminal connects explicitly with CSRF outside URL and streams binary bytes',async()=>{
 const f=fixture();assert.equal(f.Socket.instances.length,0);await f.get('terminal-connect').listeners.click();
 const socket=f.Socket.instances[0];assert.ok(socket);assert.equal(new URL(socket.url).protocol,'wss:');assert.ok(!socket.url.includes('csrf'));assert.deepEqual(socket.protocols,['ufi-terminal','csrf.fixture-csrf-token']);
 socket.onmessage({data:JSON.stringify({type:'ready'})});f.Term.instance.data('pwd\r');assert.deepEqual([...socket.sent.at(-1)],[112,119,100,13]);
 socket.onmessage({data:Uint8Array.from([0xe2,0x9c,0x93]).buffer});assert.deepEqual([...f.Term.instance.output.at(-1)],[0xe2,0x9c,0x93]);
});

test('leaving the tab closes its shell and signing out clears its scrollback',async()=>{
 const f=fixture();await f.get('terminal-connect').listeners.click();const socket=f.Socket.instances[0];f.panel.setVisible(false);assert.equal(socket.closed,true);
 f.panel.reset();assert.equal(f.Term.instance.disposed,true);assert.equal(f.get('terminal-host').cleared,true);
});

test('navigation during lazy loading cannot create an abandoned session',async()=>{
 let resolve;const load=new Promise(r=>resolve=r);const f=fixture(()=>load);const opening=f.get('terminal-connect').listeners.click();f.panel.setVisible(false);resolve({});await opening;assert.equal(f.Socket.instances.length,0);
});

test('unauthenticated users cannot open a terminal and failed connections stay recoverable',async()=>{
 const f=fixture();f.setLogin({authenticated:false,csrf:''});await f.get('terminal-connect').listeners.click();assert.equal(f.Socket.instances.length,0);
 f.setLogin({authenticated:true,csrf:'fixture'});await f.get('terminal-connect').listeners.click();const socket=f.Socket.instances[0];socket.onmessage({data:JSON.stringify({type:'error',code:'terminal_busy'})});assert.equal(socket.closed,true);assert.equal(f.get('terminal-connect').disabled,false);assert.match(f.get('terminal-status').textContent,/in use/i);
});

test('terminal bounds pasted input and closes slow connections',async()=>{
 const f=fixture();await f.get('terminal-connect').listeners.click();const socket=f.Socket.instances[0];socket.onmessage({data:JSON.stringify({type:'ready'})});f.Term.instance.data('x'.repeat(9000));assert.deepEqual(socket.sent.map(d=>d.byteLength),[4096,4096,808]);socket.bufferedAmount=300000;f.Term.instance.data('x');assert.equal(socket.closed,true);
});

test('failed renderer initialization is disposed and a retry initializes a working terminal',async()=>{
 let f,opens=0;
 f=fixture(async()=>({Terminal:class extends f.Term{open(){if(++opens===1)throw new Error('renderer unavailable');}},FitAddon:class{fit(){}}}));
 await f.get('terminal-connect').listeners.click();const failed=f.Term.instance;
 assert.equal(failed.disposed,true);assert.equal(f.Socket.instances.length,0);
 await f.get('terminal-connect').listeners.click();assert.equal(opens,2);assert.equal(typeof f.Term.instance.data,'function');assert.equal(f.Socket.instances.length,1);
});

test('slow rendering has a bounded pending queue and closes its shell on overflow',async()=>{
 const f=fixture();f.Term.prototype.write=function(data,callback){this.output.push(data);};
 await f.get('terminal-connect').listeners.click();const socket=f.Socket.instances[0];socket.onmessage({data:JSON.stringify({type:'ready'})});
 for(let i=0;i<65;i++)socket.onmessage({data:new Uint8Array(4096).buffer});
 assert.equal(socket.closed,true);assert.equal(f.Term.instance.disposed,true);assert.equal(f.get('terminal-connect').disabled,false);assert.match(f.get('terminal-status').textContent,/output/i);
});

test('completed rendering releases its pending byte budget',async()=>{
 const f=fixture(),callbacks=[];f.Term.prototype.write=function(data,callback){this.output.push(data);callbacks.push(callback);};
 await f.get('terminal-connect').listeners.click();const socket=f.Socket.instances[0];socket.onmessage({data:JSON.stringify({type:'ready'})});
 for(let batch=0;batch<3;batch++){for(let i=0;i<64;i++)socket.onmessage({data:new Uint8Array(4096).buffer});for(const callback of callbacks.splice(0))callback();}
 assert.notEqual(socket.closed,true);
});

test('a renderer exception closes the session and leaves Connect usable',async()=>{
 const f=fixture();f.Term.prototype.write=()=>{throw new Error('renderer overflow');};await f.get('terminal-connect').listeners.click();const socket=f.Socket.instances[0];socket.onmessage({data:JSON.stringify({type:'ready'})});
 assert.doesNotThrow(()=>socket.onmessage({data:new Uint8Array([1]).buffer}));assert.equal(socket.closed,true);assert.equal(f.Term.instance.disposed,true);assert.equal(f.get('terminal-connect').disabled,false);
});
