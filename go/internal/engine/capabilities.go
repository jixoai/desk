package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// LaneCapabilities is one encode lane the engine reports in /capabilities.
type LaneCapabilities struct {
	Codec    string `json:"codec"`
	Encoder  string `json:"encoder"`
	Hardware bool   `json:"hardware"`
	// State is the engine's own word for how the lane is running ("hardware_active" etc.).
	// It is NOT proof that frames are being produced: an idle lane still reports its mode.
	State string `json:"state"`
	// Encoded is the cumulative frame count this lane has produced. A delta between two
	// samples is the only honest signal of "is this encoder producing frames right now".
	Encoded uint64 `json:"encoded"`
	// Subscribers is how many viewers currently decode this lane. It stays non-zero while the
	// screen is static, so it answers "is this codec in use" even when no frames are emitted.
	Subscribers *uint64 `json:"subscribers"`
}

// AudioCapabilities is the engine's desktop-audio advertisement.
type AudioCapabilities struct {
	Output bool `json:"output"`
}

// Capabilities is the subset of /capabilities the bridge needs to decide which
// codecs and media tracks it may offer.
type Capabilities struct {
	Codec           string             `json:"codec"`
	Encoder         string             `json:"encoder"`
	HardwareEncoder bool               `json:"hardware_encoder"`
	EncoderState    string             `json:"encoder_state"`
	Lanes           []LaneCapabilities `json:"lanes"`
	Audio           bool               `json:"audio"`
	AudioInfo       AudioCapabilities  `json:"audio_info"`
}

// AudioOutput reports whether the engine can deliver desktop audio output. It
// accepts both the legacy boolean and the newer audio_info object.
func (c Capabilities) AudioOutput() bool {
	return c.Audio || c.AudioInfo.Output
}

// SingleCodec reports the actual stream codec for engines that expose one top-level
// encoder instead of a lanes array. screen-relay 0.2.0 lets an explicit libav encoder
// produce HEVC or AV1 while keeping the same NSL1 stream endpoint.
func (c Capabilities) SingleCodec() string {
	codec := strings.ToLower(strings.TrimSpace(c.Codec))
	if codec == "h264" || codec == "hevc" || codec == "av1" {
		return codec
	}
	encoder := strings.ToLower(strings.TrimSpace(c.Encoder))
	switch {
	case strings.HasPrefix(encoder, "hevc_"), strings.HasPrefix(encoder, "h265_"), encoder == "libx265":
		return "hevc"
	case strings.HasPrefix(encoder, "av1_"), strings.HasPrefix(encoder, "libsvtav1"),
		strings.HasPrefix(encoder, "libaom-av1"), strings.HasPrefix(encoder, "librav1e"):
		return "av1"
	default:
		return "h264"
	}
}

// Metrics is the live flow-control telemetry exposed by the engine's /metrics endpoint.
type Metrics struct {
	InflightFrames   int     `json:"inflight_frames"`
	InflightBytes    int     `json:"inflight_bytes"`
	TargetBitrateBps uint64  `json:"target_bitrate_bps"`
	SenderQueueMs    float64 `json:"sender_queue_ms"`
	AckRttMs         float64 `json:"ack_rtt_ms"`
	OldestFrameMs    float64 `json:"oldest_frame_ms"`
	FramesEncoded    uint64  `json:"frames_encoded"`
	FramesAcked      uint64  `json:"frames_acked"`
	AdmissionAgeMs   float64 `json:"admission_age_ms"`
}

// FetchCapabilities reads the engine's /capabilities document.
//
// The bridge needs it because "the engine accepts --codec av1" does not mean the host can
// encode AV1 in hardware: on Apple Silicon the AV1 lane falls back to libsvtav1. Clients
// should only be offered lanes the host actually accelerates.
func FetchCapabilities(ctx context.Context, port int, token string) (Capabilities, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/capabilities", port), nil)
	if err != nil {
		return Capabilities{}, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return Capabilities{}, fmt.Errorf("capabilities: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
		return Capabilities{}, fmt.Errorf("capabilities: HTTP %s: %s", response.Status, string(body))
	}
	var capabilities Capabilities
	if err := json.NewDecoder(response.Body).Decode(&capabilities); err != nil {
		return Capabilities{}, fmt.Errorf("capabilities: decode: %w", err)
	}
	return capabilities, nil
}

// HardwareCodecs returns the codecs whose lane is hardware accelerated.
func (c Capabilities) HardwareCodecs() []string {
	codecs := make([]string, 0, len(c.Lanes))
	for _, lane := range c.Lanes {
		if lane.Hardware && lane.Codec != "" {
			codecs = append(codecs, lane.Codec)
		}
	}
	return codecs
}

// FetchMetrics reads the engine's /metrics endpoint when available.
func FetchMetrics(ctx context.Context, port int, token string) (Metrics, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/metrics", port), nil)
	if err != nil {
		return Metrics{}, err
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	client := &http.Client{Timeout: 800 * time.Millisecond}
	response, err := client.Do(request)
	if err != nil {
		return Metrics{}, fmt.Errorf("metrics: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
		return Metrics{}, fmt.Errorf("metrics: HTTP %s: %s", response.Status, string(body))
	}
	var metrics Metrics
	if err := json.NewDecoder(response.Body).Decode(&metrics); err != nil {
		return Metrics{}, fmt.Errorf("metrics: decode: %w", err)
	}
	return metrics, nil
}
