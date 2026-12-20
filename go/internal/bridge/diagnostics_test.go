package bridge

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"
)

func TestSessionDiagnosticsTracksFrameGapsAndEngineMetrics(t *testing.T) {
	engineServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"inflight_frames":    2,
			"target_bitrate_bps": 12000000,
			"sender_queue_ms":    4.5,
			"ack_rtt_ms":         1.25,
			"oldest_frame_ms":    7.5,
		})
	}))
	defer engineServer.Close()

	parsed, err := url.Parse(engineServer.URL)
	if err != nil {
		t.Fatalf("parse server url: %v", err)
	}
	_, portText, err := net.SplitHostPort(parsed.Host)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatalf("atoi port: %v", err)
	}

	srv := &Server{opts: Options{EnginePort: port, Token: "secret"}}
	session := &Session{srv: srv}

	base := time.Unix(1_700_000_000, 0)
	session.recordFrameTiming(1_000_000, base, 500*time.Microsecond)
	session.recordFrameTiming(1_040_000, base.Add(45*time.Millisecond), 2200*time.Microsecond)
	session.recordFrameTiming(1_073_000, base.Add(78*time.Millisecond), 900*time.Microsecond)

	first := session.snapshotDiagnostics(context.Background())
	if first.hostFrameGapMsMax == nil || *first.hostFrameGapMsMax != 45.0 {
		t.Fatalf("hostFrameGapMsMax = %v, want 45.0", first.hostFrameGapMsMax)
	}
	if first.captureFrameIntervalMsMax == nil || *first.captureFrameIntervalMsMax != 40.0 {
		t.Fatalf("captureFrameIntervalMsMax = %v, want 40.0", first.captureFrameIntervalMsMax)
	}
	if first.bridgeWriteMsMax == nil || *first.bridgeWriteMsMax != 2.2 {
		t.Fatalf("bridgeWriteMsMax = %v, want 2.2", first.bridgeWriteMsMax)
	}
	if first.engineMetrics == nil || first.engineMetrics.SenderQueueMs != 4.5 || first.engineMetrics.AckRttMs != 1.25 {
		t.Fatalf("unexpected engineMetrics: %+v", first.engineMetrics)
	}

	// A second snapshot with no new frames clears the per-window maxima.
	second := session.snapshotDiagnostics(context.Background())
	if second.hostFrameGapMsMax != nil || second.captureFrameIntervalMsMax != nil || second.bridgeWriteMsMax != nil {
		t.Fatalf("expected maxima to reset after snapshot, got %+v", second)
	}
}
