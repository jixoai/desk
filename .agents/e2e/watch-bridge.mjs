import {execFileSync} from 'node:child_process';
import {readFileSync, appendFileSync, existsSync} from 'node:fs';
import {setTimeout as wait} from 'node:timers/promises';
const root=process.env.WORK;
const [run, parentFile, duration='360', enginePort]=process.argv.slice(2);
const parent=Number(readFileSync(root+'/'+parentFile,'utf8'));
const start=performance.now();
let samples=0, anomalies=0, lastPort, lastPid;
function listBridges(){
 return execFileSync('ps',['-ax','-o','pid=,ppid=,comm='],{encoding:'utf8'}).trim().split(String.fromCharCode(10)).flatMap(line=>{
 const [pid,ppid,...cmd]=line.trim().split(/ +/);
 if(!cmd.join(' ').endsWith('/desk-rtc')||Number(ppid)!==parent)return [];
 let address='';
 try{address=execFileSync('lsof',['-nP','-a','-p',pid,'-iTCP','-sTCP:LISTEN','-Fn'],{encoding:'utf8'}).split(String.fromCharCode(10)).find(s=>s.startsWith('n127.0.0.1:'))?.slice(1);}catch{}
 return [{pid:Number(pid),port:Number(address?.split(':').at(-1))||null}];
 });
}
function listEngineBridges(){
 if(!enginePort)return [];
 return execFileSync('ps',['-ax','-o','pid=,ppid=,comm=,args='],{encoding:'utf8'}).trim().split(String.fromCharCode(10)).flatMap(line=>{
  const fields=line.trim().split(/\s+/),pid=Number(fields[0]),ppid=Number(fields[1]),comm=fields[2]??'',args=fields.slice(3).join(' ');
  if(!pid||!(/desk-rtc/.test(comm+' '+args))||!new RegExp('(?:^|\\s)--engine-port\\s+'+enginePort+'(?:\\s|$)').test(args))return [];
  let address='';
  try{address=execFileSync('lsof',['-nP','-a','-p',String(pid),'-iTCP','-sTCP:LISTEN','-Fn'],{encoding:'utf8'}).split(String.fromCharCode(10)).find(s=>s.startsWith('n127.0.0.1:'))?.slice(1);}catch{}
  return [{pid,ppid,port:Number(address?.split(':').at(-1))||null}];
 });
}
while(performance.now()-start<Number(duration)*1000 && !existsSync(root+'/'+run+'.stop')){
 const wall=new Date().toISOString();
 const children=listBridges();
 const bridges=listEngineBridges();
 const {pid,port}=children[0]??{};
 let ok=false;
 if(port)try{const r=await fetch('http://127.0.0.1:'+port+'/healthz',{signal:AbortSignal.timeout(900)});ok=r.ok&&(await r.json()).ok===true;}catch{}
 const row={wall,parent,children,bridges,ok};
 if(!ok || children.length!==1 || enginePort && (bridges.length!==1 || bridges[0]?.pid!==pid || bridges[0]?.ppid!==parent) || lastPort && lastPort!==port || lastPid && lastPid!==pid) anomalies++;
 lastPort=port;lastPid=pid;samples++;
 appendFileSync(root+'/'+run+'.jsonl',JSON.stringify(row)+String.fromCharCode(10));
 await wait(5000);
}
console.log({samples,anomalies,seconds:Math.round((performance.now()-start)/1000)});
