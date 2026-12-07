
import { spawn } from 'node:child_process';
import WebSocket from 'ws';
import { writeFileSync } from 'node:fs';

const VIEWER = process.argv[2];
const CHROME = '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome';
const PORT = 9345;
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const chrome = spawn(CHROME, [
  '--no-first-run', '--no-default-browser-check',
  '--remote-debugging-port=' + PORT, '--user-data-dir=/tmp/chromecdp-deskview',
  '--window-size=1400,900', '--window-position=0,0', 'about:blank',
], { stdio: 'ignore' });

let target;
for (let i = 0; i < 60; i++) {
  await sleep(300);
  try {
    const res = await fetch('http://127.0.0.1:' + PORT + '/json/new?' + encodeURIComponent(VIEWER), { method: 'PUT' });
    if (res.ok) { target = await res.json(); break; }
  } catch {}
}
if (!target) { console.log('FAILED'); chrome.kill(); process.exit(1); }
console.log('opened:', target.url.slice(0, 100));

const cdp = new WebSocket(target.webSocketDebuggerUrl);
let id = 0; const pending = new Map(); const logs = [];
const send = (method, params = {}) => new Promise((resolve) => {
  const msgId = ++id; pending.set(msgId, { resolve });
  cdp.send(JSON.stringify({ id: msgId, method, params }));
});
cdp.on('message', (raw) => {
  const m = JSON.parse(raw.toString());
  if (m.id && pending.has(m.id)) { pending.get(m.id).resolve(m.result); pending.delete(m.id); }
  if (m.method === 'Runtime.consoleAPICalled') {
    const a = (m.params.args || []).map((x) => x.value ?? x.description ?? '').join(' ');
    logs.push('[console] ' + String(a).slice(0, 140));
  }
});
await new Promise((r) => cdp.on('open', r));
await send('Runtime.enable'); await send('Page.enable');

await sleep(20000);

const probe = await send('Runtime.evaluate', {
  expression: `JSON.stringify({
    url: location.href.slice(0, 80),
    isSecureContext,
    hasVideoDecoder: 'VideoDecoder' in window,
    canvasW: document.querySelector('canvas')?.width,
    canvasH: document.querySelector('canvas')?.height,
    body: document.body.innerText.replace(/\\s+/g,' ').slice(0, 140)
  })`,
  returnByValue: true,
});
console.log('probe:', probe.result?.value);
console.log(logs.slice(0, 6).join('\n'));

const shot = await send('Page.captureScreenshot', { format: 'png' });
writeFileSync('/tmp/shots/desk-viewer.png', Buffer.from(shot.data, 'base64'));
console.log('saved /tmp/shots/desk-viewer.png');

cdp.close(); chrome.kill(); process.exit(0);
