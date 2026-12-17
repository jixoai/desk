import {chromium} from '/tmp/pw-e2e/node_modules/playwright-core/index.mjs';
import {execFile} from 'node:child_process';import {promisify} from 'node:util';import {readFileSync} from 'node:fs';
const v=process.env.R,base='http://127.0.0.1:18695',cookie=readFileSync(v+'/cookie','utf8');
const api=async(path,body)=>{const r=await fetch(base+'/api/'+path,{method:body===undefined?'GET':'POST',headers:{cookie,'content-type':'application/json'},body:body===undefined?undefined:JSON.stringify(body)});if(!r.ok)throw Error(path+' '+r.status);return r.json()};
const [device]=(await api('devices')).devices, path='devices/'+device.id;
const browser=await chromium.launch({executablePath:process.env.HOME+'/Library/Caches/ms-playwright/chromium-1248/chrome-mac-arm64/Google Chrome for Testing.app/Contents/MacOS/Google Chrome for Testing',headless:false,args:['--disable-features=WebRtcHideLocalIpsWithMdns']});
try {
 const page=await browser.newPage();await page.goto((await api(path+'/open',{})).url);
 const live=()=>page.waitForFunction(()=>window.__desk?.state==='connected'&&window.__desk.frames>20,undefined,{timeout:45000});
 await live(); const initial=await page.evaluate(()=>({frames:window.__desk.frames,size:[document.querySelector('video').videoWidth,document.querySelector('video').videoHeight]}));
 const sr=process.env.SCREEN_RELAY_BIN,run=promisify(execFile),token=v+'/state/screen-relay/default/token',old=readFileSync(token,'utf8'),start=Date.now();
 await run(sr,['down']); await new Promise(r=>setTimeout(r,1900));
 const down=page.waitForEvent('download');await page.locator('#trace').evaluate(button=>button.click());await(await down).saveAs(v+'/stall-current.jsonl');
 const x=readFileSync(v+'/stall-current.jsonl','utf8').trim().split(/\r?\n/).map(JSON.parse);
 const peer=x.slice(1).every(s=>s.peerConnection==='connected');
 await run(sr,['up','-d','--port','18694'],{timeout:90000}).catch(e=>console.log('startupTimeout',/engine not ready after 30s/.test(e.stderr||'')));
 for(let i=0;i<100;i++){const s=JSON.parse(readFileSync(v+'/state/screen-relay/default/session.json','utf8'));if(s.state==='ready')break;if(i===99)throw Error('engine never ready');await new Promise(r=>setTimeout(r,1000))}
 const before=await page.evaluate(()=>window.__desk.frames); await live();
 await page.waitForFunction(n=>window.__desk.frames>n+20,before,{timeout:45000});
 console.log(JSON.stringify({initial,stall:{peerConnected:peer,videoStates:x.filter(s=>s.kind==='sample').map(s=>s.videoState),transportStates:x.filter(s=>s.kind==='sample').map(s=>s.transportState),stalled:x[0].summary.stalledSamples},recovery:{elapsedMs:Date.now()-start,tokenRotated:old!==readFileSync(token,'utf8'),framesAfter:await page.evaluate(()=>window.__desk.frames)}}));
} finally {await browser.close()}
