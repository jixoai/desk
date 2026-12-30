#!/usr/bin/env node
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import { windowCoverage } from './runtime-window-utils.mjs';

const [watchPath, baselinePath, viewerSummaryPath, viewerTracePath] = process.argv.slice(2);
assert.ok(watchPath && baselinePath && viewerSummaryPath && viewerTracePath,
  'usage: node audit-acceptance-criteria.mjs WATCH.jsonl BASELINE.json VIEWER.json VIEWER_TRACE.jsonl');

const baseline = JSON.parse(readFileSync(baselinePath, 'utf8'));
const rows = readFileSync(watchPath, 'utf8').split(/\r?\n/).filter(Boolean).map(JSON.parse);
const viewer = JSON.parse(readFileSync(viewerSummaryPath, 'utf8'));
const trace = readFileSync(viewerTracePath, 'utf8').split(/\r?\n/).filter(Boolean).map(JSON.parse);
assert.ok(rows.length > 1, 'runtime window needs multiple samples');

const times = rows.map(row => Date.parse(row.wall));
const gaps = times.slice(1).map((time, index) => time - times[index]);
const baselineStart = Date.parse(baseline.startedAt);
const firstSample = times[0];
const end = times.at(-1);
const baselineToEndSeconds = (end - baselineStart) / 1000;
const coverage = windowCoverage(rows, baseline.startedAt);
const sampledTopologySeconds = (end - firstSample) / 1000;
const maxGapSeconds = Math.max(...gaps) / 1000;
const healthFailures = rows.filter(row => !row.health).map(row => row.wall);
const topologyFailures = rows.filter(row => row.parent !== baseline.agent?.pid ||
  row.agentAlive === false || row.engineAlive === false || row.processError ||
  !Array.isArray(row.agentRtcChildren) || row.agentRtcChildren.length !== 1 || row.agentRtcChildren[0]?.pid !== baseline.bridge?.pid ||
  row.children.length !== 1 || row.children[0]?.pid !== baseline.bridge?.pid ||
  row.children[0]?.port !== baseline.bridge?.port || row.engineBridges.length !== 1 ||
  row.engineBridges[0]?.pid !== baseline.bridge?.pid || row.engineBridges[0]?.ppid !== baseline.agent?.pid ||
  row.engine.pid !== baseline.engine?.pid || row.engine.port !== baseline.engine?.port ||
  row.engine.state !== 'ready').map(row => row.wall);
const logRows = rows.flatMap(row => row.logs.map(log => ({wall:row.wall, ...log})));
const rotations = logRows.filter(log => log.rotated || log.missing);
const expectedLogPaths = [baseline.agent?.path, baseline.engine?.path].filter(Boolean);
const observedLogPaths = new Set(logRows.map(log => log.path));
const logBaselineComplete = expectedLogPaths.length === 2 && expectedLogPaths.every(path =>
  observedLogPaths.has(path) && logRows.filter(log => log.path === path).every(log => !log.missing && !log.rotated));
const engineNotReadyLines = logRows.filter(log => log.engineNotReady > 0)
  .map(log => ({wall:log.wall, path:log.path, count:log.engineNotReady}));
const disconnectedLines = logRows.filter(log => log.disconnected > 0)
  .map(log => ({wall:log.wall, path:log.path, count:log.disconnected}));
const coverageComplete = coverage.complete;
const monotonicRows = rows.every(row => Number.isFinite(row.elapsedSinceFirstSampleMs));
const monotonicSpanSeconds = monotonicRows ? rows.at(-1).elapsedSinceFirstSampleMs / 1000 : null;
const monotonicWindowPasses = monotonicRows && monotonicSpanSeconds >= 86400;

const traceSamples = trace.filter(row => row.kind === 'sample');
const tracePairs = [...new Set(traceSamples.filter(row => row.local && row.remote).map(row => `${row.local}->${row.remote}`))];
const browserEvidenceMatchesPackage = /^[a-f0-9]{64}$/i.test(baseline.package?.sha256 ?? '') && viewer.packageSha256 === baseline.package.sha256;
const browserInterruptions = trace.filter(row => row.kind === 'event' && row.event === 'connection_lost').length;
// Derive missing top-level summary fields from the trace so summaries written by
// desk-public-rtc/desk-webdriver-rtc (traceSummary/connectedSamples) work too.
const summarySamples = viewer.samples ?? viewer.traceSummary?.sampleCount;
const summaryLive = viewer.liveSamples ?? traceSamples.filter(sample => sample.transportState === 'rtc-live').length;
const summaryConnected = viewer.connectedSamples ?? traceSamples.filter(sample => sample.peerConnection === 'connected').length;
const viewerSummary = { ...viewer, samples: summarySamples, liveSamples: summaryLive, connectedSamples: summaryConnected };
const browserTracePasses = browserEvidenceMatchesPackage && viewerSamplesMatch(traceSamples, viewerSummary) &&
  browserInterruptions === 0 && tracePairs.length > 0 && viewerSummary.liveSamples === viewerSummary.samples && viewerSummary.connectedSamples === viewerSummary.samples &&
  traceSamples.every(sample => sample.videoState !== 'stalled' && sample.stale !== true);
function viewerSamplesMatch(samples, summary) {
  return samples.length >= 2 && samples.length === summary.samples &&
    samples.every(sample => sample.transportState === 'rtc-live' && sample.peerConnection === 'connected') &&
    samples.every((sample, index) => sample.width > 0 && sample.height > 0 &&
      Number.isFinite(sample.framesDecoded) && sample.framesDecoded > 0 &&
      (index === 0 || (sample.framesDecoded >= samples[index - 1].framesDecoded && sample.peerAttempt === samples[0].peerAttempt))) &&
    samples.at(-1).framesDecoded > samples[0].framesDecoded;
}

const criteria = [
  {
    id: 1,
    statement: 'one agent has exactly one desk-rtc child and the bridge PID/port stay fixed',
    passed: topologyFailures.length === 0 && healthFailures.length === 0 && coverageComplete && coverage.meetsDuration && monotonicWindowPasses,
    evidence: {
      agentPid: baseline.agent?.pid,
      bridgePid: baseline.bridge?.pid,
      bridgePort: baseline.bridge?.port,
      baselineToEndSeconds,
      sampledTopologySeconds,
      monotonicSampledSeconds: monotonicSpanSeconds,
      firstSampleDelaySeconds: +((firstSample - baselineStart) / 1000).toFixed(3),
      sampleCount: rows.length,
      maximumSampleGapSeconds: +maxGapSeconds.toFixed(3),
      topologyFailureSamples: topologyFailures.length,
      healthProbeFailureSamples: healthFailures,
    },
  },
  {
    id: 2,
    statement: 'viewer trace contains rtc-live, peerConnection connected, and non-empty pairs',
    passed: browserTracePasses,
    evidence: {
      packageSha256Matches: browserEvidenceMatchesPackage,
      samples: traceSamples.length,
      liveSamples: traceSamples.filter(sample => sample.transportState === 'rtc-live').length,
      connectedSamples: traceSamples.filter(sample => sample.peerConnection === 'connected').length,
      browserInterruptions,
      pairs: tracePairs,
      resolutions: viewer.resolution,
    },
  },
  {
    id: 3,
    statement: 'zero engine not ready and zero 已失联 log lines for the full 24-hour window',
    passed: coverageComplete && coverage.meetsDuration && monotonicWindowPasses && logBaselineComplete && rotations.length === 0 &&
      engineNotReadyLines.length === 0 && disconnectedLines.length === 0,
    evidence: {
      baselineToEndSeconds: Math.round(baselineToEndSeconds),
      monotonicSampledSeconds: monotonicSpanSeconds,
      logBaselineComplete,
      baselineLogByteOffsets: {agent:baseline.agent?.byteOffset ?? null, engine:baseline.engine?.byteOffset ?? null},
      logFileRotations: rotations.length,
      engineNotReadyLines,
      disconnectedLines,
      processSampleCoverageComplete: coverageComplete,
    },
  },
];

const result = {
  package: baseline.package,
  baselineStartedAt: baseline.startedAt,
  firstSampleAt: rows[0].wall,
  observationEndedAt: rows.at(-1).wall,
  strictHealthProbeFailures: healthFailures,
  criteria,
  passed: criteria.every(criterion => criterion.passed),
};
console.log(JSON.stringify(result, null, 2));
if(!result.passed)process.exitCode=1;
