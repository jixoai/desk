# media-transport Specification

## Purpose

engine 重编独立的自研 WebRTC bridge、codec 选择与 H.265/AV1 RTP packetization；真实 HEVC/AV1 引擎链路待后续 change。

## Requirements

### Requirement: Media transport independent of the engine build

The system SHALL deliver WebRTC media through the agent-side bridge, so that rebuilding the engine with a codec patch does not remove or change the transport.

#### Scenario: Engine rebuilt with a codec patch

- **WHEN** the engine is rebuilt locally with an added encoder
- **THEN** WebRTC delivery SHALL remain available
- **AND** no libdatachannel dependency SHALL be required

### Requirement: Codec-selected packetization

The bridge SHALL select the RTP payloader and register the RTP codec from the negotiated session codec.

#### Scenario: HEVC session

- **WHEN** the negotiated codec is HEVC
- **THEN** the bridge SHALL register the H265 codec and use the H.265 payloader
- **AND** SHALL NOT assume H.264 framing

#### Scenario: H.264 fallback session

- **WHEN** the negotiated codec is H.264
- **THEN** the bridge SHALL register the H264 codec and use the H.264 payloader

### Requirement: H.265 RTP packetization

The system SHALL packetize H.265 access units with an RTP packetizer that fragments NAL units within the MTU budget.

#### Scenario: Large HEVC frame

- **WHEN** an HEVC access unit exceeds the RTP payload budget
- **THEN** the system SHALL fragment it into FU packets
- **AND** the receiver SHALL reassemble it without loss
