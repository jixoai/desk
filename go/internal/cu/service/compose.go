package service

import (
	"context"
	"errors"
	"sync"

	"github.com/jixoai/desk/go/internal/cu/cdp"
	"github.com/jixoai/desk/go/internal/cu/desktop"
	"github.com/jixoai/desk/go/internal/cu/profile"
	"github.com/jixoai/desk/go/internal/cu/uia"
)

var (
	errSemanticProviderUnavailable = errors.New("semantic provider is unavailable")
	errNodeBudgetSkipped           = errors.New("semantic provider skipped by the node budget")
)

// declaredSemanticProviders returns the semantic providers a matched Profile
// enables, in observe-chain declaration order. Providers that are not declared
// are never inspected, so a default/WeChat/unmatched Profile cannot trigger a
// CDP socket or a UIA/COM call.
func declaredSemanticProviders(chain []string) []string {
	out := make([]string, 0, 2)
	seen := map[string]bool{}
	for _, name := range chain {
		if name != profile.ObserveCDP && name != profile.ObserveUIA {
			continue
		}
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// splitSemanticNodeBudget divides options.max_nodes across every declared
// semantic provider. Root nodes count against the same budget. A provider that
// receives a zero budget is not observed at all (recorded as skipped) so the
// snapshot's total node count never exceeds the requested cap.
func splitSemanticNodeBudget(total, providers int) []int {
	budgets := make([]int, providers)
	if providers <= 0 {
		return budgets
	}
	if total < 1 {
		total = 1
	}
	base := total / providers
	extra := total % providers
	for index := range budgets {
		budgets[index] = base
		if index < extra {
			budgets[index]++
		}
	}
	return budgets
}

type semanticObservation struct {
	provider string
	cdp      *cdp.Snapshot
	uia      *uia.Snapshot
	err      error
}

func (r semanticObservation) snapshot() *semanticPart {
	switch {
	case r.cdp != nil:
		return &semanticPart{
			Provider:   profile.ObserveCDP,
			RefPrefix:  r.cdp.RefPrefix,
			Generation: r.cdp.Generation,
			CDP:        r.cdp,
		}
	case r.uia != nil:
		return &semanticPart{
			Provider:   profile.ObserveUIA,
			RefPrefix:  r.uia.RefPrefix,
			Generation: r.uia.Generation,
			UIA:        r.uia,
		}
	default:
		return nil
	}
}

// observeSemanticProviders runs the declared semantic providers in parallel
// under one shared budget, then merges the successful results in declaration
// order. A provider failure degrades that provider only: the successful
// provider's payload is still returned, marked partial (complete=false) and
// attributed through unavailable_providers. If every provider fails the result
// is semantic=null, matching the frozen contract.
func (s *Server) observeSemanticProviders(
	ctx context.Context,
	chain []string,
	snapshotID string,
	target desktop.Window,
	captureBounds desktop.Rect,
	app *observeApp,
	maxNodes int,
) (*semanticSnapshot, []semanticGeneration, []string) {
	declared := declaredSemanticProviders(chain)
	if len(declared) == 0 {
		return nil, nil, nil
	}

	if len(declared) == 1 {
		provider := declared[0]
		observeCtx, cancel := context.WithTimeout(ctx, semanticObservationTimeout)
		defer cancel()
		snapshot, err := s.observeOneSemantic(observeCtx, provider, snapshotID, snapshotID, target, captureBounds, app, maxNodes)
		if err != nil {
			s.logSemanticFailure(provider, err)
			return nil, nil, nil
		}
		switch {
		case snapshot.cdp != nil:
			return semanticFromCDP(snapshot.cdp),
				[]semanticGeneration{{Provider: profile.ObserveCDP, CDP: snapshot.cdp.Handle}},
				[]string{profile.ObserveCDP}
		case snapshot.uia != nil:
			return semanticFromUIA(snapshot.uia),
				[]semanticGeneration{{Provider: profile.ObserveUIA, UIA: snapshot.uia.Handle}},
				[]string{profile.ObserveUIA}
		default:
			return nil, nil, nil
		}
	}

	budgets := splitSemanticNodeBudget(maxNodes, len(declared))
	results := make([]semanticObservation, len(declared))
	observeCtx, cancel := context.WithTimeout(ctx, semanticObservationTimeout)
	defer cancel()

	var wait sync.WaitGroup
	for index, provider := range declared {
		results[index].provider = provider
		if budgets[index] < 1 {
			// The total node budget cannot give this provider even one root.
			results[index].err = errNodeBudgetSkipped
			continue
		}
		if !s.semanticProviderAvailable(provider) {
			results[index].err = errSemanticProviderUnavailable
			continue
		}
		namespace := snapshotID + ":" + provider
		wait.Add(1)
		go func(index int, provider, namespace string) {
			defer wait.Done()
			snapshot, err := s.observeOneSemantic(observeCtx, provider, snapshotID, namespace, target, captureBounds, app, budgets[index])
			results[index].cdp = snapshot.cdp
			results[index].uia = snapshot.uia
			results[index].err = err
		}(index, provider, namespace)
	}
	wait.Wait()

	parts := make([]semanticPart, 0, len(declared))
	unavailable := make([]string, 0, len(declared))
	skipped := make([]string, 0, len(declared))
	observed := make([]string, 0, len(declared))
	generations := make([]semanticGeneration, 0, len(declared))
	for _, result := range results {
		if result.err != nil {
			s.logSemanticFailure(result.provider, result.err)
			if result.err == errNodeBudgetSkipped {
				skipped = append(skipped, result.provider)
			} else {
				unavailable = append(unavailable, result.provider)
			}
			continue
		}
		part := result.snapshot()
		if part == nil {
			unavailable = append(unavailable, result.provider)
			continue
		}
		parts = append(parts, *part)
		observed = append(observed, result.provider)
		switch {
		case part.CDP != nil:
			generations = append(generations, semanticGeneration{Provider: profile.ObserveCDP, CDP: part.CDP.Handle})
		case part.UIA != nil:
			generations = append(generations, semanticGeneration{Provider: profile.ObserveUIA, UIA: part.UIA.Handle})
		}
	}
	semantic := newComposedSemantic(parts, unavailable, skipped)
	if semantic == nil {
		return nil, nil, nil
	}
	return semantic, generations, observed
}

func (s *Server) semanticProviderAvailable(provider string) bool {
	switch provider {
	case profile.ObserveCDP:
		return s.cdp != nil && s.cdp.Available()
	case profile.ObserveUIA:
		return s.uia != nil && s.uia.Available()
	default:
		return false
	}
}

func (s *Server) observeOneSemantic(
	ctx context.Context,
	provider, snapshotID, refNamespace string,
	target desktop.Window,
	captureBounds desktop.Rect,
	app *observeApp,
	maxNodes int,
) (semanticObservation, error) {
	switch provider {
	case profile.ObserveCDP:
		if s.cdp == nil || !s.cdp.Available() {
			return semanticObservation{}, errSemanticProviderUnavailable
		}
		request := cdp.Request{
			SnapshotID:   snapshotID,
			RefNamespace: refNamespace,
			Exe:          target.Exe,
			Title:        target.Title,
			CaptureX:     captureBounds.X,
			CaptureY:     captureBounds.Y,
			CaptureW:     captureBounds.W,
			CaptureH:     captureBounds.H,
			MaxNodes:     maxNodes,
		}
		if app != nil {
			request.URL = stringValue(app.URL)
			request.Domain = stringValue(app.Domain)
		}
		snapshot, err := s.cdp.Observe(ctx, request)
		return semanticObservation{provider: provider, cdp: snapshot}, err
	case profile.ObserveUIA:
		if s.uia == nil || !s.uia.Available() {
			return semanticObservation{}, errSemanticProviderUnavailable
		}
		request := uia.Request{
			SnapshotID:   snapshotID,
			RefNamespace: refNamespace,
			WindowID:     target.ID,
			Exe:          target.Exe,
			Title:        target.Title,
			CaptureX:     captureBounds.X,
			CaptureY:     captureBounds.Y,
			CaptureW:     captureBounds.W,
			CaptureH:     captureBounds.H,
			MaxNodes:     maxNodes,
		}
		snapshot, err := s.uia.Observe(ctx, request)
		return semanticObservation{provider: provider, uia: snapshot}, err
	default:
		return semanticObservation{}, errSemanticProviderUnavailable
	}
}

func (s *Server) logSemanticFailure(provider string, err error) {
	switch err {
	case errSemanticProviderUnavailable:
		s.logger.Warn("semantic provider is not available", "provider", provider)
	case errNodeBudgetSkipped:
		s.logger.Warn("semantic provider skipped by the node budget", "provider", provider)
	default:
		// An optional semantic layer must never hide the pixel observation.
		s.logger.Warn("semantic observation unavailable", "provider", provider, "err", err)
	}
}
