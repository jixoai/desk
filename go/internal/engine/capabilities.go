package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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

// Capabilities is the subset of /capabilities the bridge needs to decide which
// codecs it may offer.
type Capabilities struct {
	Lanes []LaneCapabilities `json:"lanes"`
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
