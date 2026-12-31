# runtime-acceptance Specification

## Purpose

严格运行验收工具（runtime soak / 浏览器证据 / audit 审计）的约束：墙钟与单调时钟双覆盖、健康与拓扑严格失败、硬件编码连续性进入通过判定、浏览器证据绑定发布 tarball 哈希。

## Requirements

### Requirement: Strict runtime window acceptance

The runtime acceptance verifier SHALL require both wall-clock and monotonic (`elapsedSinceFirstSampleMs`) coverage of at least 86,400 seconds, SHALL fail on any health probe failure, topology change, sample gap, log rotation/missing log, `engine not ready` or `已失联` log line, and SHALL include hardware encoding continuity in the pass verdict.

#### Scenario: Wall-clock jump without monotonic progress

- **WHEN** the last sample wall time crosses 24 hours but monotonic elapsed is shorter
- **THEN** the verifier SHALL report `meets24HourWindow: false` and `passed: false`

#### Scenario: Static desktop viewer trace

- **WHEN** decoded frame counters stay equal between samples but grow over the window
- **THEN** the viewer criterion SHALL treat equal-frame samples as allowed, not as a stall by themselves

### Requirement: Package-bound browser evidence

Browser acceptance scripts SHALL emit `packageSha256` computed from the tested tarball (`DESK_PACKAGE_TARBALL`), and the acceptance audit SHALL require it to match the baseline tarball SHA-256.

#### Scenario: Mismatched package

- **WHEN** viewer evidence `packageSha256` differs from the baseline tarball hash
- **THEN** the audit SHALL fail the browser criterion
