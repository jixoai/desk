#!/usr/bin/env node
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import { windowCoverage } from './runtime-window-utils.mjs';
const coverageDurationSeconds = ms => ms / 1000;

const [watchPath, baselinePath] = process.argv.slice(2);
assert.ok(watchPath && baselinePath, 'usage: node verify-runtime-soak.mjs WATCH.jsonl BASELINE.json');
const baseline = JSON.parse(readFileSync(baselinePath, 'utf8'));
const rows = readFileSync(watchPath, 'utf8').split(/\r?\n/).filter(Boolean).map(JSON.parse);
assert.ok(rows.length > 1, 'watch window needs multiple samples');
const expected = baseline.package;
const problems = [];
if (baseline.agent?.pid !== rows[0].parent) problems.push('agent pid differs from baseline');
if (!baseline.bridge?.pid || !baseline.bridge?.port) problems.push('bridge baseline is incomplete');
if (baseline.engine?.state !== 'ready' || !baseline.engine?.pid) problems.push('engine baseline was not ready');
const watchTimes = rows.map(row => Date.parse(row.wall));
const gaps = watchTimes.slice(1).map((time, index) => time - watchTimes[index]);
const windowStart = Date.parse(baseline.startedAt);
const windowEnd = watchTimes.at(-1);
const firstSampleDelay = watchTimes[0] - windowStart;
const coverage = windowCoverage(rows, baseline.startedAt);
const errorLines = {engineNotReady:[],disconnected:[]};
const healthProbeFailures = [];
const topologyFailures = [];
let legacyAgentRtcRows = 0;
for (let i = 0; i < rows.length; i++) {
  const row = rows[i];
  if (!row.health) healthProbeFailures.push({wall:row.wall});
  if (row.issue) problems.push('runtime issue at '+row.wall);
  if (row.parent !== baseline.agent.pid) problems.push('agent pid changed at '+row.wall);
  if (row.agentAlive === false || row.engineAlive === false || row.processError) problems.push('process enumeration failed at '+row.wall);
  if (Array.isArray(row.agentRtcChildren)) {
    if (row.agentRtcChildren.length !== 1 || row.agentRtcChildren[0]?.pid !== baseline.bridge.pid) {
      topologyFailures.push({wall:row.wall, agentRtcChildren:row.agentRtcChildren});
      problems.push('agent desk-rtc child count mismatch at '+row.wall);
    }
  } else {
    legacyAgentRtcRows++;
    problems.push('missing complete agent child enumeration at '+row.wall);
  }
  if (row.children.length !== 1 || row.children[0]?.pid !== baseline.bridge.pid || row.children[0]?.port !== baseline.bridge.port) {
    topologyFailures.push({wall:row.wall, children:row.children});
    problems.push('bridge count/pid/port mismatch at '+row.wall);
  }
  if (row.engine.pid !== baseline.engine.pid || row.engine.port !== baseline.engine.port || row.engine.state !== 'ready') problems.push('engine pid/port/state mismatch at '+row.wall);
  for (const log of row.logs) {
    if (log.rotated || log.missing) problems.push('log rotated or missing at '+row.wall+' '+log.path);
    if (log.engineNotReady) errorLines.engineNotReady.push({wall:row.wall,count:log.engineNotReady,path:log.path});
    if (log.disconnected) errorLines.disconnected.push({wall:row.wall,count:log.disconnected,path:log.path});
  }
}
const latest = rows.at(-1);
// Wall clock can jump (NTP/manual clock, sleep). The watcher's monotonic
// elapsedSinceFirstSampleMs is the only proof that the sample window really
// spans 24 hours, so when it is present it must agree with wall coverage.
const monotonic = rows.every(row => Number.isFinite(row.elapsedSinceFirstSampleMs));
const monotonicSpanSeconds = monotonic ? rows.at(-1).elapsedSinceFirstSampleMs / 1000 : null;
const monotonicMeetsWindow = monotonic && monotonicSpanSeconds >= coverageDurationSeconds(86400);
if (!monotonic) problems.push('missing monotonic elapsedSinceFirstSampleMs samples');
const hardwareContinuity = baseline.engine.hardware === true && rows.every(row =>
  row.engine.capabilities?.hardware_encoder === true && row.engine.capabilities?.encoder === baseline.engine.encoder &&
  row.engine.capabilities?.encoder_state === 'hardware_active');
if (!hardwareContinuity) problems.push('hardware encoding continuity not satisfied');
const result = {
  package: expected,
  baselineStartedAt: baseline.startedAt,
  watchStartedAt: rows[0].wall,
  watchEndedAt: latest.wall,
  baselineToEndSeconds: coverage.baselineSeconds,
  contiguousSamplingSeconds: coverage.sampledSeconds,
  monotonicSampledSeconds: monotonicSpanSeconds,
  sampleCount: rows.length,
  maximumSampleGapSeconds: Math.max(...gaps)/1000,
  agentPid: baseline.agent.pid,
  bridgePid: baseline.bridge.pid,
  bridgePort: baseline.bridge.port,
  enginePid: baseline.engine.pid,
  enginePort: baseline.engine.port,
  issueCount: problems.length,
  issues: problems.slice(0,50),
  healthProbeFailures,
  topologyFailureCount: topologyFailures.length,
  topologyFailures: topologyFailures.slice(0,50),
  legacyAgentRtcRowsWithoutGlobalChildEnumeration: legacyAgentRtcRows,
  hardwareEncodingContinuityPassed: hardwareContinuity,
  engineNotReadyLines: errorLines.engineNotReady,
  disconnectedLines: errorLines.disconnected,
  logRotations: rows.filter(row=>row.logs.some(log=>log.rotated||log.missing)).length,
  meets24HourWindow: coverage.meetsDuration && monotonicMeetsWindow,
  firstSampleDelaySeconds: firstSampleDelay/1000,
  sampleCoverageComplete: coverage.complete,
  passed: problems.length===0 && errorLines.engineNotReady.length===0 && errorLines.disconnected.length===0 && coverage.meetsDuration && monotonicMeetsWindow && coverage.complete,
};
console.log(JSON.stringify(result,null,2));
if(!result.passed)process.exitCode=1;
