#!/usr/bin/env node
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';

const [watchPath, ...logPaths] = process.argv.slice(2);
assert.ok(watchPath, 'usage: node .agents/e2e/summarize-soak.mjs WATCH.jsonl AGENT.log [ENGINE.log...]');
const readLines = path => readFileSync(path, 'utf8').split(/\r?\n/).filter(Boolean);
const rows = readLines(watchPath).map(line => JSON.parse(line));
assert.ok(rows.length > 1, 'need at least two watcher samples');
const times = rows.map(row => Date.parse(row.wall)).filter(Number.isFinite);
const gaps = times.slice(1).map((time, index) => time - times[index]);
const parents = [...new Set(rows.map(row => row.parent))];
const bridgePids = [...new Set(rows.flatMap(row => row.children.map(child => child.pid)))];
const globalBridgePids = [...new Set(rows.flatMap(row => (row.bridges ?? row.children).map(child => child.pid)))];
const pidChanges = rows.slice(1).filter((row, index) => row.parent !== rows[index].parent || row.children[0]?.pid !== rows[index].children[0]?.pid).length;
const portChanges = rows.slice(1).filter((row, index) => row.children[0]?.port !== rows[index].children[0]?.port).length;
const ports = [...new Set(rows.flatMap(row => row.children.map(child => child.port).filter(Boolean)))];
const issues = rows.filter(row => !row.ok || row.children.length !== 1 || !row.children[0]?.port ||
  (row.bridges && (row.bridges.length !== 1 || row.bridges[0]?.pid !== row.children[0]?.pid || row.bridges[0]?.ppid !== row.parent)));
const logs = logPaths.map(path => ({ path, lines: readLines(path) }));
const matches = pattern => logs.flatMap(log => log.lines.filter(line => pattern.test(line)).map(() => ({ file: log.path })));
const result = {
  startedAt: new Date(times[0]).toISOString(), endedAt: new Date(times.at(-1)).toISOString(),
  elapsedSeconds: Math.round((times.at(-1) - times[0]) / 1000), watcherSamples: rows.length,
  maximumSampleGapSeconds: Math.max(...gaps) / 1000, agentPidCount: parents.length, bridgePidCount: bridgePids.length,
  globalBridgePidCount: globalBridgePids.length,
  agentOrBridgeChanges: pidChanges, portChanges,
  bridgePorts: ports, failedHealthSamples: rows.filter(row => !row.ok).length,
  zeroOrMultipleBridgeSamples: rows.filter(row => row.children.length !== 1 || (row.bridges && row.bridges.length !== 1)).length,
  issueSamples: issues.length, engineNotReadyLines: matches(/engine not ready/i).length,
  disconnectedLines: matches(/已失联/).length,
  logFiles: logs.map(log => ({ name: log.path.split('/').at(-1), lines: log.lines.length })),
  meets24HourWindow: times.at(-1) - times[0] >= 24 * 60 * 60 * 1000,
};
console.log(JSON.stringify(result, null, 2));
