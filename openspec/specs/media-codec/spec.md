# media-codec Specification

## Purpose

TBD - created by archiving change add-hevc-av1-media-plane. Update Purpose after archive.

## Requirements

### Requirement: Codec capability negotiation

The system SHALL select a video codec per session by intersecting the host encode capabilities with the client decode capabilities, and SHALL record the selected codec in the session state.

#### Scenario: Apple host with HEVC-capable client

- **WHEN** the host reports HEVC hardware encoding and the client reports HEVC decoding
- **THEN** the session SHALL use HEVC
- **AND** the session state SHALL report the codec as hevc

#### Scenario: Client without HEVC support

- **WHEN** the client cannot decode HEVC
- **THEN** the system SHALL fall back to H.264
- **AND** the session SHALL start without user intervention

### Requirement: AV1 requires a host encoder

The system SHALL enable AV1 encoding only when the host exposes an AV1 encoder, and SHALL NOT advertise AV1 as an encode option on hosts that lack one.

#### Scenario: macOS host

- **WHEN** the host is macOS and VideoToolbox exposes no AV1 encoder
- **THEN** AV1 SHALL NOT be selected for encoding
- **AND** the host capability report SHALL list only h264 and hevc

#### Scenario: Linux host with VAAPI AV1 encoder

- **WHEN** the host exposes an AV1 encoder through VAAPI
- **THEN** AV1 SHALL be a candidate codec when the client can decode it

### Requirement: Encoder admission threshold

The system SHALL admit a hardware codec only when it sustains at least 60 fps and a p95 per-frame encode time of at most 16.6 ms on 4K high-entropy content.

#### Scenario: Codec below threshold

- **WHEN** a candidate codec fails the throughput or latency threshold
- **THEN** the system SHALL fall back to the next candidate codec
- **AND** SHALL record the fallback reason in the engine log

### Requirement: Codec parameters travel with the stream

The system SHALL send the decoder initialization parameters (for HEVC: VPS, SPS, PPS) to the client before the first decodable frame.

#### Scenario: HEVC session start

- **WHEN** an HEVC session starts
- **THEN** the client SHALL receive the parameter sets before the first keyframe
- **AND** SHALL construct the decoder configuration from them
