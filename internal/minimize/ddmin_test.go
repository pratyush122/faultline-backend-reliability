package minimize

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/replay"
)

func makeDuplicateArtifact(n, workers int, key string) *replay.Artifact {
	reqs := make([]replay.ReplayRequest, n)
	for i := 0; i < n; i++ {
		reqs[i] = replay.ReplayRequest{
			Index:          i + 1,
			CorrelationID:  "corr-" + string(rune('a'+i)),
			Method:         "POST",
			Path:           "/checkouts",
			IdempotencyKey: key,
			Headers: map[string]string{
				"Idempotency-Key": key,
			},
			StatusCode: 200,
			DurationMS: 10,
		}
	}
	return &replay.Artifact{
		SchemaVersion:    "1",
		FaultlineVersion: "0.7.0-phase7",
		RunID:            "run-dup-001",
		Project:          "checkout",
		Scenario:         "duplicate-burst",
		AppImage:         "faultline/checkout:buggy-race",
		AppImageDigest:   "faultline/checkout@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Seed:             42,
		ReplayMode:       "best_effort",
		Verdict:          domain.VerdictFail,
		FailureSignature: "one_order_per_checkout",
		Config: config.Config{
			Version: "1",
			Scenario: config.Scenario{
				Name: "duplicate-burst",
				Type: "duplicate",
				Concurrency: &config.Concurrency{
					Requests:   n,
					Workers:    workers,
					UseBarrier: true,
				},
				Request: config.RequestSpec{
					Method:  "POST",
					Path:    "/checkouts",
					Headers: map[string]string{"X-Test": "1"},
					Body:    map[string]any{"sku": "book-1", "nested": map[string]any{"qty": 1}},
				},
				Verification: config.Verification{
					SettleTimeout: "5s",
					Invariants:    []string{"one_order_per_checkout"},
				},
			},
		},
		Requests: reqs,
	}
}

func failReport(sigNames ...string) *domain.RunReport {
	invs := make([]domain.InvariantResult, len(sigNames))
	for i, name := range sigNames {
		invs[i] = domain.InvariantResult{Name: name, Verdict: domain.VerdictFail}
	}
	return &domain.RunReport{
		Verdict:    domain.VerdictFail,
		ExitCode:   domain.ExitInvariant,
		Invariants: invs,
	}
}

func passReport(name string) *domain.RunReport {
	return &domain.RunReport{
		Verdict:  domain.VerdictPass,
		ExitCode: domain.ExitPass,
		Invariants: []domain.InvariantResult{
			{Name: name, Verdict: domain.VerdictPass},
		},
	}
}

func TestMinimizeShrinks10RequestBurstTo2(t *testing.T) {
	art := makeDuplicateArtifact(10, 10, "idem-race-1")
	origSig := art.FailureSignature
	origConcReqs := art.Config.Scenario.Concurrency.Requests
	origConcWorkers := art.Config.Scenario.Concurrency.Workers

	var usedImages []string
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		usedImages = append(usedImages, imageOverride)
		if cfg.Scenario.Concurrency == nil {
			t.Fatalf("expected concurrency config to remain set")
		}
		if cfg.Scenario.Concurrency.Requests != len(reqs) {
			t.Fatalf("concurrency.requests=%d, want %d", cfg.Scenario.Concurrency.Requests, len(reqs))
		}
		if cfg.Scenario.Concurrency.Workers != len(reqs) {
			t.Fatalf("concurrency.workers=%d, want %d", cfg.Scenario.Concurrency.Workers, len(reqs))
		}
		counts := map[string]int{}
		for _, r := range reqs {
			counts[r.IdempotencyKey]++
			if counts[r.IdempotencyKey] >= 2 {
				return failReport("one_order_per_checkout"), nil
			}
		}
		return passReport("one_order_per_checkout"), nil
	}

	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 2}, runFn)
	if err != nil {
		t.Fatalf("Minimize returned unexpected error: %v", err)
	}
	if res.Status != "minimized" {
		t.Fatalf("status=%q, want minimized", res.Status)
	}
	if res.OriginalRequests != 10 || res.MinimizedRequests != 2 {
		t.Fatalf("original=%d minimized=%d, want 10 -> 2", res.OriginalRequests, res.MinimizedRequests)
	}
	if res.Minimized == nil {
		t.Fatalf("expected minimized artifact")
	}
	if len(res.Minimized.Requests) != 2 {
		t.Fatalf("len(minimized.Requests)=%d, want 2", len(res.Minimized.Requests))
	}
	if res.Minimized.Requests[0].Index != 1 || res.Minimized.Requests[1].Index != 2 {
		t.Fatalf("expected renumbered indices [1,2], got [%d,%d]", res.Minimized.Requests[0].Index, res.Minimized.Requests[1].Index)
	}
	if res.Minimized.Config.Scenario.Concurrency.Requests != 2 || res.Minimized.Config.Scenario.Concurrency.Workers != 2 {
		t.Fatalf("minimized concurrency=%+v, want requests=2 workers=2", res.Minimized.Config.Scenario.Concurrency)
	}
	if res.Confirmed != 2 || res.ConfirmAttempts != 2 || res.Flaky || res.FlakinessRate != 1.0 {
		t.Fatalf("confirmation mismatch: confirmed=%d/%d flaky=%v rate=%v", res.Confirmed, res.ConfirmAttempts, res.Flaky, res.FlakinessRate)
	}
	if len(usedImages) == 0 || usedImages[0] != art.AppImageDigest {
		t.Fatalf("expected pinned repo digest %q, got %v", art.AppImageDigest, usedImages)
	}
	if res.BudgetExhausted {
		t.Fatalf("did not expect budget exhausted")
	}

	// Ensure input artifact was not mutated.
	if art.FailureSignature != origSig || len(art.Requests) != 10 {
		t.Fatalf("input artifact mutated: sig=%q len=%d", art.FailureSignature, len(art.Requests))
	}
	if art.Config.Scenario.Concurrency.Requests != origConcReqs || art.Config.Scenario.Concurrency.Workers != origConcWorkers {
		t.Fatalf("input concurrency mutated: %+v", art.Config.Scenario.Concurrency)
	}
	if art.Requests[0].Index != 1 || art.Requests[9].Index != 10 {
		t.Fatalf("input request indices mutated")
	}

	var buf bytes.Buffer
	FormatMinimizeTerminal(&buf, res)
	out := buf.String()
	if !strings.Contains(out, "minimized") || !strings.Contains(out, "10 -> 2") || !strings.Contains(out, "one_order_per_checkout") {
		t.Fatalf("unexpected terminal output:\n%s", out)
	}
}

func TestMinimizeAdjustsDuplicateConcurrency(t *testing.T) {
	art := makeDuplicateArtifact(6, 3, "idem-w3")
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		hasA, hasF := false, false
		for _, r := range reqs {
			if r.CorrelationID == "corr-a" {
				hasA = true
			}
			if r.CorrelationID == "corr-f" {
				hasF = true
			}
		}
		if hasA && hasF {
			return failReport("one_order_per_checkout"), nil
		}
		return passReport("one_order_per_checkout"), nil
	}

	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 0}, runFn)
	if err != nil {
		t.Fatalf("Minimize error: %v", err)
	}
	if res.MinimizedRequests != 2 {
		t.Fatalf("minimized=%d, want 2", res.MinimizedRequests)
	}
	if res.Minimized.Config.Scenario.Concurrency.Requests != 2 || res.Minimized.Config.Scenario.Concurrency.Workers != 2 {
		t.Fatalf("concurrency=%+v, want requests=2 workers=2", res.Minimized.Config.Scenario.Concurrency)
	}
	if res.ConfirmAttempts != 0 {
		t.Fatalf("expected ConfirmRuns=0 to skip confirmations, got %d", res.ConfirmAttempts)
	}
}

func TestMinimizePreservesFaultCorrelatedRequest(t *testing.T) {
	art := makeDuplicateArtifact(6, 6, "idem-fault")
	art.Requests[2].CorrelationID = "corr-fault-hit"
	art.Requests[2].IdempotencyKey = "special-key"
	art.FaultSchedule = []replay.ReplayEvent{
		{
			Sequence:      5,
			Component:     "payment_proxy",
			Type:          "fault_triggered",
			CorrelationID: "corr-fault-hit",
		},
		{
			// Absent from art.Requests: must be ignored rather than deadlocking ddmin.
			Sequence:      6,
			Component:     "payment_proxy",
			Type:          "fault_triggered",
			CorrelationID: "corr-missing-from-requests",
		},
	}

	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		found := false
		for _, r := range reqs {
			if r.CorrelationID == "corr-fault-hit" {
				found = true
			}
		}
		if !found {
			t.Fatalf("causal violation: candidate dropped fault_triggered correlation ID: %+v", reqs)
		}
		// Even if a single request fails on its own, the fault-correlated one must stay.
		return failReport("one_order_per_checkout"), nil
	}

	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 1}, runFn)
	if err != nil {
		t.Fatalf("Minimize error: %v", err)
	}
	if res.MinimizedRequests != 1 {
		t.Fatalf("minimized=%d, want 1", res.MinimizedRequests)
	}
	if res.Minimized.Requests[0].CorrelationID != "corr-fault-hit" {
		t.Fatalf("kept correlation ID=%q, want corr-fault-hit", res.Minimized.Requests[0].CorrelationID)
	}
}

func TestMinimizeMemoizesAndRespectsBudget(t *testing.T) {
	art := makeDuplicateArtifact(6, 6, "idem-budget")
	calls := 0
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		calls++
		// Only fail when all 6 requests are present or specific unreachable pair: forces ddmin to expand granularity and hit budget.
		if len(reqs) == 6 {
			return failReport("one_order_per_checkout"), nil
		}
		return passReport("one_order_per_checkout"), nil
	}

	res, err := Minimize(context.Background(), art, Options{MaxAttempts: 4, ConfirmRuns: 2}, runFn)
	if err != nil {
		t.Fatalf("Minimize error: %v", err)
	}
	if !res.BudgetExhausted {
		t.Fatalf("expected BudgetExhausted=true")
	}
	if res.Status != "budget_exhausted" {
		t.Fatalf("status=%q, want budget_exhausted", res.Status)
	}
	if res.AttemptsUsed > 4 || calls > 4 {
		t.Fatalf("budget exceeded: AttemptsUsed=%d calls=%d, max=4", res.AttemptsUsed, calls)
	}
	if res.CacheHits < 0 {
		t.Fatalf("invalid CacheHits=%d", res.CacheHits)
	}

	// Also verify memoization prevents repeated probes of identical subsets when granularity increases (n=3: g=2 and g=3 both drop [0]).
	art2 := makeDuplicateArtifact(3, 3, "idem-memo")
	seen := map[string]int{}
	runFn2 := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		var b strings.Builder
		for i, r := range reqs {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(r.CorrelationID)
		}
		seen[b.String()]++
		if len(reqs) == 3 {
			return failReport("one_order_per_checkout"), nil
		}
		return passReport("one_order_per_checkout"), nil
	}

	res2, err := Minimize(context.Background(), art2, Options{MaxAttempts: 30, ConfirmRuns: 0}, runFn2)
	if err != nil {
		t.Fatalf("Minimize memo error: %v", err)
	}
	if res2.Status != "already_minimal" {
		t.Fatalf("status=%q, want already_minimal", res2.Status)
	}
	if res2.CacheHits == 0 {
		t.Fatalf("expected CacheHits > 0 when ddmin doubles granularity from 2 to 3, got 0")
	}
	for key, count := range seen {
		if count > 1 {
			t.Fatalf("subset %q probed %d times without memoization", key, count)
		}
	}
}

func TestMinimizeReportsFlakyConfirmation(t *testing.T) {
	art := makeDuplicateArtifact(4, 4, "idem-flaky")
	confirmCall := 0
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		if len(reqs) >= 2 {
			// Wait until ddmin finishes (requests reduced to 2 and singles tested).
			if len(reqs) == 2 && confirmCall >= 0 {
				// First time len==2 could be during ddmin or confirm; let's count after baseline+partition.
				// Use a deterministic rule: 1st fail (ddmin), 2nd fail (confirm 1), 3rd pass (confirm 2).
				if confirmCall == 2 {
					confirmCall++
					return passReport("one_order_per_checkout"), nil
				}
				confirmCall++
			}
			return failReport("one_order_per_checkout"), nil
		}
		return passReport("one_order_per_checkout"), nil
	}

	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 2}, runFn)
	if err != nil {
		t.Fatalf("Minimize error: %v", err)
	}
	if res.MinimizedRequests != 2 {
		t.Fatalf("minimized=%d, want 2", res.MinimizedRequests)
	}
	if res.Confirmed != 1 || res.ConfirmAttempts != 2 {
		t.Fatalf("confirmed=%d/%d, want 1/2", res.Confirmed, res.ConfirmAttempts)
	}
	if !res.Flaky || res.FlakinessRate != 0.5 {
		t.Fatalf("flaky=%v rate=%v, want true and 0.5", res.Flaky, res.FlakinessRate)
	}
}

func TestMinimizeRejectsInvalidInputs(t *testing.T) {
	validArt := makeDuplicateArtifact(3, 3, "idem-ok")
	noop := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		return failReport("one_order_per_checkout"), nil
	}

	if _, err := Minimize(context.Background(), nil, Options{}, noop); err == nil {
		t.Fatalf("expected error for nil artifact")
	}
	if _, err := Minimize(context.Background(), validArt, Options{}, nil); err == nil {
		t.Fatalf("expected error for nil runFn")
	}

	emptyReqs := makeDuplicateArtifact(0, 0, "idem")
	if _, err := Minimize(context.Background(), emptyReqs, Options{}, noop); err == nil {
		t.Fatalf("expected error for empty requests")
	}

	passing := makeDuplicateArtifact(2, 2, "idem")
	passing.FailureSignature = "none"
	passing.Verdict = domain.VerdictPass
	if _, err := Minimize(context.Background(), passing, Options{}, noop); err == nil {
		t.Fatalf("expected error for passing artifact (signature=none)")
	}

	emptySig := makeDuplicateArtifact(2, 2, "idem")
	emptySig.FailureSignature = ""
	if _, err := Minimize(context.Background(), emptySig, Options{}, noop); err == nil {
		t.Fatalf("expected error for empty target signature")
	}

	noDigest := makeDuplicateArtifact(2, 2, "idem")
	noDigest.AppImageDigest = "sha256:localonlyid"
	if _, err := Minimize(context.Background(), noDigest, Options{RequireDigest: true}, noop); err == nil {
		t.Fatalf("expected error for RequireDigest without @sha256:")
	}

	if _, err := Minimize(context.Background(), validArt, Options{RequireDigest: true, ImageOverride: "faultline/checkout:custom"}, noop); err == nil {
		t.Fatalf("expected error for RequireDigest combined with ImageOverride")
	}

	for _, bad := range []Options{
		{MaxAttempts: -1},
		{MaxAttempts: 201},
		{MaxDuration: -time.Second},
		{MaxDuration: 31 * time.Minute},
		{ConfirmRuns: -1},
		{ConfirmRuns: 11},
	} {
		if _, err := Minimize(context.Background(), validArt, bad, noop); err == nil {
			t.Fatalf("expected error for invalid options %+v", bad)
		}
	}
}

func TestMinimizeBaselineNotReproduced(t *testing.T) {
	art := makeDuplicateArtifact(4, 4, "idem-norepro")
	calls := 0
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		calls++
		return passReport("one_order_per_checkout"), nil
	}

	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 2}, runFn)
	if err != nil {
		t.Fatalf("Minimize error: %v", err)
	}
	if res.Status != "baseline_not_reproduced" {
		t.Fatalf("status=%q, want baseline_not_reproduced", res.Status)
	}
	if calls != 1 || res.AttemptsUsed != 1 {
		t.Fatalf("expected only baseline probe (1 call), got calls=%d attempts=%d", calls, res.AttemptsUsed)
	}
	if res.Minimized != nil {
		t.Fatalf("expected nil minimized artifact on baseline_not_reproduced")
	}
}

func TestMinimizeNeverCountsInfraErrorAsMatch(t *testing.T) {
	art := makeDuplicateArtifact(4, 4, "idem-infra")
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		if len(reqs) == 4 {
			return failReport("one_order_per_checkout"), nil
		}
		if len(reqs) == 2 {
			// Infra error carrying the failing invariant name MUST NOT match!
			return &domain.RunReport{
				Verdict:    domain.VerdictError,
				ExitCode:   domain.ExitInfraError,
				InfraError: "docker daemon hiccup",
				Invariants: []domain.InvariantResult{
					{Name: "one_order_per_checkout", Verdict: domain.VerdictFail},
				},
			}, nil
		}
		return nil, errors.New("connection reset")
	}

	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 0}, runFn)
	if err != nil {
		t.Fatalf("Minimize error: %v", err)
	}
	if res.Status != "already_minimal" || res.MinimizedRequests != 4 {
		t.Fatalf("infra error wrongly accepted as match: status=%q minimized=%d", res.Status, res.MinimizedRequests)
	}

	// Also verify infra error on baseline gives inconclusive with InfraErrors recorded.
	resBase, err := Minimize(context.Background(), art, Options{ConfirmRuns: 0}, func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		return &domain.RunReport{
			Verdict:    domain.VerdictError,
			Invariants: []domain.InvariantResult{{Name: "one_order_per_checkout", Verdict: domain.VerdictFail}},
		}, errors.New("boom")
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if resBase.Status != "inconclusive" || resBase.InfraErrors != 1 {
		t.Fatalf("baseline infra error status=%q infra=%d, want inconclusive and 1", resBase.Status, resBase.InfraErrors)
	}
}

func TestMinimizeDoesNotMutateInputAndRespectsContextCancel(t *testing.T) {
	art := makeDuplicateArtifact(4, 4, "idem-cancel")
	art.FaultSchedule = []replay.ReplayEvent{
		{
			Sequence:      1,
			Type:          "fault_triggered",
			CorrelationID: "corr-a",
			Payload:       map[string]any{"nested": map[string]any{"action": "kill"}},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	runFn := func(callCtx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		// Try mutating everything handed to runFn.
		reqs[0].Method = "DELETE"
		reqs[0].Headers["Idempotency-Key"] = "MUTATED"
		cfg.Scenario.Request.Headers["X-Test"] = "MUTATED"
		cfg.Scenario.Request.Body["nested"].(map[string]any)["qty"] = 999
		cancel()
		return failReport("one_order_per_checkout"), nil
	}

	res, err := Minimize(ctx, art, Options{ConfirmRuns: 2}, runFn)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
	if res == nil || res.TargetSignature != "one_order_per_checkout" {
		t.Fatalf("expected partial result on cancel, got %+v", res)
	}
	if art.Requests[0].Method != "POST" || art.Requests[0].Headers["Idempotency-Key"] != "idem-cancel" {
		t.Fatalf("input request mutated by runFn: %+v", art.Requests[0])
	}
	if art.Config.Scenario.Request.Headers["X-Test"] != "1" {
		t.Fatalf("input config headers mutated: %+v", art.Config.Scenario.Request.Headers)
	}
	if art.Config.Scenario.Request.Body["nested"].(map[string]any)["qty"] != 1 {
		t.Fatalf("input config body mutated: %+v", art.Config.Scenario.Request.Body)
	}
}

func TestMinimizeRespectsMaxDurationAndPartialResult(t *testing.T) {
	art := makeDuplicateArtifact(6, 6, "idem-dur")
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		if len(reqs) == 6 {
			return failReport("one_order_per_checkout"), nil
		}
		// Succeed once shrinking to 3, then stall past MaxDuration on the next probe.
		if len(reqs) == 3 {
			return failReport("one_order_per_checkout"), nil
		}
		time.Sleep(40 * time.Millisecond)
		return passReport("one_order_per_checkout"), nil
	}

	res, err := Minimize(context.Background(), art, Options{
		MaxDuration: 25 * time.Millisecond,
		ConfirmRuns: 2,
	}, runFn)
	if err != nil {
		t.Fatalf("Minimize error: %v", err)
	}
	if !res.BudgetExhausted {
		t.Fatalf("expected BudgetExhausted=true when MaxDuration expires")
	}
	if res.Status != "minimized" {
		t.Fatalf("status=%q, want minimized for partial shrink before deadline", res.Status)
	}
	if res.MinimizedRequests != 3 || res.Minimized == nil || len(res.Minimized.Requests) != 3 {
		t.Fatalf("expected best reduced artifact of size 3, got %d", res.MinimizedRequests)
	}
}

func TestMinimizeImageResolutionAndDuplicateIndices(t *testing.T) {
	art := makeDuplicateArtifact(3, 3, "idem-img")
	art.AppImageDigest = "sha256:localonlyid"
	// Duplicate indices must still memoize accurately by original slice position.
	for i := range art.Requests {
		art.Requests[i].Index = 7
	}

	var gotImages []string
	seen := map[string]int{}
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		gotImages = append(gotImages, imageOverride)
		var b strings.Builder
		for i, r := range reqs {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(r.CorrelationID)
		}
		seen[b.String()]++
		if len(reqs) == 3 {
			return failReport("one_order_per_checkout"), nil
		}
		return passReport("one_order_per_checkout"), nil
	}

	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 0}, runFn)
	if err != nil {
		t.Fatalf("Minimize error: %v", err)
	}
	if res.CacheHits == 0 {
		t.Fatalf("expected cache hit with duplicate indices, got 0")
	}
	for k, c := range seen {
		if c > 1 {
			t.Fatalf("subset %q probed %d times with duplicate indices", k, c)
		}
	}
	if len(gotImages) == 0 || gotImages[0] != art.AppImage {
		t.Fatalf("expected fallback to AppImage %q for local ID digest, got %v", art.AppImage, gotImages)
	}

	var overrideImage string
	_, err = Minimize(context.Background(), art, Options{ImageOverride: "faultline/checkout:custom", ConfirmRuns: 0}, func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		overrideImage = imageOverride
		return passReport("one_order_per_checkout"), nil
	})
	if err != nil {
		t.Fatalf("Minimize override error: %v", err)
	}
	if overrideImage != "faultline/checkout:custom" {
		t.Fatalf("override image=%q, want faultline/checkout:custom", overrideImage)
	}
}

func TestMinimizeUnconfirmedWhenZeroOfK(t *testing.T) {
	art := makeDuplicateArtifact(4, 4, "idem-unconf")
	calls := 0
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		calls++
		// Baseline passes signature, shrink finds size-2 once, then both confirmation probes pass.
		if len(reqs) == 4 && calls == 1 {
			return failReport("one_order_per_checkout"), nil
		}
		if len(reqs) == 2 && calls == 2 {
			return failReport("one_order_per_checkout"), nil
		}
		return passReport("one_order_per_checkout"), nil
	}
	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 2}, runFn)
	if err != nil {
		t.Fatalf("Minimize error: %v", err)
	}
	if res.Status != "unconfirmed" || res.Confirmed != 0 || res.ConfirmAttempts != 2 {
		t.Fatalf("expected unconfirmed 0/2, got status=%q confirmed=%d/%d", res.Status, res.Confirmed, res.ConfirmAttempts)
	}
}

func TestMinimizePopulatesDigestMetadata(t *testing.T) {
	art := makeDuplicateArtifact(2, 2, "idem-meta")
	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 0}, func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		return passReport("one_order_per_checkout"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.DigestPinned || res.AppImage != art.AppImage || res.ImageDigest != art.AppImageDigest || res.DigestNote == "" {
		t.Fatalf("unexpected digest metadata: %+v", res)
	}
	var buf bytes.Buffer
	FormatMinimizeTerminal(&buf, res)
	if !strings.Contains(buf.String(), "digest_pinned=true") {
		t.Fatalf("expected digest_pinned=true in terminal output:\n%s", buf.String())
	}

	resOvr, err := Minimize(context.Background(), art, Options{ImageOverride: "faultline/checkout:correct", ConfirmRuns: 0}, func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		return passReport("one_order_per_checkout"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if resOvr.DigestPinned || resOvr.AppImage != "faultline/checkout:correct" || resOvr.ImageDigest != "" {
		t.Fatalf("unexpected override digest metadata: %+v", resOvr)
	}
}

func TestMinimizeDeepCopyStringMapAndSlice(t *testing.T) {
	art := makeDuplicateArtifact(2, 2, "idem-dc")
	art.Config.Scenario.Request.Body["labels"] = map[string]string{"env": "ci"}
	art.Config.Scenario.Request.Body["tags"] = []string{"alpha"}
	_, err := Minimize(context.Background(), art, Options{ConfirmRuns: 0}, func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		cfg.Scenario.Request.Body["labels"].(map[string]string)["env"] = "mutated"
		cfg.Scenario.Request.Body["tags"].([]string)[0] = "mutated"
		return passReport("one_order_per_checkout"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if art.Config.Scenario.Request.Body["labels"].(map[string]string)["env"] != "ci" {
		t.Fatal("input map[string]string mutated")
	}
	if art.Config.Scenario.Request.Body["tags"].([]string)[0] != "alpha" {
		t.Fatal("input []string mutated")
	}
}

func TestMinimizeConfirmInfraErrorsTrackedLocally(t *testing.T) {
	art := makeDuplicateArtifact(4, 4, "idem-confirm-local")
	calls := 0
	runFn := func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		calls++
		// Baseline passes.
		if calls == 1 {
			return failReport("one_order_per_checkout"), nil
		}
		// One ddmin probe triggers an infra error (must NOT bleed into Step 4!).
		if calls == 2 {
			return nil, errors.New("transient infra glitch")
		}
		// Another ddmin probe triggers infra error so cumulative InfraErrors >= 2.
		if calls == 3 {
			return nil, errors.New("transient infra glitch 2")
		}
		// Step 4 confirmations cleanly pass (0/2 reproduced, 0 confirm infra errors).
		return passReport("one_order_per_checkout"), nil
	}
	res, err := Minimize(context.Background(), art, Options{ConfirmRuns: 2}, runFn)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "unconfirmed" {
		t.Fatalf("expected unconfirmed when Step 4 had 0 infra errors (cumulative=%d), got %q", res.InfraErrors, res.Status)
	}
}
