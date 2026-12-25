export function windowCoverage(rows, startedAt, durationMs = 86_400_000) {
  const times = rows.map(row => Date.parse(row.wall));
  const baseline = Date.parse(startedAt);
  const first = times[0];
  const last = times.at(-1);
  const gaps = times.slice(1).map((time, index) => time - times[index]);
  const valid = times.length > 1 && Number.isFinite(baseline) && times.every(Number.isFinite) &&
    first >= baseline && gaps.every(gap => gap > 0 && gap < 30_000);
  return {
    baselineSeconds: (last - baseline) / 1000,
    sampledSeconds: (last - first) / 1000,
    firstSampleDelaySeconds: (first - baseline) / 1000,
    maximumGapSeconds: gaps.length ? Math.max(...gaps) / 1000 : null,
    complete: valid && first - baseline < 30_000,
    meetsDuration: valid && last - first >= durationMs,
  };
}

export function readLogDelta(path, previous, io) {
  let fd;
  try {
    const stat = io.statSync(path);
    const rotated = !previous || stat.ino !== previous.ino || stat.size < previous.offset;
    const offset = rotated ? 0 : previous.offset;
    const bytes = Math.max(0, stat.size - offset);
    const buffer = Buffer.alloc(bytes);
    fd = io.openSync(path, 'r');
    let read = 0;
    while (read < bytes) {
      const count = io.readSync(fd, buffer, read, bytes - read, offset + read);
      if (!count) break;
      read += count;
    }
    const text = (rotated ? '' : previous.carry) + buffer.subarray(0, read).toString('utf8');
    const lines = text.split(/\r?\n/);
    const carry = lines.pop() ?? '';
    const row = { path, missing: false, rotated, bytes: read,
      engineNotReady: lines.filter(line => /engine not ready/i.test(line)).length,
      disconnected: lines.filter(line => /已失联/.test(line)).length };
    return { row, next: { ino: stat.ino, offset: offset + read, carry } };
  } catch {
    return { row: { path, missing: true, rotated: false, bytes: 0, engineNotReady: 0, disconnected: 0 },
      next: previous };
  } finally { if (fd !== undefined) io.closeSync(fd); }
}
