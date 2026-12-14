import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import net from 'node:net';
import { setTimeout as delay } from 'node:timers/promises';

const [binary, expectedVersion] = process.argv.slice(2);
assert.ok(binary, 'usage: node test-rtc-package.mjs <desk-rtc-binary> <version>');
assert.ok(expectedVersion, 'expected package version is required');

const portServer = net.createServer();
portServer.listen(0, '127.0.0.1');
await new Promise((resolve, reject) => {
  portServer.once('listening', resolve);
  portServer.once('error', reject);
});
const port = portServer.address().port;
await new Promise((resolve, reject) => portServer.close((error) => error ? reject(error) : resolve()));

const child = spawn(binary, ['--engine-port', '1', '--listen', `127.0.0.1:${port}`], {
  stdio: ['pipe', 'ignore', 'pipe'],
});
let stderr = '';
child.stderr.setEncoding('utf8');
child.stderr.on('data', (chunk) => { stderr += chunk; });
let spawnError;
child.once('error', (error) => { spawnError = error; });
const exited = new Promise((resolve) => child.once('exit', resolve));

try {
  const deadline = Date.now() + 8000;
  let versionInfo;
  while (Date.now() < deadline) {
    if (spawnError) throw spawnError;
    if (child.exitCode !== null) throw new Error(`desk-rtc exited early (${child.exitCode}): ${stderr}`);
    try {
      const response = await fetch(`http://127.0.0.1:${port}/version`, { signal: AbortSignal.timeout(500) });
      if (response.ok) {
        versionInfo = await response.json();
        break;
      }
    } catch { /* server is not ready yet */ }
    await delay(100);
  }
  assert.ok(versionInfo, `desk-rtc did not start: ${stderr}`);
  assert.equal(versionInfo.version, expectedVersion);
  assert.notEqual(versionInfo.commit, 'unknown');
  console.log(`desk-rtc ${versionInfo.version} (${versionInfo.commit}): package startup ok`);
} finally {
  child.stdin.end();
  const exitTimeout = delay(2000).then(() => 'timeout');
  if (await Promise.race([exited, exitTimeout]) === 'timeout') child.kill();
}
