# desk-remote-desktop Specification

## Purpose

RTC viewer 的基本控制、连接诊断、只读会话模式、engine 查询降级与 Opus 桌面音频转发，以及服务安装环境持久化。

## Requirements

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

### Requirement: Read-only viewer mode

The viewer SHALL support a read-only session mode via `view=watch`, `readonly=1` or `#scope=watch`; the bridge SHALL reject input claims for that session and the viewer SHALL disable input controls. The mode SHALL be documented as a viewer-selected session mode, not a relay-enforced authorization boundary.

#### Scenario: Watch-only offer

- **WHEN** a viewer offers `view=watch`
- **THEN** the bridge SHALL mark the session read-only
- **AND** a claim request SHALL return 403

### Requirement: Desktop audio over WebRTC

The bridge SHALL negotiate an Opus send-only audio track only when the viewer offers Opus and the engine reports desktop audio output. The bridge SHALL forward NSL1 type 8 Opus frames directly as 48 kHz RTP and SHALL skip PCM frames. Audio RTP timestamps SHALL remain monotonic across engine reconnects.

#### Scenario: Engine with audio output

- **WHEN** the viewer offers Opus and the engine capabilities report audio output
- **THEN** the answer SHALL include an Opus track
- **AND** engine type 8 packets SHALL arrive as RTP on the viewer connection

#### Scenario: Engine without audio output

- **WHEN** the engine reports no audio output
- **THEN** the bridge SHALL NOT advertise an audio track
- **AND** video and control channels SHALL continue working

#### Scenario: Viewer without Opus

- **WHEN** the viewer offer has no audio section
- **THEN** the answer SHALL remain video-only

### Requirement: Engine stream flags and fallback

The bridge SHALL dial the engine `/stream` with flags in engine order (`view`, `take`, `clipboard`, `audio`, `codec`). On HTTP 400 from an older engine it SHALL drop optional `audio=1`, then default `codec=h264`, retrying without silently relabeling a non-default codec. `strictCodec=1` SHALL only reject a mismatch when an explicit codec was requested (not `auto`).

#### Scenario: Legacy engine rejects audio flag

- **WHEN** the engine returns 400 for a query containing `audio=1`
- **THEN** the bridge SHALL retry without `audio=1`
- **AND** video and control SHALL continue

### Requirement: Service environment persistence

`desk service install` SHALL persist screen-relay and desk runtime settings needed by the service, including external CLI path (`SCREEN_RELAY_BIN`), fps/encoder/bitrate, codec and TURN settings.

#### Scenario: External screen-relay path

- **WHEN** `SCREEN_RELAY_BIN` is set during `desk service install`
- **THEN** the installed launchd/systemd unit SHALL include it
