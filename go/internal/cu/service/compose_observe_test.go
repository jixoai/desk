package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jixoai/desk/go/internal/cu/auth"
	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/profile"
	"github.com/jixoai/desk/go/internal/cu/uia"
)

func startComposeServer(t *testing.T) (*testServer, *fakeServiceUIA, *fakeServiceCDP, *fakeDesktop, *fakeInput) {
	t.Helper()
	uiaFake := newFakeServiceUIA()
	cdpFake := newFakeServiceCDP(t)
	desktop := newFakeDesktop()
	desktop.window.Exe = `C:\Apps\chrome.exe`
	desktop.window.Title = "Example App - Chrome"
	input := newFakeInput(desktop)
	s := startTestServer(t, func(config *Config) {
		config.Desktop = desktop
		config.Input = input
		config.UIA = uia.Config{Source: uiaFake}
		config.CDP = cdp.Config{Endpoint: cdpFake.endpoint()}
	})
	return s, uiaFake, cdpFake, desktop, input
}

func installComposeProfile(t *testing.T, s *testServer, observe []string) string {
	t.Helper()
	return installComposeProfileWithAct(t, s, observe, []string{"desk_input"})
}

func installComposeProfileWithAct(t *testing.T, s *testServer, observe, act []string) string {
	t.Helper()
	id := "mixed-" + strings.Join(observe, "-") + "-" + strings.Join(act, "-")
	registry := s.server.Registry()
	if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
		ID:      id,
		Match:   profile.Match{Exe: []string{"chrome.exe"}},
		Observe: observe,
		Act:     act,
	}, registry.CurrentRevision(), "test", "", false); err != nil {
		t.Fatal(err)
	}
	return id
}

func composeObserveBody(taskID string, options map[string]any) map[string]any {
	body := observeBody(taskID)
	body["app"] = map[string]any{"exe": "chrome.exe"}
	if options != nil {
		body["options"] = options
	}
	return body
}

func TestComposeReobserveKeepsOldSnapshotValid(t *testing.T) {
	s, _, _, _, input := startComposeServer(t)
	installComposeProfile(t, s, []string{"cdp", "uia"})
	token := s.token(t)
	status, first, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-reobserve-valid", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, first)
	}
	firstID := first["snapshot_id"].(string)
	firstVersion := int64(first["snapshot_version"].(float64))

	status, second, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-reobserve-valid", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("re-observe = %d %+v", status, second)
	}
	secondID := second["snapshot_id"].(string)
	secondVersion := int64(second["snapshot_version"].(float64))

	// A new observe does not invalidate the old snapshot; it stays usable until
	// TTL/geometry/generation changes.
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token,
		actBody(newUUID(), "task-reobserve-valid", "task-reobserve-valid:old", firstID, firstVersion), nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("old snapshot act = %d %+v", status, receipt)
	}
	status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token,
		actBody(newUUID(), "task-reobserve-valid", "task-reobserve-valid:new", secondID, secondVersion), nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("new snapshot act = %d %+v", status, receipt)
	}

	// The old ref namespace is not valid in the new snapshot.
	body := actBody(newUUID(), "task-reobserve-valid", "task-reobserve-valid:ref", secondID, secondVersion)
	action := body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": firstID + ":cdp:e1"}
	status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone {
		t.Fatalf("old ref on new snapshot = %d %+v", status, receipt)
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	details, _ := errorPayload["details"].(map[string]any)
	if details["reason"] != "stale_ref" {
		t.Fatalf("old ref reason = %+v", details)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 2 {
		t.Fatalf("clicks = %d", clicks)
	}
}

func TestComposeFirstContributorFocusNil(t *testing.T) {
	s, uiaFake, _, _, _ := startComposeServer(t)
	uiaFake.mu.Lock()
	for index := range uiaFake.tree.Nodes {
		states := make([]string, 0, len(uiaFake.tree.Nodes[index].States))
		for _, state := range uiaFake.tree.Nodes[index].States {
			if state != "focused" {
				states = append(states, state)
			}
		}
		uiaFake.tree.Nodes[index].States = states
	}
	uiaFake.mu.Unlock()
	installComposeProfile(t, s, []string{"uia", "cdp"})
	token := s.token(t, auth.ScopeObserve)
	status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-focus-nil", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, payload)
	}
	semantic, _ := payload["semantic"].(map[string]any)
	if semantic["provider"] != "uia" || semantic["composed"] != true {
		t.Fatalf("semantic = %+v", semantic)
	}
	if semantic["focus"] != nil {
		t.Fatalf("v1 focus must stay nil when the first contributor has no focus: %+v", semantic["focus"])
	}
	providerPayloads, _ := semantic["provider_payloads"].(map[string]any)
	firstPayload, _ := providerPayloads["uia"].(map[string]any)
	if firstPayload == nil {
		t.Fatalf("provider_payloads = %+v", providerPayloads)
	}
	if firstPayload["focus"] != nil {
		t.Fatalf("first contributor payload focus = %+v", firstPayload["focus"])
	}
	focuses, _ := semantic["focuses"].([]any)
	if len(focuses) != 1 {
		t.Fatalf("additive focuses should contain only the contributing second provider: %+v", focuses)
	}
	only, _ := focuses[0].(map[string]any)
	if only["source"] != "cdp" {
		t.Fatalf("additive focus attribution = %+v", only)
	}
}

func TestComposeNodeBudgetSplitAndSkip(t *testing.T) {
	t.Run("split", func(t *testing.T) {
		s, uiaFake, _, _, _ := startComposeServer(t)
		installComposeProfile(t, s, []string{"uia", "cdp"})
		token := s.token(t, auth.ScopeObserve)
		body := composeObserveBody("task-budget-split", map[string]any{
			"frame": "none", "semantic": "auto", "max_nodes": 9,
		})
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		if request := uiaFake.request(); request.MaxNodes != 5 {
			t.Fatalf("uia node budget = %d, want 5", request.MaxNodes)
		}
		semantic, _ := payload["semantic"].(map[string]any)
		if semantic["provider"] != "uia" || semantic["composed"] != true ||
			semantic["complete"] != true || semantic["truncated"] != false {
			t.Fatalf("semantic header = %+v", semantic)
		}
		if semantic["nodes_observed"] != float64(4) || semantic["total_nodes_observed"] != float64(7) {
			t.Fatalf("nodes_observed = %+v / %+v", semantic["nodes_observed"], semantic["total_nodes_observed"])
		}
	})

	t.Run("skip-beyond-budget", func(t *testing.T) {
		s, uiaFake, cdpFake, _, _ := startComposeServer(t)
		installComposeProfile(t, s, []string{"uia", "cdp"})
		token := s.token(t, auth.ScopeObserve)
		body := composeObserveBody("task-budget-skip", map[string]any{
			"frame": "none", "semantic": "auto", "max_nodes": 1,
		})
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		if request := uiaFake.request(); request.MaxNodes != 1 {
			t.Fatalf("uia node budget = %d, want 1", request.MaxNodes)
		}
		if _, list, ws := cdpFake.counts(); list != 0 || ws != 0 {
			t.Fatalf("skipped CDP provider must not be called: list=%d ws=%d", list, ws)
		}
		semantic, _ := payload["semantic"].(map[string]any)
		providers, _ := semantic["providers"].([]any)
		if len(providers) != 1 || providers[0] != "uia" {
			t.Fatalf("providers = %+v", providers)
		}
		skipped, _ := semantic["skipped_providers"].([]any)
		if len(skipped) != 1 || skipped[0] != "cdp" {
			t.Fatalf("skipped_providers = %+v", skipped)
		}
		if semantic["complete"] != false || semantic["truncated"] != true {
			t.Fatalf("complete/truncated = %+v/%+v", semantic["complete"], semantic["truncated"])
		}
		if semantic["nodes_observed"] != float64(1) {
			t.Fatalf("nodes_observed = %+v", semantic["nodes_observed"])
		}
	})

	t.Run("cdp-effective-budget", func(t *testing.T) {
		s, _, cdpFake, _, _ := startComposeServer(t)
		cdpFake.setEvalShape(20, "Submit")
		installComposeProfile(t, s, []string{"uia", "cdp"})
		token := s.token(t, auth.ScopeObserve)
		body := composeObserveBody("task-budget-cdp", map[string]any{
			"frame": "none", "semantic": "auto", "max_nodes": 9,
		})
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		semantic, _ := payload["semantic"].(map[string]any)
		allElements, _ := semantic["all_elements"].([]any)
		cdpElements := 0
		for _, raw := range allElements {
			element, _ := raw.(map[string]any)
			if element["source"] == "cdp" {
				cdpElements++
			}
		}
		// max_nodes=9 splits 5/4, so CDP may publish at most root + 3 elements.
		if cdpElements != 3 {
			t.Fatalf("CDP effective element budget = %d, want 3", cdpElements)
		}
		if semantic["truncated"] != false {
			t.Fatalf("v1 truncated must remain the first contributor's value: %+v", semantic)
		}
		if semantic["any_truncated"] != true {
			t.Fatalf("the CDP contributor should set any_truncated: %+v", semantic)
		}
	})
}

func TestComposePartialProviderFailureIsHonest(t *testing.T) {
	t.Run("uia-fails", func(t *testing.T) {
		s, uiaFake, _, _, input := startComposeServer(t)
		uiaFake.setErr(errors.New("uia failed"))
		installComposeProfile(t, s, []string{"cdp", "uia"})
		token := s.token(t)
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
			composeObserveBody("task-partial-uia", map[string]any{"frame": "none", "semantic": "auto"}), nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		semantic, _ := payload["semantic"].(map[string]any)
		if semantic["provider"] != "cdp" || semantic["composed"] != true {
			t.Fatalf("partial semantic provider/composed = %+v", semantic)
		}
		providers, _ := semantic["providers"].([]any)
		if len(providers) != 1 || providers[0] != "cdp" {
			t.Fatalf("providers = %+v", providers)
		}
		unavailable, _ := semantic["unavailable_providers"].([]any)
		if len(unavailable) != 1 || unavailable[0] != "uia" {
			t.Fatalf("unavailable_providers = %+v", unavailable)
		}
		if semantic["complete"] != true || semantic["all_complete"] != false {
			t.Fatalf("v1 complete stays the first contributor's value; all_complete must be false: %+v", semantic)
		}
		allElements, _ := semantic["all_elements"].([]any)
		for _, raw := range allElements {
			element, _ := raw.(map[string]any)
			if element["source"] != "cdp" {
				t.Fatalf("partial additive data leaked a non-contributor element: %+v", element)
			}
		}
		observers, _ := payload["observers"].([]any)
		if len(observers) != 2 || observers[0] != "pixel" || observers[1] != "cdp" {
			t.Fatalf("observers = %+v", observers)
		}
		if observe, _ := uiaFake.counts(); observe != 1 {
			t.Fatalf("the declared failing provider should have been attempted once: %d", observe)
		}

		snapshotID := payload["snapshot_id"].(string)
		version := int64(payload["snapshot_version"].(float64))
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token,
			actBody("8c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-partial-uia", "task-partial-uia:click", snapshotID, version), nil)
		if status != 200 || receipt["ok"] != true {
			t.Fatalf("act with a partial snapshot = %d %+v", status, receipt)
		}
		input.mu.Lock()
		clicks := input.clicks
		input.mu.Unlock()
		if clicks != 1 {
			t.Fatalf("clicks = %d", clicks)
		}
		if _, generation := uiaFake.counts(); generation != 0 {
			t.Fatalf("a non-contributing provider must not be generation-checked: %d", generation)
		}
	})

	t.Run("first-declared-fails", func(t *testing.T) {
		s, uiaFake, _, _, _ := startComposeServer(t)
		uiaFake.setErr(errors.New("uia failed"))
		installComposeProfile(t, s, []string{"uia", "cdp"})
		token := s.token(t, auth.ScopeObserve)
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
			composeObserveBody("task-partial-first-declared", map[string]any{"frame": "none", "semantic": "auto"}), nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		semantic, _ := payload["semantic"].(map[string]any)
		if semantic["provider"] != "cdp" {
			t.Fatalf("provider must be the first successful contributor, not first declared: %+v", semantic["provider"])
		}
		if generation, _ := semantic["generation"].(string); generation == "" {
			t.Fatalf("generation must follow the first successful contributor: %+v", semantic)
		}
		providers, _ := semantic["providers"].([]any)
		if len(providers) != 1 || providers[0] != "cdp" {
			t.Fatalf("providers = %+v", providers)
		}
		unavailable, _ := semantic["unavailable_providers"].([]any)
		if len(unavailable) != 1 || unavailable[0] != "uia" {
			t.Fatalf("unavailable_providers = %+v", unavailable)
		}
		providerPayloads, _ := semantic["provider_payloads"].(map[string]any)
		firstPayload, _ := providerPayloads["cdp"].(map[string]any)
		if firstPayload == nil {
			t.Fatalf("provider_payloads = %+v", providerPayloads)
		}
		if providerPayloads["uia"] != nil {
			t.Fatalf("a failed provider must not have a payload: %+v", providerPayloads)
		}
		assertV1SemanticMatchesFirst(t, semantic, firstPayload)
		if semantic["all_complete"] != false || semantic["any_truncated"] != false ||
			semantic["total_nodes_observed"] != float64(3) {
			t.Fatalf("additive aggregates = %+v", semantic)
		}
	})

	t.Run("cdp-fails", func(t *testing.T) {
		s, _, cdpFake, _, _ := startComposeServer(t)
		installComposeProfile(t, s, []string{"uia", "cdp"})
		cdpFake.server.Close()
		token := s.token(t, auth.ScopeObserve)
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
			composeObserveBody("task-partial-cdp", map[string]any{"frame": "none", "semantic": "auto"}), nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		semantic, _ := payload["semantic"].(map[string]any)
		if semantic["provider"] != "uia" || semantic["composed"] != true {
			t.Fatalf("partial semantic provider/composed = %+v", semantic)
		}
		providers, _ := semantic["providers"].([]any)
		if len(providers) != 1 || providers[0] != "uia" {
			t.Fatalf("providers = %+v", providers)
		}
		unavailable, _ := semantic["unavailable_providers"].([]any)
		if len(unavailable) != 1 || unavailable[0] != "cdp" {
			t.Fatalf("unavailable_providers = %+v", unavailable)
		}
	})

	t.Run("both-fail", func(t *testing.T) {
		s, uiaFake, cdpFake, _, _ := startComposeServer(t)
		uiaFake.setErr(errors.New("uia failed"))
		installComposeProfile(t, s, []string{"cdp", "uia"})
		cdpFake.server.Close()
		token := s.token(t, auth.ScopeObserve)
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
			composeObserveBody("task-partial-both", map[string]any{"frame": "none", "semantic": "auto"}), nil)
		if status != 200 || payload["semantic"] != nil {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		observers, _ := payload["observers"].([]any)
		if len(observers) != 1 || observers[0] != "pixel" {
			t.Fatalf("observers = %+v", observers)
		}
	})

	t.Run("unavailable-provider-not-called", func(t *testing.T) {
		s, uiaFake, _, _, _ := startComposeServer(t)
		uiaFake.setAvailable(false)
		installComposeProfile(t, s, []string{"cdp", "uia"})
		token := s.token(t, auth.ScopeObserve)
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
			composeObserveBody("task-unavailable-uia", map[string]any{"frame": "none", "semantic": "auto"}), nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		if observe, _ := uiaFake.counts(); observe != 0 {
			t.Fatalf("an unavailable provider must not be called: %d", observe)
		}
		semantic, _ := payload["semantic"].(map[string]any)
		unavailable, _ := semantic["unavailable_providers"].([]any)
		if len(unavailable) != 1 || unavailable[0] != "uia" {
			t.Fatalf("unavailable_providers = %+v", unavailable)
		}
	})
}

func TestComposeGenerationChangesFailClosed(t *testing.T) {
	cases := []struct {
		name     string
		mutate   func(*fakeServiceUIA, *fakeServiceCDP, *fakeDesktop)
		provider string
		reason   string
	}{
		{
			name: "uia-changed",
			mutate: func(uiaFake *fakeServiceUIA, _ *fakeServiceCDP, _ *fakeDesktop) {
				uiaFake.setGeneration("uia_g2")
			},
			provider: "uia",
			reason:   "semantic_generation_changed",
		},
		{
			name: "cdp-changed",
			mutate: func(_ *fakeServiceUIA, cdpFake *fakeServiceCDP, _ *fakeDesktop) {
				cdpFake.setLoaderID("L-main-2")
			},
			provider: "cdp",
			reason:   "semantic_generation_changed",
		},
		{
			name: "uia-unavailable",
			mutate: func(uiaFake *fakeServiceUIA, _ *fakeServiceCDP, _ *fakeDesktop) {
				uiaFake.setGenerationErr(uia.ErrUnavailable)
			},
			provider: "uia",
			reason:   "semantic_generation_unavailable",
		},
		{
			name: "cdp-unavailable",
			mutate: func(_ *fakeServiceUIA, cdpFake *fakeServiceCDP, _ *fakeDesktop) {
				cdpFake.server.Close()
			},
			provider: "cdp",
			reason:   "semantic_generation_unavailable",
		},
		{
			name: "window-closed",
			mutate: func(_ *fakeServiceUIA, _ *fakeServiceCDP, desktop *fakeDesktop) {
				desktop.mu.Lock()
				desktop.window.ID = 9999
				desktop.mu.Unlock()
			},
			provider: "",
			reason:   "window_closed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, uiaFake, cdpFake, desktop, input := startComposeServer(t)
			installComposeProfile(t, s, []string{"cdp", "uia"})
			token := s.token(t)
			status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
				composeObserveBody("task-gen-"+tc.name, map[string]any{"frame": "none", "semantic": "auto"}), nil)
			if status != 200 {
				t.Fatalf("observe = %d %+v", status, observed)
			}
			snapshotID := observed["snapshot_id"].(string)
			version := int64(observed["snapshot_version"].(float64))
			tc.mutate(uiaFake, cdpFake, desktop)
			status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token,
				actBody("9c1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-gen-"+tc.name, "task-gen:"+tc.name, snapshotID, version), nil)
			if status != http.StatusGone {
				t.Fatalf("act = %d %+v", status, receipt)
			}
			errorPayload, _ := receipt["error"].(map[string]any)
			details, _ := errorPayload["details"].(map[string]any)
			if errorPayload["code"] != "stale_snapshot" || details["reason"] != tc.reason {
				t.Fatalf("error = %+v", errorPayload)
			}
			if tc.provider != "" && details["provider"] != tc.provider {
				t.Fatalf("details.provider = %+v, want %s", details["provider"], tc.provider)
			}
			input.mu.Lock()
			clicks := input.clicks
			input.mu.Unlock()
			if clicks != 0 {
				t.Fatalf("a stale composed snapshot must not inject input: %d clicks", clicks)
			}
		})
	}
}

func TestComposeGenerationCheckPerContributorBudget(t *testing.T) {
	s, uiaFake, cdpFake, _, input := startComposeServer(t)
	installComposeProfile(t, s, []string{"uia", "cdp"})
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-gen-budget", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))

	// The first contributor intentionally consumes most of a shared 2s budget;
	// the second contributor must still get its own bounded check.
	uiaFake.setGenerationDelay(1500 * time.Millisecond)
	cdpFake.setFrameTreeDelay(1000 * time.Millisecond)

	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token,
		actBody(newUUID(), "task-gen-budget", "task-gen-budget:click", snapshotID, version), nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act with slow first contributor = %d %+v", status, receipt)
	}
	if _, generation := uiaFake.counts(); generation != 1 {
		t.Fatalf("UIA generation checks = %d", generation)
	}
	if _, _, ws := cdpFake.counts(); ws < 2 {
		t.Fatalf("CDP generation check should have run after a slow UIA check: ws=%d", ws)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 1 {
		t.Fatalf("clicks = %d", clicks)
	}
}

func TestComposeUnchangedSnapshotActSucceeds(t *testing.T) {
	s, _, cdpFake, _, input := startComposeServer(t)
	installComposeProfile(t, s, []string{"uia", "cdp"})
	token := s.token(t)
	status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-compose-ok", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, observed)
	}
	snapshotID := observed["snapshot_id"].(string)
	version := int64(observed["snapshot_version"].(float64))
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token,
		actBody("ac1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-compose-ok", "task-compose-ok:click", snapshotID, version), nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 1 {
		t.Fatalf("clicks = %d", clicks)
	}
	if _, _, ws := cdpFake.counts(); ws < 2 {
		t.Fatalf("both observe and generation checks should have used CDP: ws=%d", ws)
	}
}

type manualClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) Advance(duration time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(duration)
	c.mu.Unlock()
}

func TestComposeGeometryAndTTLAreStaleBeforeInput(t *testing.T) {
	t.Run("geometry-changed", func(t *testing.T) {
		s, _, _, desktop, input := startComposeServer(t)
		installComposeProfile(t, s, []string{"cdp", "uia"})
		token := s.token(t)
		status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
			composeObserveBody("task-geom", map[string]any{"frame": "none", "semantic": "auto"}), nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, observed)
		}
		snapshotID := observed["snapshot_id"].(string)
		version := int64(observed["snapshot_version"].(float64))
		desktop.mu.Lock()
		desktop.window.Bounds.X++
		desktop.mu.Unlock()
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token,
			actBody("bc1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-geom", "task-geom:click", snapshotID, version), nil)
		if status != http.StatusGone {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		errorPayload, _ := receipt["error"].(map[string]any)
		details, _ := errorPayload["details"].(map[string]any)
		if details["reason"] != "geometry_changed" {
			t.Fatalf("reason = %+v", details)
		}
		input.mu.Lock()
		clicks := input.clicks
		input.mu.Unlock()
		if clicks != 0 {
			t.Fatalf("geometry change must not inject input: %d clicks", clicks)
		}
	})

	t.Run("snapshot-ttl", func(t *testing.T) {
		clock := &manualClock{now: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
		uiaFake := newFakeServiceUIA()
		cdpFake := newFakeServiceCDP(t)
		desktop := newFakeDesktop()
		desktop.window.Exe = `C:\Apps\chrome.exe`
		desktop.window.Title = "Example App - Chrome"
		input := newFakeInput(desktop)
		s := startTestServer(t, func(config *Config) {
			config.Desktop = desktop
			config.Input = input
			config.UIA = uia.Config{Source: uiaFake}
			config.CDP = cdp.Config{Endpoint: cdpFake.endpoint()}
			config.Now = clock.Now
		})
		installComposeProfile(t, s, []string{"cdp", "uia"})
		token := s.token(t)
		status, observed, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
			composeObserveBody("task-ttl", map[string]any{"frame": "none", "semantic": "auto"}), nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, observed)
		}
		snapshotID := observed["snapshot_id"].(string)
		version := int64(observed["snapshot_version"].(float64))
		clock.Advance(31 * time.Second)
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token,
			actBody("cc1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-ttl", "task-ttl:click", snapshotID, version), nil)
		if status != http.StatusGone {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		errorPayload, _ := receipt["error"].(map[string]any)
		details, _ := errorPayload["details"].(map[string]any)
		if details["reason"] != "snapshot_expired" {
			t.Fatalf("reason = %+v", details)
		}
		input.mu.Lock()
		clicks := input.clicks
		input.mu.Unlock()
		if clicks != 0 {
			t.Fatalf("an expired snapshot must not inject input: %d clicks", clicks)
		}
	})
}

func TestComposeReobserveAfterGenerationChange(t *testing.T) {
	s, uiaFake, _, _, input := startComposeServer(t)
	installComposeProfile(t, s, []string{"uia", "cdp"})
	token := s.token(t)
	status, first, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-reobserve", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, first)
	}
	firstID := first["snapshot_id"].(string)
	firstVersion := int64(first["snapshot_version"].(float64))

	uiaFake.mu.Lock()
	uiaFake.tree.Generation = "uia_g2"
	uiaFake.mu.Unlock()
	uiaFake.setGeneration("uia_g2")

	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token,
		actBody("dc1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-reobserve", "task-reobserve:old", firstID, firstVersion), nil)
	if status != http.StatusGone {
		t.Fatalf("act on the old snapshot = %d %+v", status, receipt)
	}

	status, second, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-reobserve", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("re-observe = %d %+v", status, second)
	}
	secondID := second["snapshot_id"].(string)
	secondVersion := int64(second["snapshot_version"].(float64))
	if secondID == firstID {
		t.Fatal("re-observe must mint a new snapshot id")
	}
	status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token,
		actBody("ec1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-reobserve", "task-reobserve:new", secondID, secondVersion), nil)
	if status != 200 || receipt["ok"] != true {
		t.Fatalf("act on the new snapshot = %d %+v", status, receipt)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 1 {
		t.Fatalf("clicks = %d", clicks)
	}
}

func TestComposeNegativeProvidersAreNeverCalled(t *testing.T) {
	run := func(t *testing.T, mutate func(*Config), desktopExe, appExe string, options map[string]any, profileObserve []string) (*testServer, string, map[string]any, *fakeServiceUIA, *fakeServiceCDP) {
		t.Helper()
		uiaFake := newFakeServiceUIA()
		cdpFake := newFakeServiceCDP(t)
		desktop := newFakeDesktop()
		desktop.window.Exe = desktopExe
		desktop.window.Title = "Example App - Chrome"
		input := newFakeInput(desktop)
		s := startTestServer(t, func(config *Config) {
			config.Desktop = desktop
			config.Input = input
			config.UIA = uia.Config{Source: uiaFake}
			config.CDP = cdp.Config{Endpoint: cdpFake.endpoint()}
			if mutate != nil {
				mutate(config)
			}
		})
		if profileObserve != nil {
			registry := s.server.Registry()
			if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
				ID:      "negative",
				Match:   profile.Match{Exe: []string{appExe}},
				Observe: profileObserve,
				Act:     []string{"desk_input"},
			}, registry.CurrentRevision(), "test", "", false); err != nil {
				t.Fatal(err)
			}
		}
		body := observeBody("task-negative")
		body["app"] = map[string]any{"exe": appExe}
		if options != nil {
			body["options"] = options
		}
		token := s.token(t)
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		return s, token, payload, uiaFake, cdpFake
	}
	act := func(t *testing.T, s *testServer, token, name string, observed map[string]any) {
		t.Helper()
		snapshotID := observed["snapshot_id"].(string)
		version := int64(observed["snapshot_version"].(float64))
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token,
			actBody(newUUID(), "task-negative-"+name, "task-negative:"+name, snapshotID, version), nil)
		if status != 200 || receipt["ok"] != true {
			t.Fatalf("act %s = %d %+v", name, status, receipt)
		}
	}
	assertZero := func(t *testing.T, label string, uiaFake *fakeServiceUIA, cdpFake *fakeServiceCDP) {
		t.Helper()
		if observe, generation := uiaFake.counts(); observe != 0 || generation != 0 {
			t.Fatalf("%s touched UIA: observe=%d generation=%d", label, observe, generation)
		}
		if version, list, ws := cdpFake.counts(); version != 0 || list != 0 || ws != 0 {
			t.Fatalf("%s touched CDP: version=%d list=%d ws=%d", label, version, list, ws)
		}
	}

	t.Run("default", func(t *testing.T) {
		s, token, observed, uiaFake, cdpFake := run(t, nil, `C:\Apps\Unknown.exe`, "Unknown.exe", nil, nil)
		assertZero(t, "default observe", uiaFake, cdpFake)
		act(t, s, token, "default", observed)
		assertZero(t, "default act", uiaFake, cdpFake)
	})

	t.Run("wechat", func(t *testing.T) {
		s, token, observed, uiaFake, cdpFake := run(t, nil, `C:\Apps\WeChat.exe`, "WeChat.exe", nil, []string{"pixel"})
		assertZero(t, "WeChat observe", uiaFake, cdpFake)
		act(t, s, token, "wechat", observed)
		assertZero(t, "WeChat act", uiaFake, cdpFake)
	})

	t.Run("semantic-none", func(t *testing.T) {
		s, token, observed, uiaFake, cdpFake := run(t, nil, `C:\Apps\chrome.exe`, "chrome.exe",
			map[string]any{"frame": "none", "semantic": "none"}, []string{"cdp", "uia"})
		assertZero(t, "semantic=none observe", uiaFake, cdpFake)
		act(t, s, token, "semantic-none", observed)
		assertZero(t, "semantic=none act", uiaFake, cdpFake)
	})

	t.Run("only-declared-provider-runs", func(t *testing.T) {
		s, token, observed, uiaFake, cdpFake := run(t, nil, `C:\Apps\chrome.exe`, "chrome.exe", nil, []string{"cdp"})
		if observe, generation := uiaFake.counts(); observe != 0 || generation != 0 {
			t.Fatalf("CDP-only profile touched UIA: observe=%d generation=%d", observe, generation)
		}
		if _, list, _ := cdpFake.counts(); list == 0 {
			t.Fatal("the declared CDP provider should run")
		}
		act(t, s, token, "cdp-only", observed)
		if observe, generation := uiaFake.counts(); observe != 0 || generation != 0 {
			t.Fatalf("CDP-only act touched UIA: observe=%d generation=%d", observe, generation)
		}
	})

	t.Run("only-uia-declared", func(t *testing.T) {
		s, token, observed, uiaFake, cdpFake := run(t, nil, `C:\Apps\chrome.exe`, "chrome.exe", nil, []string{"uia"})
		if observe, _ := uiaFake.counts(); observe == 0 {
			t.Fatal("the declared UIA provider should run")
		}
		if version, list, ws := cdpFake.counts(); version != 0 || list != 0 || ws != 0 {
			t.Fatalf("UIA-only profile touched CDP: version=%d list=%d ws=%d", version, list, ws)
		}
		act(t, s, token, "uia-only", observed)
		if version, list, ws := cdpFake.counts(); version != 0 || list != 0 || ws != 0 {
			t.Fatalf("UIA-only act touched CDP: version=%d list=%d ws=%d", version, list, ws)
		}
	})
}

func TestComposeRefAttributionAndCrossSnapshotStale(t *testing.T) {
	s, _, _, _, input := startComposeServer(t)
	installComposeProfile(t, s, []string{"cdp", "uia"})
	token := s.token(t)
	status, first, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-ref", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, first)
	}
	firstID := first["snapshot_id"].(string)
	firstVersion := int64(first["snapshot_version"].(float64))

	body := actBody("fc1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-ref", "task-ref:cdp", firstID, firstVersion)
	action := body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": firstID + ":cdp:e1"}
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	details, _ := errorPayload["details"].(map[string]any)
	if details["provider"] != "cdp" {
		t.Fatalf("ref attribution = %+v", details)
	}

	body = actBody("0d1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-ref", "task-ref:uia", firstID, firstVersion)
	action = body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": firstID + ":uia:e1"}
	status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
		t.Fatalf("act = %d %+v", status, receipt)
	}
	errorPayload, _ = receipt["error"].(map[string]any)
	details, _ = errorPayload["details"].(map[string]any)
	if details["provider"] != "uia" {
		t.Fatalf("ref attribution = %+v", details)
	}

	status, second, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-ref", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("second observe = %d %+v", status, second)
	}
	secondID := second["snapshot_id"].(string)
	secondVersion := int64(second["snapshot_version"].(float64))
	body = actBody("1d1f6d2c-5b7e-5a6d-8c1d-3e2f4a5b6c7d", "task-ref", "task-ref:stale", secondID, secondVersion)
	action = body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": firstID + ":cdp:e1"}
	status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone {
		t.Fatalf("cross-snapshot act = %d %+v", status, receipt)
	}
	errorPayload, _ = receipt["error"].(map[string]any)
	details, _ = errorPayload["details"].(map[string]any)
	if details["reason"] != "stale_ref" {
		t.Fatalf("cross-snapshot reason = %+v", details)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 0 {
		t.Fatalf("ref-only actions must not inject input: %d clicks", clicks)
	}
}

func TestComposeRefBackendAttribution(t *testing.T) {
	observe := func(t *testing.T, s *testServer, token, task string) (string, int64) {
		t.Helper()
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
			composeObserveBody(task, map[string]any{"frame": "none", "semantic": "auto"}), nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		return payload["snapshot_id"].(string), int64(payload["snapshot_version"].(float64))
	}

	t.Run("cdp-set-value", func(t *testing.T) {
		s, _, _, _, input := startComposeServer(t)
		installComposeProfileWithAct(t, s, []string{"cdp", "uia"}, []string{"desk_input"})
		token := s.token(t)
		snapshotID, version := observe(t, s, token, "task-ref-backend-cdp-set")
		body := actBody(newUUID(), "task-ref-backend-cdp-set", "task-ref-backend-cdp-set:set", snapshotID, version)
		action := body["action"].(map[string]any)
		action["type"] = "set_value"
		action["text"] = "hello"
		action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":cdp:e1"}
		delete(action, "expectation")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		errorPayload, _ := receipt["error"].(map[string]any)
		details, _ := errorPayload["details"].(map[string]any)
		if details["provider"] != "cdp" {
			t.Fatalf("cdp ref attribution = %+v", details)
		}
		input.mu.Lock()
		clicks := input.clicks
		input.mu.Unlock()
		if clicks != 0 {
			t.Fatalf("ref attribution failure must not inject input: %d", clicks)
		}

		// invoke uses the same uia_pattern requirement; attribution must still
		// follow the CDP ref, not the action type.
		body = actBody(newUUID(), "task-ref-backend-cdp-set", "task-ref-backend-cdp-set:invoke", snapshotID, version)
		action = body["action"].(map[string]any)
		action["type"] = "invoke"
		action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":cdp:e1"}
		delete(action, "expectation")
		status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("invoke act = %d %+v", status, receipt)
		}
		errorPayload, _ = receipt["error"].(map[string]any)
		details, _ = errorPayload["details"].(map[string]any)
		if details["provider"] != "cdp" {
			t.Fatalf("cdp invoke ref attribution = %+v", details)
		}
	})

	t.Run("cdp-click-without-desk-input", func(t *testing.T) {
		s, _, _, _, _ := startComposeServer(t)
		installComposeProfileWithAct(t, s, []string{"cdp", "uia"}, []string{"desk_macro"})
		token := s.token(t)
		snapshotID, version := observe(t, s, token, "task-ref-backend-cdp-click")
		body := actBody(newUUID(), "task-ref-backend-cdp-click", "task-ref-backend-cdp-click:click", snapshotID, version)
		action := body["action"].(map[string]any)
		action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":cdp:e1"}
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		errorPayload, _ := receipt["error"].(map[string]any)
		details, _ := errorPayload["details"].(map[string]any)
		if details["provider"] != "cdp" {
			t.Fatalf("cdp ref attribution without desk_input = %+v", details)
		}
	})

	t.Run("uia-set-value", func(t *testing.T) {
		s, _, _, _, _ := startComposeServer(t)
		installComposeProfileWithAct(t, s, []string{"cdp", "uia"}, []string{"desk_input"})
		token := s.token(t)
		snapshotID, version := observe(t, s, token, "task-ref-backend-uia-set")
		body := actBody(newUUID(), "task-ref-backend-uia-set", "task-ref-backend-uia-set:set", snapshotID, version)
		action := body["action"].(map[string]any)
		action["type"] = "set_value"
		action["text"] = "hello"
		action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":uia:e1"}
		delete(action, "expectation")
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		errorPayload, _ := receipt["error"].(map[string]any)
		details, _ := errorPayload["details"].(map[string]any)
		if details["provider"] != "uia" {
			t.Fatalf("uia ref attribution = %+v", details)
		}
	})

	t.Run("uia-click-without-desk-input", func(t *testing.T) {
		s, _, _, _, _ := startComposeServer(t)
		installComposeProfileWithAct(t, s, []string{"cdp", "uia"}, []string{"desk_macro"})
		token := s.token(t)
		snapshotID, version := observe(t, s, token, "task-ref-backend-uia-click")
		body := actBody(newUUID(), "task-ref-backend-uia-click", "task-ref-backend-uia-click:click", snapshotID, version)
		action := body["action"].(map[string]any)
		action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":uia:e1"}
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		errorPayload, _ := receipt["error"].(map[string]any)
		details, _ := errorPayload["details"].(map[string]any)
		if details["provider"] != "uia" {
			t.Fatalf("uia ref attribution without desk_input = %+v", details)
		}
	})

	t.Run("explicit-uia-pattern-for-cdp-ref", func(t *testing.T) {
		s, _, _, _, _ := startComposeServer(t)
		installComposeProfileWithAct(t, s, []string{"cdp", "uia"}, []string{"desk_input", "uia_pattern"})
		token := s.token(t)
		snapshotID, version := observe(t, s, token, "task-ref-explicit-uia")
		body := actBody(newUUID(), "task-ref-explicit-uia", "task-ref-explicit-uia:click", snapshotID, version)
		body["backend"] = "uia_pattern"
		action := body["action"].(map[string]any)
		action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":cdp:e1"}
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		errorPayload, _ := receipt["error"].(map[string]any)
		details, _ := errorPayload["details"].(map[string]any)
		if details["provider"] != "cdp" {
			t.Fatalf("explicit backend ref attribution = %+v", details)
		}
	})

	t.Run("explicit-cdp-for-uia-ref", func(t *testing.T) {
		s, _, _, _, _ := startComposeServer(t)
		installComposeProfileWithAct(t, s, []string{"cdp", "uia"}, []string{"desk_input", "cdp"})
		token := s.token(t)
		snapshotID, version := observe(t, s, token, "task-ref-explicit-cdp")
		body := actBody(newUUID(), "task-ref-explicit-cdp", "task-ref-explicit-cdp:click", snapshotID, version)
		body["backend"] = "cdp"
		action := body["action"].(map[string]any)
		action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":uia:e1"}
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		errorPayload, _ := receipt["error"].(map[string]any)
		details, _ := errorPayload["details"].(map[string]any)
		if details["provider"] != "uia" {
			t.Fatalf("explicit backend ref attribution = %+v", details)
		}
	})

	t.Run("explicit-cdp-not-in-chain-for-cdp-ref", func(t *testing.T) {
		s, _, _, _, _ := startComposeServer(t)
		installComposeProfileWithAct(t, s, []string{"cdp", "uia"}, []string{"desk_input"})
		token := s.token(t)
		snapshotID, version := observe(t, s, token, "task-ref-explicit-missing")
		body := actBody(newUUID(), "task-ref-explicit-missing", "task-ref-explicit-missing:click", snapshotID, version)
		body["backend"] = "cdp"
		action := body["action"].(map[string]any)
		action["target"] = map[string]any{"kind": "ref", "ref": snapshotID + ":cdp:e1"}
		status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
		if status != http.StatusForbidden || errorCode(receipt) != "backend_not_allowed" {
			t.Fatalf("act = %d %+v", status, receipt)
		}
		errorPayload, _ := receipt["error"].(map[string]any)
		details, _ := errorPayload["details"].(map[string]any)
		if details["provider"] != "cdp" || details["backend"] != "cdp" {
			t.Fatalf("explicit backend-not-allowed attribution = %+v", details)
		}
	})
}

func TestComposeRefGeometryAndReanchorBehavior(t *testing.T) {
	s, _, _, desktop, input := startComposeServer(t)
	installComposeProfile(t, s, []string{"cdp", "uia"})
	token := s.token(t)
	status, first, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-ref-geometry", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("observe = %d %+v", status, first)
	}
	firstID := first["snapshot_id"].(string)
	firstVersion := int64(first["snapshot_version"].(float64))

	desktop.mu.Lock()
	desktop.window.Bounds.X++
	desktop.mu.Unlock()
	body := actBody(newUUID(), "task-ref-geometry", "task-ref-geometry:ref", firstID, firstVersion)
	action := body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": firstID + ":cdp:e1"}
	status, receipt, _ := s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	// A ref action is rejected by the unimplemented semantic backend before the
	// geometry gate, so this is a 400 rather than a 410; no input is injected.
	if status != http.StatusBadRequest || errorCode(receipt) != "unsupported_capability" {
		t.Fatalf("ref act after geometry change = %d %+v", status, receipt)
	}
	errorPayload, _ := receipt["error"].(map[string]any)
	details, _ := errorPayload["details"].(map[string]any)
	if details["provider"] != "cdp" {
		t.Fatalf("ref attribution after geometry change = %+v", details)
	}

	status, second, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token,
		composeObserveBody("task-ref-geometry", map[string]any{"frame": "none", "semantic": "auto"}), nil)
	if status != 200 {
		t.Fatalf("re-observe = %d %+v", status, second)
	}
	secondID := second["snapshot_id"].(string)
	secondVersion := int64(second["snapshot_version"].(float64))
	body = actBody(newUUID(), "task-ref-geometry", "task-ref-geometry:stale", secondID, secondVersion)
	action = body["action"].(map[string]any)
	action["target"] = map[string]any{"kind": "ref", "ref": firstID + ":cdp:e1"}
	status, receipt, _ = s.request(t, http.MethodPost, "/cu/v1/act", token, body, nil)
	if status != http.StatusGone {
		t.Fatalf("old ref on a new snapshot = %d %+v", status, receipt)
	}
	errorPayload, _ = receipt["error"].(map[string]any)
	details, _ = errorPayload["details"].(map[string]any)
	if details["reason"] != "stale_ref" {
		t.Fatalf("old ref reason = %+v", details)
	}
	input.mu.Lock()
	clicks := input.clicks
	input.mu.Unlock()
	if clicks != 0 {
		t.Fatalf("ref-only actions must not inject input: %d", clicks)
	}
}

func TestComposeSnapshotStoreEnforcesSemanticBudget(t *testing.T) {
	fixed := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := newSnapshotStore(func() time.Time { return fixed }, 5000)
	for index := 0; index < 6; index++ {
		semantic := newComposedSemantic([]semanticPart{
			{Provider: "cdp", RefPrefix: "snap-cdp:", CDP: &cdp.Snapshot{
				Provider: "cdp", SnapshotID: "snap-budget",
				Elements: []cdp.Element{{Ref: strings.Repeat("a", 500), Role: "button", Name: "Submit"}},
			}},
			{Provider: "uia", RefPrefix: "snap-uia:", UIA: &uia.Snapshot{
				Provider: "uia", SnapshotID: "snap-budget",
				Elements: []uia.Element{{Ref: strings.Repeat("b", 500), Role: "edit", Name: "Text"}},
			}},
		}, nil, nil)
		store.add(&snapshotRecord{
			ID:        "snap-budget-" + string(rune('a'+index)),
			CreatedAt: fixed,
			Semantic:  semantic,
		})
	}
	if store.semanticBytes > 5000 {
		t.Fatalf("composed semantic bytes = %d, budget 5000", store.semanticBytes)
	}
	if _, ok := store.get("snap-budget-a"); ok {
		t.Fatal("the oldest composed snapshot must be evicted")
	}
	if _, ok := store.get("snap-budget-f"); !ok {
		t.Fatal("the newest composed snapshot must be retained")
	}
}

func TestComposeResponseBudgetFullDrop(t *testing.T) {
	uiaSnapshot := &uia.Snapshot{
		Provider: "uia", SnapshotID: "snap-drop", Complete: true, NodesObserved: 1,
		Root: &uia.RootNode{Ref: "snap-drop:uia:e0", Role: "window", Name: "Demo"},
	}
	cdpSnapshot := &cdp.Snapshot{
		Provider: "cdp", SnapshotID: "snap-drop", Complete: true, NodesObserved: 1,
		Root: &cdp.RootNode{Ref: "snap-drop:cdp:e0", Role: "document", Name: "Demo"},
	}
	semantic := newComposedSemantic([]semanticPart{
		{Provider: "uia", RefPrefix: "snap-drop:uia:", UIA: uiaSnapshot},
		{Provider: "cdp", RefPrefix: "snap-drop:cdp:", CDP: cdpSnapshot},
	}, nil, nil)
	record := &snapshotRecord{
		Observers: []string{"pixel", "uia", "cdp"},
		Semantic:  semantic,
		Generations: []semanticGeneration{
			{Provider: "uia", UIA: uiaSnapshot.Handle},
			{Provider: "cdp", CDP: cdpSnapshot.Handle},
		},
	}
	payload := map[string]any{
		"ok":        true,
		"observers": record.Observers,
		"semantic":  semanticWire(record.Semantic),
	}
	base, err := json.Marshal(map[string]any{"ok": true, "observers": record.Observers, "semantic": nil})
	if err != nil {
		t.Fatal(err)
	}
	limit := len(base) + 16
	body, ok := boundObservePayload(payload, record, limit)
	if !ok {
		t.Fatalf("base response should fit the %d-byte limit", limit)
	}
	if len(body) > limit {
		t.Fatalf("response = %d bytes, limit %d", len(body), limit)
	}
	decoded := map[string]any{}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["semantic"] != nil {
		t.Fatalf("semantic should be dropped when it cannot fit: %+v", decoded["semantic"])
	}
	observers, _ := decoded["observers"].([]any)
	if len(observers) != 1 || observers[0] != "pixel" {
		t.Fatalf("observers = %+v", observers)
	}
	if record.Semantic != nil || record.Generations != nil {
		t.Fatalf("semantic/generations must be cleared after a full drop: %+v %+v", record.Semantic, record.Generations)
	}
}

func TestComposeSnapshotStoreDefaultBudget(t *testing.T) {
	store := newSnapshotStore(func() time.Time { return time.Now() }, 0)
	if store.semanticBudget != defaultSemanticMemoryBudget {
		t.Fatalf("default semantic budget = %d, want %d", store.semanticBudget, defaultSemanticMemoryBudget)
	}
	if defaultSemanticMemoryBudget != 64<<20 {
		t.Fatalf("default semantic budget = %d, want 64 MiB", defaultSemanticMemoryBudget)
	}
}

func TestComposeResponseBudgetTrimsMergedSemantic(t *testing.T) {
	uiaFake := newFakeServiceUIA()
	cdpFake := newFakeServiceCDP(t)
	cdpFake.setEvalShape(120, "Submit")
	desktop := newFakeDesktop()
	desktop.window.Exe = `C:\Apps\chrome.exe`
	desktop.window.Title = "Example App - Chrome"
	input := newFakeInput(desktop)
	const limit = 12 << 10
	s := startTestServer(t, func(config *Config) {
		config.Desktop = desktop
		config.Input = input
		config.UIA = uia.Config{Source: uiaFake}
		config.CDP = cdp.Config{Endpoint: cdpFake.endpoint()}
		config.MaxObserveResponseBytes = limit
	})
	installComposeProfile(t, s, []string{"uia", "cdp"})
	token := s.token(t, auth.ScopeObserve)
	body := composeObserveBody("task-compose-budget", map[string]any{"frame": "none", "semantic": "auto"})
	encoded, _ := json.Marshal(body)
	request, _ := http.NewRequest(http.MethodPost, s.base+"/cu/v1/observe", bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Desk-CU-Contract", "1")
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := (&http.Client{Timeout: 5 * time.Second}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, _ := io.ReadAll(response.Body)
	if response.StatusCode != 200 {
		t.Fatalf("observe = %d %s", response.StatusCode, raw)
	}
	if len(raw) > limit {
		t.Fatalf("observe response = %d bytes, limit %d", len(raw), limit)
	}
	payload := map[string]any{}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	semantic, _ := payload["semantic"].(map[string]any)
	if semantic == nil || semantic["any_truncated"] != true {
		t.Fatalf("composed semantic must be trimmed and set any_truncated: %+v", semantic)
	}
	if semantic["provider"] != "uia" || semantic["composed"] != true {
		t.Fatalf("semantic provider/composed = %+v", semantic["provider"])
	}
	allElements, _ := semantic["all_elements"].([]any)
	if len(allElements) >= 122 {
		t.Fatalf("composed all_elements were not trimmed: %d", len(allElements))
	}
}
