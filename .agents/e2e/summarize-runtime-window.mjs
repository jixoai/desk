#!/usr/bin/env node
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';

const [watchPath,baselinePath]=process.argv.slice(2);
assert.ok(baselinePath,'usage: node summarize-runtime-window.mjs WATCH.jsonl BASELINE.json');
const baseline=JSON.parse(readFileSync(baselinePath,'utf8'));
const rows=readFileSync(watchPath,'utf8').split(/\r?\n/).filter(Boolean).map(JSON.parse);
assert.ok(rows.length>1,'need at least two runtime samples');
const times=rows.map(row=>Date.parse(row.wall));
const gaps=times.slice(1).map((time,index)=>time-times[index]);
const summary={
 package:baseline.package,
 observationStartedAt:rows[0].wall,
 observationEndedAt:rows.at(-1).wall,
 elapsedSeconds:Math.round((times.at(-1)-times[0])/1000),
 sampleCount:rows.length,
 maximumSampleGapSeconds:Math.max(...gaps)/1000,
 agentPids:[...new Set(rows.map(row=>row.parent))],
 bridgePids:[...new Set(rows.flatMap(row=>row.children.map(child=>child.pid)))],
 bridgePorts:[...new Set(rows.flatMap(row=>row.children.map(child=>child.port).filter(Boolean)))],
 bridgePidChanges:rows.filter(row=>row.changes.bridgePid).length,
 bridgePortChanges:rows.filter(row=>row.changes.bridgePort).length,
 enginePids:[...new Set(rows.map(row=>row.engine.pid).filter(Boolean))],
 enginePidChanges:rows.filter(row=>row.changes.enginePid).length,
 tokenChanges:rows.filter(row=>row.changes.token).length,
 engineStates:[...new Set(rows.map(row=>row.engine.state))],
 failedHealthSamples:rows.filter(row=>!row.health).length,
 issueSamples:rows.filter(row=>row.issue).length,
 agentLogRotations:rows.filter(row=>row.logs[0].rotated).length,
 engineLogRotations:rows.filter(row=>row.logs[1].rotated).length,
 engineNotReadyLines:rows.reduce((sum,row)=>sum+row.logs.reduce((n,log)=>n+log.engineNotReady,0),0),
 disconnectedLines:rows.reduce((sum,row)=>sum+row.logs.reduce((n,log)=>n+log.disconnected,0),0),
 targetWindowSeconds:86400,
 meets24HourWindow:times.at(-1)-times[0]>=86400000,
 sampleCoverageComplete:Math.max(...gaps)<30000,
 baseline,
};
console.log(JSON.stringify(summary,null,2));
