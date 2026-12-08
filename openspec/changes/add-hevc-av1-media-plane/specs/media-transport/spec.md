## ADDED Requirements

### Requirement: Built-in WebRTC transport

The system SHALL use the engine built-in WebRTC transport for media delivery, including STUN/TURN configuration and WebSocket fallback.

#### Scenario: Direct path available

- **WHEN** ICE negotiation finds a working candidate pair
- **THEN** media SHALL flow over the direct path
- **AND** the relay SHALL NOT carry media bytes

#### Scenario: Direct path blocked

- **WHEN** no direct candidate pair succeeds
- **THEN** media SHALL fall back to the relay path
- **AND** the session SHALL continue without restarting

### Requirement: H.265 RTP packetization

The system SHALL packetize H.265 access units with an RTP packetizer that fragments NAL units within the MTU budget.

#### Scenario: Large HEVC frame

- **WHEN** an HEVC access unit exceeds the RTP payload budget
- **THEN** the system SHALL fragment it into FU packets
- **AND** the receiver SHALL reassemble it without loss

### Requirement: desk-rtc retirement

The system SHALL NOT depend on the self-built desk-rtc bridge once the built-in transport passes regression.

#### Scenario: Regression passes

- **WHEN** input, clipboard, cursor and ACK behavior match the previous bridge
- **THEN** desk-rtc SHALL be removed from the build
- **AND** no runtime path SHALL reference it
