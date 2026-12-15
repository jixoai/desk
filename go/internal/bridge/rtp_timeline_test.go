package bridge

import "testing"

func TestRTPTimelineContinuesAcrossEngineReconnect(t *testing.T) {
	var timeline rtpTimeline
	const rate = 90_000

	first := timeline.next(1_000_000, rate)
	second := timeline.next(1_033_333, rate)
	if got := second - first; got != 2999 {
		t.Fatalf("first stream timestamp delta = %d, want 2999", got)
	}

	// A new pump starts after a control claim, but it uses the same Session timeline.
	afterReconnect := timeline.next(1_066_666, rate)
	if got := afterReconnect - second; got != 2999 {
		t.Fatalf("post-reconnect timestamp delta = %d, want 2999", got)
	}
}

func TestRTPTimelineHandlesCaptureClockResetAndMissingClock(t *testing.T) {
	var timeline rtpTimeline
	const rate = 90_000

	first := timeline.next(5_000_000, rate)
	reset := timeline.next(10, rate)
	if got := reset - first; got != rate/30 {
		t.Fatalf("timestamp after capture clock reset advanced %d, want nominal frame step %d", got, rate/30)
	}
	missing := timeline.next(0, rate)
	if got := missing - reset; got != rate/30 {
		t.Fatalf("timestamp without capture clock advanced %d, want nominal frame step %d", got, rate/30)
	}
	resumed := timeline.next(43_333, rate)
	if got := resumed - missing; got != rate/30 {
		t.Fatalf("timestamp after missing clock advanced %d, want nominal frame step %d", got, rate/30)
	}
}
