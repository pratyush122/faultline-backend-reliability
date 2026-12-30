package replay

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

func testArtifact(sig, digest string) *Artifact {
	cfg := validReplayConfig()
	cfg.Scenario.Name = "duplicate-checkout"
	cfg.Scenario.Type = "duplicate"
	cfg.Scenario.Concurrency = &config.Concurrency{Requests: 2, Workers: 2, UseBarrier: true}
	return &Artifact{
		SchemaVersion:    "1",
		FaultlineVersion: "0.7.0-phase7",
		RunID:            "run-abc",
		Project:          "checkout-demo",
		Scenario:         "duplicate-checkout",
		AppImage:         "faultline/checkout:buggy-race",
		AppImageDigest:   digest,
		Seed:             7,
		ReplayMode:       "best_effort",
		Verdict:          domain.VerdictFail,
		FailureSignature: sig,
		Config:           cfg,
		Requests: []ReplayRequest{
			{Index: 1, CorrelationID: "req-1", Method: "POST", Path: "/checkout", IdempotencyKey: "k1", Headers: map[string]string{"Idempotency-Key": "k1"}},
			{Index: 2, CorrelationID: "req-2", Method: "POST", Path: "/checkout", IdempotencyKey: "k1", Headers: map[string]string{"Idempotency-Key": "k1"}},
		},
	}
}

func failReport(sigNames ...string) *domain.RunReport {
	invs := make([]domain.InvariantResult, 0, len(sigNames))
	for _, name := range sigNames {
		invs = append(invs, domain.InvariantResult{Name: name, Verdict: domain.VerdictFail})
	}
	return &domain.RunReport{
		Verdict:    domain.VerdictFail,
		ExitCode:   domain.ExitInvariant,
		Invariants: invs,
	}
}

func passReport() *domain.RunReport {
	return &domain.RunReport{
		Verdict:  domain.VerdictPass,
		ExitCode: domain.ExitPass,
		Invariants: []domain.InvariantResult{
			{Name: "one_order_per_checkout", Verdict: domain.VerdictPass},
		},
	}
}

func TestReproduceDeterministicFlakyNonReproducedAndInfra(t *testing.T) {
	wantSig := "one_charge_per_checkout+one_order_per_checkout"

	t.Run("deterministic_reproduced", func(t *testing.T) {
		art := testArtifact(wantSig, testRepoDigest)
		res, err := Reproduce(context.Background(), art, ReplayOptions{Repeat: 3}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			if img != art.AppImageDigest {
				t.Errorf("expected pinned image %q, got %q", art.AppImageDigest, img)
			}
			if seed != 7 {
				t.Errorf("expected seed 7, got %d", seed)
			}
			if len(reqs) != 2 {
				t.Errorf("expected 2 requests, got %d", len(reqs))
			}
			// Mutate inputs to verify caller artifact is not corrupted.
			reqs[0].Headers["Idempotency-Key"] = "mutated"
			cfg.Scenario.Concurrency.Requests = 99
			return failReport("one_order_per_checkout", "one_charge_per_checkout"), nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Classification != "reproduced" || res.Attempts != 3 || res.Reproduced != 3 || res.InfraErrors != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.FlakinessRate != 1.0 {
			t.Fatalf("expected flakiness rate 1.0, got %v", res.FlakinessRate)
		}
		if !res.DigestPinned {
			t.Fatalf("expected DigestPinned=true")
		}
		if art.Requests[0].Headers["Idempotency-Key"] != "k1" || art.Config.Scenario.Concurrency.Requests != 2 {
			t.Fatalf("input artifact was mutated")
		}
		var buf bytes.Buffer
		FormatReplayTerminal(&buf, res)
		out := buf.String()
		if !strings.Contains(out, "reproduced") || !strings.Contains(out, "3/3") || !strings.Contains(out, "pinned") {
			t.Fatalf("unexpected terminal output:\n%s", out)
		}
	})

	t.Run("flaky_partial_match", func(t *testing.T) {
		art := testArtifact(wantSig, "sha256:localid")
		calls := 0
		res, err := Reproduce(context.Background(), art, ReplayOptions{Repeat: 4}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			calls++
			switch calls {
			case 1:
				return failReport("one_charge_per_checkout", "one_order_per_checkout"), nil
			case 2:
				return passReport(), nil
			case 3:
				// Different failure signature must NOT match original signature.
				return failReport("inventory_consistent"), nil
			default:
				return nil, errors.New("connect postgres://user:topsecret@db:5432/app failed")
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Classification != "flaky" || res.Attempts != 4 || res.Reproduced != 1 || res.InfraErrors != 1 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if math.Abs(res.FlakinessRate-(1.0/3.0)) > 1e-9 {
			t.Fatalf("expected flakiness rate 1/3 over valid attempts, got %v", res.FlakinessRate)
		}
		if res.DigestPinned {
			t.Fatalf("expected DigestPinned=false for local image ID")
		}
		if strings.Contains(res.Detail[3].InfraError, "topsecret") {
			t.Fatalf("secret leaked in InfraError: %q", res.Detail[3].InfraError)
		}
	})

	t.Run("not_reproduced", func(t *testing.T) {
		art := testArtifact(wantSig, "")
		res, err := Reproduce(context.Background(), art, ReplayOptions{Repeat: 2}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			return passReport(), nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Classification != "not_reproduced" || res.Reproduced != 0 || res.InfraErrors != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("infra_error_and_inconclusive_never_count_as_reproduced", func(t *testing.T) {
		art := testArtifact(wantSig, "")
		calls := 0
		res, err := Reproduce(context.Background(), art, ReplayOptions{Repeat: 3}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			calls++
			switch calls {
			case 1:
				return &domain.RunReport{
					Verdict:    domain.VerdictError,
					ExitCode:   domain.ExitInfraError,
					InfraError: "db password=hunter2 refused",
					Invariants: []domain.InvariantResult{
						{Name: "one_charge_per_checkout", Verdict: domain.VerdictError},
						{Name: "one_order_per_checkout", Verdict: domain.VerdictError},
					},
				}, nil
			case 2:
				return &domain.RunReport{Verdict: domain.VerdictInconclusive, ExitCode: domain.ExitInconclusive}, nil
			default:
				return nil, nil
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Classification != "inconclusive" || res.Reproduced != 0 || res.InfraErrors != 3 {
			t.Fatalf("unexpected result: %+v", res)
		}
		if strings.Contains(res.Detail[0].InfraError, "hunter2") {
			t.Fatalf("secret leaked in report InfraError: %q", res.Detail[0].InfraError)
		}
	})

	t.Run("none_signature_passed", func(t *testing.T) {
		art := testArtifact("none", "")
		res, err := Reproduce(context.Background(), art, ReplayOptions{}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			return passReport(), nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Attempts != 1 || res.Reproduced != 1 || res.Classification != "passed" || !res.Detail[0].Matched {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("none_signature_inconclusive", func(t *testing.T) {
		art := testArtifact("none", "")
		res, err := Reproduce(context.Background(), art, ReplayOptions{Repeat: 2}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			return &domain.RunReport{Verdict: domain.VerdictInconclusive, ExitCode: domain.ExitInconclusive}, nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Classification != "inconclusive" || res.InfraErrors != 2 || res.Reproduced != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("none_signature_regressed", func(t *testing.T) {
		art := testArtifact("none", "")
		calls := 0
		res, err := Reproduce(context.Background(), art, ReplayOptions{Repeat: 2}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			calls++
			if calls == 1 {
				return passReport(), nil
			}
			return failReport("one_order_per_checkout"), nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Classification != "regressed" || res.Reproduced != 1 || res.InfraErrors != 0 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("none_signature_mixed_pass_and_infra_is_inconclusive", func(t *testing.T) {
		art := testArtifact("none", "")
		calls := 0
		res, err := Reproduce(context.Background(), art, ReplayOptions{Repeat: 2}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			calls++
			if calls == 1 {
				return passReport(), nil
			}
			return nil, errors.New("boom")
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.Classification != "inconclusive" || res.Reproduced != 1 || res.InfraErrors != 1 {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("invalid_inputs", func(t *testing.T) {
		art := testArtifact(wantSig, "")
		noop := func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			return passReport(), nil
		}
		if _, err := Reproduce(context.Background(), nil, ReplayOptions{}, noop); err == nil {
			t.Fatal("expected error for nil artifact")
		}
		if _, err := Reproduce(context.Background(), art, ReplayOptions{}, nil); err == nil {
			t.Fatal("expected error for nil runFn")
		}
		if _, err := Reproduce(context.Background(), art, ReplayOptions{Repeat: -1}, noop); err == nil {
			t.Fatal("expected error for negative repeat")
		}
		if _, err := Reproduce(context.Background(), art, ReplayOptions{Repeat: MaxReplayRepeat + 1}, noop); err == nil {
			t.Fatal("expected error for repeat above max")
		}
		emptyArt := testArtifact(wantSig, "")
		emptyArt.Requests = nil
		if _, err := Reproduce(context.Background(), emptyArt, ReplayOptions{}, noop); err == nil {
			t.Fatal("expected error for artifact with no recorded requests")
		}
	})
}

func TestReproduceDigestPinningAndRequireDigest(t *testing.T) {
	artRepo := testArtifact("sig", testRepoDigest)
	artLocal := testArtifact("sig", "sha256:deadbeef")
	artEmpty := testArtifact("sig", "")

	t.Run("image_override_bypasses_pin", func(t *testing.T) {
		img, pinned, note, err := ResolveReplayImage(artRepo, "faultline/checkout:correct", false)
		if err != nil || img != "faultline/checkout:correct" || pinned || !strings.Contains(note, "override") {
			t.Fatalf("unexpected: img=%q pinned=%v note=%q err=%v", img, pinned, note, err)
		}
		res, err := Reproduce(context.Background(), artRepo, ReplayOptions{ImageOverride: "faultline/checkout:correct"}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			if img != "faultline/checkout:correct" {
				t.Errorf("expected override image, got %q", img)
			}
			return passReport(), nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.AppImage != "faultline/checkout:correct" || res.ImageDigest != "" || res.DigestPinned || res.Classification != "not_reproduced" {
			t.Fatalf("unexpected result: %+v", res)
		}
	})

	t.Run("image_override_rejected_when_require_digest", func(t *testing.T) {
		if _, _, _, err := ResolveReplayImage(artRepo, "faultline/checkout:correct", true); err == nil {
			t.Fatal("expected error when override used with requireDigest")
		}
	})

	t.Run("repo_digest_pinned", func(t *testing.T) {
		img, pinned, note, err := ResolveReplayImage(artRepo, "", true)
		if err != nil || img != artRepo.AppImageDigest || !pinned || !strings.Contains(note, "immutable") {
			t.Fatalf("unexpected: img=%q pinned=%v note=%q err=%v", img, pinned, note, err)
		}
	})

	t.Run("local_id_not_pinned_and_rejected_when_required", func(t *testing.T) {
		img, pinned, note, err := ResolveReplayImage(artLocal, "", false)
		if err != nil || img != artLocal.AppImage || pinned || !strings.Contains(note, "local image ID") {
			t.Fatalf("unexpected: img=%q pinned=%v note=%q err=%v", img, pinned, note, err)
		}
		if _, _, _, err := ResolveReplayImage(artLocal, "", true); err == nil {
			t.Fatal("expected error for local image ID with requireDigest")
		}
	})

	t.Run("empty_digest_not_pinned_and_rejected_when_required", func(t *testing.T) {
		img, pinned, note, err := ResolveReplayImage(artEmpty, "", false)
		if err != nil || img != artEmpty.AppImage || pinned || !strings.Contains(note, "no digest") {
			t.Fatalf("unexpected: img=%q pinned=%v note=%q err=%v", img, pinned, note, err)
		}
		if _, _, _, err := ResolveReplayImage(artEmpty, "", true); err == nil {
			t.Fatal("expected error for empty digest with requireDigest")
		}
	})

	t.Run("nil_artifact", func(t *testing.T) {
		if _, _, _, err := ResolveReplayImage(nil, "", false); err == nil {
			t.Fatal("expected error for nil artifact")
		}
	})

	t.Run("loose_repo_digest_not_pinned", func(t *testing.T) {
		for _, bad := range []string{"ghcr.io/example/checkout@sha256:bad", "foo@sha256:"} {
			a := testArtifact("sig", bad)
			img, pinned, _, err := ResolveReplayImage(a, "", false)
			if err != nil || pinned || img != a.AppImage {
				t.Fatalf("expected unpinned fallback for %q, got img=%q pinned=%v err=%v", bad, img, pinned, err)
			}
			if _, _, _, err := ResolveReplayImage(a, "", true); err == nil {
				t.Fatalf("expected error with requireDigest for malformed digest %q", bad)
			}
		}
	})
}

func TestReproduceContextCancel(t *testing.T) {
	art := testArtifact("one_order_per_checkout", "")

	t.Run("canceled_before_start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		called := false
		res, err := Reproduce(ctx, art, ReplayOptions{Repeat: 3}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			called = true
			return failReport("one_order_per_checkout"), nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if called || res == nil || res.Attempts != 0 {
			t.Fatalf("expected 0 attempts without calling runFn, got called=%v res=%+v", called, res)
		}
	})

	t.Run("canceled_after_first_attempt", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		res, err := Reproduce(ctx, art, ReplayOptions{Repeat: 5}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			calls++
			cancel()
			return failReport("one_order_per_checkout"), nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if calls != 1 || res == nil || res.Attempts != 1 || res.Reproduced != 1 || res.Classification != "reproduced" {
			t.Fatalf("unexpected partial result: calls=%d res=%+v", calls, res)
		}
	})

	t.Run("canceled_during_attempt_returns_partial_without_inflating_infra_errors", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		calls := 0
		res, err := Reproduce(ctx, art, ReplayOptions{Repeat: 5}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			calls++
			if calls == 1 {
				return failReport("one_order_per_checkout"), nil
			}
			cancel()
			return nil, context.Canceled
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if res == nil || res.Attempts != 1 || res.Reproduced != 1 || res.InfraErrors != 0 {
			t.Fatalf("unexpected partial result: %+v", res)
		}
	})

	t.Run("exit_cancelled_report_without_error_stops_cleanly", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		res, err := Reproduce(ctx, art, ReplayOptions{Repeat: 3}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			cancel()
			return &domain.RunReport{Verdict: domain.VerdictError, ExitCode: domain.ExitCancelled}, nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if res == nil || res.Attempts != 0 || res.InfraErrors != 0 {
			t.Fatalf("unexpected partial result: %+v", res)
		}
	})
}

func TestCloneAnyDeepCopiesMapAnyAnyAndStringSlices(t *testing.T) {
	src := map[string]any{
		"nested": map[any]any{"k": []any{map[string]string{"a": "1"}, []string{"x"}}},
	}
	cloned := CloneAny(src).(map[string]any)
	clonedNested := cloned["nested"].(map[any]any)
	list := clonedNested["k"].([]any)
	list[0].(map[string]string)["a"] = "mutated"
	list[1].([]string)[0] = "mutated"
	clonedNested["extra"] = true

	origNested := src["nested"].(map[any]any)
	if _, ok := origNested["extra"]; ok {
		t.Fatal("map[any]any mutated source")
	}
	origList := origNested["k"].([]any)
	if origList[0].(map[string]string)["a"] != "1" || origList[1].([]string)[0] != "x" {
		t.Fatalf("nested map[string]string or []string mutated source: %+v", origList)
	}
}

func TestFormatReplayTerminalValidAttemptsAndMidCancelVerdictError(t *testing.T) {
	t.Run("format_replay_terminal_uses_valid_attempts", func(t *testing.T) {
		var buf bytes.Buffer
		FormatReplayTerminal(&buf, &ReplayResult{
			OriginalSignature: "sig",
			AppImage:          "img",
			Attempts:          2,
			Reproduced:        1,
			InfraErrors:       1,
			FlakinessRate:     1.0,
			Classification:    "flaky",
		})
		if !strings.Contains(buf.String(), "1/1 (100.0%)") {
			t.Fatalf("expected validAttempts 1/1 in terminal rate, got:\n%s", buf.String())
		}
	})

	t.Run("canceled_during_attempt_verdict_error_stops_cleanly", func(t *testing.T) {
		art := testArtifact("one_order_per_checkout", "")
		ctx, cancel := context.WithCancel(context.Background())
		res, err := Reproduce(ctx, art, ReplayOptions{Repeat: 3}, func(ctx context.Context, cfg *config.Config, img string, seed int64, reqs []ReplayRequest) (*domain.RunReport, error) {
			cancel()
			return &domain.RunReport{Verdict: domain.VerdictError, ExitCode: domain.ExitInfraError}, nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if res == nil || res.Attempts != 0 || res.InfraErrors != 0 {
			t.Fatalf("expected 0 attempts and 0 infra errors on mid-cancel, got %+v", res)
		}
	})
}
