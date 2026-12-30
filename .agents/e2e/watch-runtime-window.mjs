#!/usr/bin/env node
import assert from 'node:assert/strict';
import * as fs from 'node:fs';
const {appendFileSync, existsSync, readFileSync, statSync} = fs;
import {execFileSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {setTimeout as delay} from 'node:timers/promises';
import { readLogDelta } from './runtime-window-utils.mjs';

const root=process.env.WORK;
const [run,parentFile,duration='86400',enginePortArg,sessionFile,agentLog,engineLog,baselineName='soak-baseline.json']=process.argv.slice(2);
assert.ok(root&&engineLog,'usage: WORK=... node watch-runtime-window.mjs RUN AGENT_PID_FILE DURATION ENGINE_PORT SESSION_JSON AGENT_LOG ENGINE_LOG');
const enginePort=Number(enginePortArg);
const parent=Number(readFileSync(root+'/'+parentFile,'utf8').trim());
const watchPath=root+'/'+run+'.jsonl';
if(existsSync(root+'/'+run+'.stop'))throw new Error('refusing to start because a stop marker already exists for '+run);
const baseline=JSON.parse(readFileSync(root+'/'+baselineName,'utf8'));
const started=performance.now();
let firstSampleAt=null;
let firstWall=null;
const durationMs=Number(duration)*1000;
assert.ok(Number.isFinite(durationMs)&&durationMs>0,'duration must be positive');
assert.ok(!existsSync(watchPath),'refusing to append a new window to an existing trace');
let lastBridgePid=null,lastBridgePort=null,lastEnginePid=null,lastTokenHash=null;
const logState=new Map();
for(const entry of [baseline.agent,baseline.engine]){
 const path=entry?.agentLog??entry?.log??entry?.path;
 if(!path)continue;
 try{logState.set(path,{ino:statSync(path).ino,offset:entry.agentLogByteOffset??entry.logByteOffset??entry.byteOffset??0,carry:''});}catch{}
}
function commandOutput(command,args){return execFileSync(command,args,{encoding:'utf8',timeout:3000,stdio:['ignore','pipe','pipe']}).trim();}
function processRows(){
 return commandOutput('ps',['-ax','-o','pid=,ppid=,comm=,args=']).split(String.fromCharCode(10)).flatMap(line=>{
  const fields=line.trim().split(/\s+/),pid=Number(fields[0]),ppid=Number(fields[1]),comm=fields[2]??'',args=fields.slice(3).join(' ');
  if(!pid)return [];
  return [{pid,ppid,comm,args}];
 });
}
function listenerPort(pid){
 try{const line=commandOutput('lsof',['-nP','-a','-p',String(pid),'-iTCP','-sTCP:LISTEN']).split(String.fromCharCode(10)).slice(1).find(x=>x.includes('TCP'));return Number(line?.match(/:(\d+)\s+\(LISTEN\)/)?.[1])||null;}catch{return null;}
}
function readLog(path){
 const {row,next}=readLogDelta(path,logState.get(path),fs);
 if(next)logState.set(path,next);
 return row;
}

while(!existsSync(root+'/'+run+'.stop')){
 const wall=new Date().toISOString();
 const sampleAt=performance.now();
 if(firstSampleAt===null)firstSampleAt=sampleAt;
 if(firstWall===null)firstWall=Date.parse(wall);
 let processes=[],processError=null;
 try{processes=processRows();}catch(error){processError=error.message;}
 const engineBridges=processes.filter(p=>/desk-rtc/.test(p.comm+' '+p.args)&&new RegExp('(?:^|\\s)--engine-port\\s+'+enginePort+'(?:\\s|$)').test(p.args)).map(p=>({pid:p.pid,ppid:p.ppid,port:listenerPort(p.pid)}));
 const agentRtcChildren=processes.filter(p=>p.ppid===parent&&/desk-rtc/.test(p.comm+' '+p.args)).map(p=>({pid:p.pid,port:listenerPort(p.pid)}));
 const children=engineBridges.filter(p=>p.ppid===parent).map(p=>({pid:p.pid,port:p.port}));
 let session=null,sessionError=null;
 try{session=JSON.parse(readFileSync(sessionFile,'utf8'));}catch(error){sessionError=error.message;}
 let tokenHash=null;
 try{tokenHash=createHash('sha256').update(readFileSync(session.tokenFile??baseline.engine?.tokenFile)).digest('hex');}catch{}
 const enginePid=session?.components?.engine?.pid??null;
 let health=false;
 const bridge=children[0];
 if(bridge?.port)try{const response=await fetch('http://127.0.0.1:'+bridge.port+'/healthz',{signal:AbortSignal.timeout(900)});health=response.ok&&(await response.json()).ok===true;}catch{}
 const logs=[readLog(agentLog),readLog(engineLog)];
 let capabilities=null;
 try{
  const token=readFileSync(session?.tokenFile??baseline.engine?.tokenFile,'utf8').trim();
  const response=await fetch('http://127.0.0.1:'+enginePort+'/capabilities',{headers:{Authorization:'Bearer '+token},signal:AbortSignal.timeout(1500)});
  if(response.ok){const c=await response.json();capabilities={width:c.width,height:c.height,fps:c.fps,encoder:c.encoder,hardware_encoder:c.hardware_encoder,encoder_state:c.encoder_state};}
 }catch{}
 const agentAlive=processes.some(p=>p.pid===parent);
 const engineAlive=processes.some(p=>p.pid===enginePid);
 const row={wall,parent,agentAlive,engineAlive,processError,elapsedSinceFirstSampleMs:sampleAt-firstSampleAt,agentRtcChildren,children,engineBridges,engine:{pid:enginePid,state:session?.state??null,port:session?.port??null,tokenSha256:tokenHash,sessionError,capabilities},health,logs,
  changes:{bridgePid:lastBridgePid!==null&&bridge?.pid!==lastBridgePid,bridgePort:lastBridgePort!==null&&bridge?.port!==lastBridgePort,
   enginePid:lastEnginePid!==null&&enginePid!==lastEnginePid,token:lastTokenHash!==null&&tokenHash!==lastTokenHash}};
 row.issue=!agentAlive||!engineAlive||!capabilities||!health||agentRtcChildren.length!==1||agentRtcChildren[0]?.pid!==bridge?.pid||children.length!==1||engineBridges.length!==1||engineBridges[0]?.pid!==bridge?.pid||engineBridges[0]?.ppid!==parent;
 appendFileSync(watchPath,JSON.stringify(row)+String.fromCharCode(10));
 lastBridgePid=bridge?.pid??null;lastBridgePort=bridge?.port??null;lastEnginePid=enginePid;lastTokenHash=tokenHash;
 if(sampleAt-firstSampleAt>=durationMs&&Date.parse(wall)-firstWall>=durationMs)break;
 await delay(5000);
}
console.log(JSON.stringify({run,seconds:(performance.now()-started)/1000,output:watchPath}));
