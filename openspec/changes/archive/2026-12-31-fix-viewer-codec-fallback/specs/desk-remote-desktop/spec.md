## MODIFIED Requirements

### Requirement: RTC viewer basic controls

The RTC viewer SHALL expose fullscreen, scale modes, remote shortcuts, screenshot, clipboard sync, connection diagnostics, stats, trace export and reconnect controls, and SHALL keep video and control channels working across reconnect. H.264 fallback SHALL only be entered when the host capability list explicitly includes `h264`; a strict-codec 415 SHALL clear the fallback flag and retry the original codec once instead of looping.

#### Scenario: Reconnect

- **WHEN** the viewer reconnects after the user clicks reconnect
- **THEN** a new PeerConnection SHALL connect, decode video frames, and keep the session roster consistent

#### Scenario: No H.264 lane on host

- **WHEN** the host advertises no H.264 lane and the viewer's HEVC/AV1 decode fails
- **THEN** the viewer SHALL NOT pin `codec=h264&strictCodec=1`
- **AND** it SHALL retry without the sticky fallback flag

#### Scenario: 415 strict fallback response

- **WHEN** the offer returns HTTP 415 for a fallback request
- **THEN** the viewer SHALL clear `codecFallbackReason` and retry the original codec setting once

### Requirement: Engine stream flags and fallback

The bridge SHALL dial the engine `/stream` with flags in engine order (`view`, `take`, `clipboard`, `audio`, `codec`). On HTTP 400 from an older engine it SHALL drop optional `audio=1`, then default `codec=h264`, retrying without silently relabeling a non-default codec. `strictCodec=1` SHALL only reject a mismatch when an explicit codec was requested (not `auto`).

#### Scenario: Legacy engine rejects audio flag

- **WHEN** the engine returns 400 for a query containing `audio=1`
- **THEN** the bridge SHALL retry without `audio=1`
- **AND** video and control SHALL continue
