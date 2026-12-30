// Package nsli implements the screen-relay NSL1 wire format.
//
// Every message starts with a 20-byte header:
//
//	0  "NSL1"
//	4  version (1)
//	5  message type
//	6  flags (bit 0: video keyframe / audio PCM16)
//	8  generation (per connection)
//	12 sequence (meaning depends on type)
//	16 payload length
//
// The bridge speaks video (1), ack (2), input (3), cursor (6), clipboard (7)
// and desktop audio (8). Audio state (10) and track-mask (11) are accepted for
// completeness; the bridge only needs type 8 to carry Opus frames.
package nsli

import (
	"encoding/binary"
	"errors"
)

const (
	// HeaderSize is the fixed prefix length of every message.
	HeaderSize = 20
	// Version is the only protocol version this package accepts.
	Version = 1
)

// Message types the bridge handles.
const (
	TypeVideo      = 1
	TypeAck        = 2
	TypeInput      = 3
	TypeCursor     = 6
	TypeClipboard  = 7
	TypeAudio      = 8
	TypeAudioState = 10
	TypeAudioTrack = 11
)

// FlagKeyframe marks a video access unit that starts with a keyframe.
const FlagKeyframe uint16 = 1 << 0

// FlagPCM marks an audio message whose payload is PCM16 instead of Opus.
const FlagPCM uint16 = 1 << 0

// Input record types (payload of TypeInput).
const (
	InputKeyDown    = 1
	InputKeyUp      = 2
	InputPointer    = 3
	InputButtonDown = 4
	InputButtonUp   = 5
	InputWheel      = 6
	InputReleaseAll = 7
	InputText       = 8
)

// InputRecordSize is the fixed size of one input record.
const InputRecordSize = 16

var (
	// ErrShort reports a buffer smaller than the header or the declared payload.
	ErrShort = errors.New("nsli: short message")
	// ErrMagic reports a message that does not start with NSL1.
	ErrMagic = errors.New("nsli: bad magic")
	// ErrVersion reports an unsupported protocol version.
	ErrVersion = errors.New("nsli: unsupported version")
	// ErrLength reports a payload length that disagrees with the buffer.
	ErrLength = errors.New("nsli: length mismatch")
)

// Header is the decoded 20-byte prefix.
type Header struct {
	Type       uint8
	Flags      uint16
	Generation uint32
	Sequence   uint32
	Length     uint32
}

// Message is a header plus its payload, which aliases the input buffer.
type Message struct {
	Header
	Payload []byte
}

// Parse decodes one message. The returned payload aliases b.
func Parse(b []byte) (Message, error) {
	if len(b) < HeaderSize {
		return Message{}, ErrShort
	}
	if b[0] != 'N' || b[1] != 'S' || b[2] != 'L' || b[3] != '1' {
		return Message{}, ErrMagic
	}
	if b[4] != Version {
		return Message{}, ErrVersion
	}
	h := Header{
		Type:       b[5],
		Flags:      binary.BigEndian.Uint16(b[6:8]),
		Generation: binary.BigEndian.Uint32(b[8:12]),
		Sequence:   binary.BigEndian.Uint32(b[12:16]),
		Length:     binary.BigEndian.Uint32(b[16:20]),
	}
	if int(h.Length) != len(b)-HeaderSize {
		return Message{}, ErrLength
	}
	return Message{Header: h, Payload: b[HeaderSize:]}, nil
}

// AppendHeader appends a 20-byte header to dst and returns the extended slice.
func AppendHeader(dst []byte, typ uint8, flags uint16, generation, sequence uint32, payloadLen int) []byte {
	var h [HeaderSize]byte
	copy(h[0:4], "NSL1")
	h[4] = Version
	h[5] = typ
	binary.BigEndian.PutUint16(h[6:8], flags)
	binary.BigEndian.PutUint32(h[8:12], generation)
	binary.BigEndian.PutUint32(h[12:16], sequence)
	binary.BigEndian.PutUint32(h[16:20], uint32(payloadLen))
	return append(dst, h[:]...)
}

// New builds a complete message in a fresh buffer.
func New(typ uint8, flags uint16, generation, sequence uint32, payload []byte) []byte {
	out := make([]byte, 0, HeaderSize+len(payload))
	out = AppendHeader(out, typ, flags, generation, sequence, len(payload))
	return append(out, payload...)
}

// Ack builds a video acknowledgement. waitUS is how long the frame waited
// inside the viewer; zero means "no measurable wait".
func Ack(generation, sequence, waitUS uint32) []byte {
	if waitUS == 0 {
		return New(TypeAck, 0, generation, sequence, nil)
	}
	var p [4]byte
	binary.BigEndian.PutUint32(p[:], waitUS)
	return New(TypeAck, 0, generation, sequence, p[:])
}

// Input builds an input message carrying one 16-byte record.
func Input(generation uint32, record []byte) []byte {
	return New(TypeInput, 0, generation, 0, record)
}

// Video is a decoded type 1 payload.
type Video struct {
	Width     uint16
	Height    uint16
	CaptureUS uint64
	Data      []byte // H.264 Annex B access unit
}

// ParseVideo decodes a type 1 payload.
func ParseVideo(p []byte) (Video, error) {
	if len(p) < 12 {
		return Video{}, ErrShort
	}
	return Video{
		Width:     binary.BigEndian.Uint16(p[0:2]),
		Height:    binary.BigEndian.Uint16(p[2:4]),
		CaptureUS: binary.BigEndian.Uint64(p[4:12]),
		Data:      p[12:],
	}, nil
}

// Cursor is a decoded type 6 payload: hotspots plus straight-alpha RGBA rows.
type Cursor struct {
	Width    uint16
	Height   uint16
	HotspotX uint16
	HotspotY uint16
	RGBA     []byte
}

// ParseCursor decodes a type 6 payload.
func ParseCursor(p []byte) (Cursor, error) {
	if len(p) < 8 {
		return Cursor{}, ErrShort
	}
	c := Cursor{
		Width:    binary.BigEndian.Uint16(p[0:2]),
		Height:   binary.BigEndian.Uint16(p[2:4]),
		HotspotX: binary.BigEndian.Uint16(p[4:6]),
		HotspotY: binary.BigEndian.Uint16(p[6:8]),
		RGBA:     p[8:],
	}
	if want := int(c.Width) * int(c.Height) * 4; want != len(c.RGBA) {
		return Cursor{}, ErrLength
	}
	return c, nil
}

// Audio is a decoded type 8 payload: one 20 ms desktop-audio frame.
type Audio struct {
	// TimestampUS is the engine's steady-clock capture time in microseconds.
	TimestampUS uint64
	// Data is one Opus packet, or 3840 bytes of interleaved 48 kHz stereo s16le
	// PCM when PCM is true.
	Data []byte
	PCM  bool
}

// ParseAudio decodes a type 8 payload. The engine prefixes every frame with an
// 8-byte big-endian steady-clock timestamp; flags bit 0 selects PCM16.
func ParseAudio(flags uint16, p []byte) (Audio, error) {
	if len(p) < 8 {
		return Audio{}, ErrShort
	}
	return Audio{
		TimestampUS: binary.BigEndian.Uint64(p[0:8]),
		Data:        p[8:],
		PCM:         flags&FlagPCM != 0,
	}, nil
}
