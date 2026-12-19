package service

import "testing"

func ownershipSnapshot(o *ownershipState) (holder, aiHolder string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.holder, o.aiHolder
}

func TestOwnershipAIGenerationReleasesOnlyItsOwnAction(t *testing.T) {
	o := newOwnershipState()
	first, failure := o.AcquireAI("token-T")
	if failure != nil {
		t.Fatalf("first acquire: %v", failure)
	}
	second, failure := o.AcquireAI("token-T")
	if failure == nil || failure.Details["ownership"] != "ai" {
		t.Fatalf("second acquire = %v, want ownership ai", failure)
	}
	if second != "" {
		t.Fatalf("second acquire returned holder %q", second)
	}

	if !o.AcquireRemote() {
		t.Fatal("AcquireRemote reported no change")
	}
	holder, aiHolder := ownershipSnapshot(o)
	if holder != "remote_viewer" || aiHolder != first {
		t.Fatalf("after remote preemption holder=%q ai=%q", holder, aiHolder)
	}
	if _, failure := o.AcquireAI("token-T"); failure == nil || failure.Details["ownership"] != "remote" {
		t.Fatalf("acquire during remote = %v, want ownership remote", failure)
	}

	o.ReleaseRemote()
	holder, aiHolder = ownershipSnapshot(o)
	if holder != first || aiHolder != first {
		t.Fatalf("remote release did not restore the preempted action: holder=%q ai=%q", holder, aiHolder)
	}
	if _, failure := o.AcquireAI("token-T"); failure == nil || failure.Details["ownership"] != "ai" {
		t.Fatalf("acquire while preempted action cleans up = %v, want ownership ai", failure)
	}

	o.ReleaseAI(first)
	holder, aiHolder = ownershipSnapshot(o)
	if holder != "none" || aiHolder != "" {
		t.Fatalf("release did not clear the preempted action: holder=%q ai=%q", holder, aiHolder)
	}

	next, failure := o.AcquireAI("token-T")
	if failure != nil {
		t.Fatalf("acquire after cleanup: %v", failure)
	}
	if next == first {
		t.Fatal("AI holder identity did not advance with the generation")
	}

	// A stale cleanup for the old generation must not clear the new action.
	o.ReleaseAI(first)
	holder, aiHolder = ownershipSnapshot(o)
	if holder != next || aiHolder != next {
		t.Fatalf("stale release cleared a newer action: holder=%q ai=%q", holder, aiHolder)
	}
	o.ReleaseAI(next)
	if holder, aiHolder = ownershipSnapshot(o); holder != "none" || aiHolder != "" {
		t.Fatalf("final release left state: holder=%q ai=%q", holder, aiHolder)
	}
}

func TestOwnershipFinishedAIActionDoesNotResurrectOnRemoteRelease(t *testing.T) {
	o := newOwnershipState()
	holder, failure := o.AcquireAI("token-T")
	if failure != nil {
		t.Fatal(failure)
	}
	o.AcquireRemote()
	// The preempted action finishes while the remote viewer still owns input.
	o.ReleaseAI(holder)
	if got, ai := ownershipSnapshot(o); got != "remote_viewer" || ai != "" {
		t.Fatalf("finished action cleared remote ownership: holder=%q ai=%q", got, ai)
	}
	o.ReleaseRemote()
	if got, ai := ownershipSnapshot(o); got != "none" || ai != "" {
		t.Fatalf("remote release resurrected a finished action: holder=%q ai=%q", got, ai)
	}
}

func TestOwnershipTakeoverAndRemotePriority(t *testing.T) {
	o := newOwnershipState()
	o.MarkTakeover()
	if _, failure := o.AcquireAI("token-T"); failure == nil || failure.Code != "user_takeover" {
		t.Fatalf("acquire during takeover = %v", failure)
	}
	if changed := o.AcquireRemote(); !changed {
		t.Fatal("remote claim was not recorded while takeover was latched")
	}
	if got, _ := ownershipSnapshot(o); got != "remote_viewer" {
		t.Fatalf("remote holder = %q", got)
	}
	o.ReleaseRemote()
	o.ClearTakeover()
	holder, failure := o.AcquireAI("token-T")
	if failure != nil {
		t.Fatalf("acquire after release/resume: %v", failure)
	}
	o.ReleaseAI(holder)
}
