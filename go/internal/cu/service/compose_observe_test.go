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
	id := "mixed-" + strings.Join(observe, "-")
	registry := s.server.Registry()
	if _, _, _, err := registry.UpsertApp(profile.AppProfileDraft{
		ID:      id,
		Match:   profile.Match{Exe: []string{"chrome.exe"}},
		Observe: observe,
		Act:     []string{"desk_input"},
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
		if semantic["provider"] != "composed" || semantic["complete"] != true || semantic["truncated"] != false {
			t.Fatalf("semantic header = %+v", semantic)
		}
		if semantic["nodes_observed"] != float64(7) {
			t.Fatalf("nodes_observed = %+v", semantic["nodes_observed"])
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
		providers, _ := semantic["providers"].([]any)
		if len(providers) != 1 || providers[0] != "cdp" {
			t.Fatalf("providers = %+v", providers)
		}
		unavailable, _ := semantic["unavailable_providers"].([]any)
		if len(unavailable) != 1 || unavailable[0] != "uia" {
			t.Fatalf("unavailable_providers = %+v", unavailable)
		}
		if semantic["complete"] != false {
			t.Fatalf("partial semantic must be complete=false: %+v", semantic)
		}
		elements, _ := semantic["elements"].([]any)
		for _, raw := range elements {
			element, _ := raw.(map[string]any)
			if element["source"] != "cdp" {
				t.Fatalf("partial semantic leaked a non-contributor element: %+v", element)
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
	run := func(t *testing.T, mutate func(*Config), desktopExe, appExe string, options map[string]any, profileObserve []string) (*fakeServiceUIA, *fakeServiceCDP) {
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
		token := s.token(t, auth.ScopeObserve)
		status, payload, _ := s.request(t, http.MethodPost, "/cu/v1/observe", token, body, nil)
		if status != 200 {
			t.Fatalf("observe = %d %+v", status, payload)
		}
		return uiaFake, cdpFake
	}

	t.Run("default", func(t *testing.T) {
		uiaFake, cdpFake := run(t, nil, `C:\Apps\Unknown.exe`, "Unknown.exe", nil, nil)
		if observe, generation := uiaFake.counts(); observe != 0 || generation != 0 {
			t.Fatalf("default profile touched UIA: observe=%d generation=%d", observe, generation)
		}
		if version, list, ws := cdpFake.counts(); version != 0 || list != 0 || ws != 0 {
			t.Fatalf("default profile touched CDP: version=%d list=%d ws=%d", version, list, ws)
		}
	})

	t.Run("wechat", func(t *testing.T) {
		uiaFake, cdpFake := run(t, nil, `C:\Apps\WeChat.exe`, "WeChat.exe", nil, []string{"pixel"})
		if observe, generation := uiaFake.counts(); observe != 0 || generation != 0 {
			t.Fatalf("WeChat profile touched UIA: observe=%d generation=%d", observe, generation)
		}
		if version, list, ws := cdpFake.counts(); version != 0 || list != 0 || ws != 0 {
			t.Fatalf("WeChat profile touched CDP: version=%d list=%d ws=%d", version, list, ws)
		}
	})

	t.Run("semantic-none", func(t *testing.T) {
		uiaFake, cdpFake := run(t, nil, `C:\Apps\chrome.exe`, "chrome.exe",
			map[string]any{"frame": "none", "semantic": "none"}, []string{"cdp", "uia"})
		if observe, generation := uiaFake.counts(); observe != 0 || generation != 0 {
			t.Fatalf("semantic=none touched UIA: observe=%d generation=%d", observe, generation)
		}
		if version, list, ws := cdpFake.counts(); version != 0 || list != 0 || ws != 0 {
			t.Fatalf("semantic=none touched CDP: version=%d list=%d ws=%d", version, list, ws)
		}
	})

	t.Run("only-declared-provider-runs", func(t *testing.T) {
		uiaFake, cdpFake := run(t, nil, `C:\Apps\chrome.exe`, "chrome.exe", nil, []string{"cdp"})
		if observe, generation := uiaFake.counts(); observe != 0 || generation != 0 {
			t.Fatalf("CDP-only profile touched UIA: observe=%d generation=%d", observe, generation)
		}
		if _, list, _ := cdpFake.counts(); list == 0 {
			t.Fatal("the declared CDP provider should run")
		}
	})

	t.Run("only-uia-declared", func(t *testing.T) {
		uiaFake, cdpFake := run(t, nil, `C:\Apps\chrome.exe`, "chrome.exe", nil, []string{"uia"})
		if observe, _ := uiaFake.counts(); observe == 0 {
			t.Fatal("the declared UIA provider should run")
		}
		if version, list, ws := cdpFake.counts(); version != 0 || list != 0 || ws != 0 {
			t.Fatalf("UIA-only profile touched CDP: version=%d list=%d ws=%d", version, list, ws)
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

func TestComposeSnapshotStoreEnforcesSemanticBudget(t *testing.T) {
	fixed := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	store := newSnapshotStore(func() time.Time { return fixed }, 3000)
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
	if store.semanticBytes > 3000 {
		t.Fatalf("composed semantic bytes = %d, budget 3000", store.semanticBytes)
	}
	if _, ok := store.get("snap-budget-a"); ok {
		t.Fatal("the oldest composed snapshot must be evicted")
	}
	if _, ok := store.get("snap-budget-f"); !ok {
		t.Fatal("the newest composed snapshot must be retained")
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
	if semantic == nil || semantic["truncated"] != true {
		t.Fatalf("composed semantic must be trimmed and marked truncated: %+v", semantic)
	}
	if semantic["provider"] != "composed" {
		t.Fatalf("semantic provider = %+v", semantic["provider"])
	}
	elements, _ := semantic["elements"].([]any)
	if len(elements) >= 122 {
		t.Fatalf("composed semantic elements were not trimmed: %d", len(elements))
	}
}
