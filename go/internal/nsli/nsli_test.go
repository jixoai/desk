package nsli

import (
	"encoding/binary"
	"testing"
)

func TestParseRoundTrip(t *testing.T) {
	payload := []byte{1, 2, 3, 4}
	raw := New(TypeVideo, FlagKeyframe, 7, 41, payload)
	msg, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if msg.Type != TypeVideo || msg.Flags != FlagKeyframe {
		t.Fatalf("header = %+v", msg.Header)
	}
	if msg.Generation != 7 || msg.Sequence != 41 {
		t.Fatalf("counters = %d/%d", msg.Generation, msg.Sequence)
	}
	if string(msg.Payload) != string(payload) {
		t.Fatalf("payload = %v", msg.Payload)
	}
}

func TestParseRejectsTruncatedAndBadMagic(t *testing.T) {
	if _, err := Parse([]byte("NSL1")); err != ErrShort {
		t.Fatalf("short err = %v", err)
	}
	raw := New(TypeAck, 0, 1, 1, nil)
	raw[0] = 'X'
	if _, err := Parse(raw); err != ErrMagic {
		t.Fatalf("magic err = %v", err)
	}
}

func TestAckEncodesWait(t *testing.T) {
	msg, err := Parse(Ack(3, 9, 1234))
	if err != nil {
		t.Fatal(err)
	}
	if msg.Type != TypeAck || msg.Sequence != 9 {
		t.Fatalf("header = %+v", msg.Header)
	}
	if got := binary.BigEndian.Uint32(msg.Payload); got != 1234 {
		t.Fatalf("wait = %d", got)
	}
	if len(mustParse(t, Ack(3, 9, 0)).Payload) != 0 {
		t.Fatal("zero wait should produce an empty payload")
	}
}

func mustParse(t *testing.T, raw []byte) Message {
	t.Helper()
	msg, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return msg
}

func TestParseVideo(t *testing.T) {
	payload := make([]byte, 12+8)
	binary.BigEndian.PutUint16(payload[0:2], 2560)
	binary.BigEndian.PutUint16(payload[2:4], 1440)
	binary.BigEndian.PutUint64(payload[4:12], 123456)
	copy(payload[12:], []byte{0, 0, 0, 1, 0x67, 1, 2, 3})

	v, err := ParseVideo(payload)
	if err != nil {
		t.Fatal(err)
	}
	if v.Width != 2560 || v.Height != 1440 || v.CaptureUS != 123456 {
		t.Fatalf("video = %+v", v)
	}
	if len(v.Data) != 8 {
		t.Fatalf("data len = %d", len(v.Data))
	}
}

func TestParseCursorValidatesSize(t *testing.T) {
	payload := make([]byte, 8+2*2*4)
	binary.BigEndian.PutUint16(payload[0:2], 2)
	binary.BigEndian.PutUint16(payload[2:4], 2)
	if _, err := ParseCursor(payload); err != nil {
		t.Fatalf("valid cursor: %v", err)
	}
	if _, err := ParseCursor(payload[:len(payload)-1]); err != ErrLength {
		t.Fatalf("truncated cursor err = %v", err)
	}
}

func TestParseAudio(t *testing.T) {
	payload := make([]byte, 8+3)
	binary.BigEndian.PutUint64(payload[0:8], 123456)
	copy(payload[8:], []byte{0xaa, 0xbb, 0xcc})
	audio, err := ParseAudio(0, payload)
	if err != nil {
		t.Fatal(err)
	}
	if audio.TimestampUS != 123456 || audio.PCM || len(audio.Data) != 3 {
		t.Fatalf("audio = %+v", audio)
	}
	pcm, err := ParseAudio(FlagPCM, payload)
	if err != nil || !pcm.PCM {
		t.Fatalf("pcm flags: audio=%+v err=%v", pcm, err)
	}
	if _, err := ParseAudio(0, payload[:7]); err != ErrShort {
		t.Fatalf("short audio err = %v", err)
	}
}
