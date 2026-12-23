//go:build integration

package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pratyush122/faultline-backend-reliability/internal/artifacts"
	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"github.com/pratyush122/faultline-backend-reliability/internal/worker"
	"github.com/pratyush122/faultline-backend-reliability/migrations"
)

func setupTestStore(t *testing.T) (*queue.Store, *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL unset")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)

	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()
	if err := migrations.Down(ctx, sqlDB); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(ctx, sqlDB); err != nil {
		t.Fatal(err)
	}
	// Re-run Up to verify idempotency.
	if err := migrations.Up(ctx, sqlDB); err != nil {
		t.Fatalf("migrations.Up not idempotent: %v", err)
	}
	return queue.NewStore(pool), pool
}

func sampleConfig(t *testing.T, name string) config.Config {
	t.Helper()
	cfg, err := config.LoadFile("../../configs/examples/basic-checkout.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Scenario.Name = name
	return *cfg
}

func TestQueueSkipLockedFencingReaperAndIdempotency(t *testing.T) {
	store, _ := setupTestStore(t)
	ctx := context.Background()

	proj, err := store.CreateProject(ctx, "checkout-int", "https://example.com/repo", "main", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Idempotent run creation & conflict detection.
	cfg1 := sampleConfig(t, "scen-a")
	r1, j1, rep1, err := store.CreateRun(ctx, queue.CreateRunParams{
		ProjectID: proj.ID, IdempotencyKey: "idem-1", CommitSHA: "aaa111", Config: cfg1, MaxAttempts: 2,
	})
	if err != nil || rep1 || j1 == nil {
		t.Fatalf("create r1 failed: rep=%v err=%v", rep1, err)
	}
	r1Dup, _, repDup, err := store.CreateRun(ctx, queue.CreateRunParams{
		ProjectID: proj.ID, IdempotencyKey: "idem-1", CommitSHA: "aaa111", Config: cfg1, MaxAttempts: 2,
	})
	if err != nil || !repDup || r1Dup.ID != r1.ID {
		t.Fatalf("expected idempotent replay of %s, got %+v rep=%v err=%v", r1.ID, r1Dup, repDup, err)
	}
	cfgDiff := sampleConfig(t, "scen-b")
	if _, _, _, err := store.CreateRun(ctx, queue.CreateRunParams{
		ProjectID: proj.ID, IdempotencyKey: "idem-1", CommitSHA: "aaa111", Config: cfgDiff,
	}); !errors.Is(err, queue.ErrConflict) {
		t.Fatalf("expected ErrConflict on mismatched idempotency_key payload, got %v", err)
	}

	// 2. Concurrent SKIP LOCKED claiming: 2 jobs, 2 concurrent workers -> distinct jobs!
	_, _, _, err = store.CreateRun(ctx, queue.CreateRunParams{
		ProjectID: proj.ID, CommitSHA: "bbb222", Config: cfgDiff, MaxAttempts: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.RegisterWorker(ctx, "w1", "test", nil)
	_, _ = store.RegisterWorker(ctx, "w2", "test", nil)

	var wg sync.WaitGroup
	claims := make([]*queue.ClaimedJob, 2)
	for idx, wid := range []string{"w1", "w2"} {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			cj, cErr := store.ClaimNext(ctx, id, 150*time.Millisecond)
			if cErr != nil {
				t.Errorf("worker %s claim err: %v", id, cErr)
				return
			}
			claims[i] = cj
		}(idx, wid)
	}
	wg.Wait()
	if claims[0] == nil || claims[1] == nil || claims[0].Job.ID == claims[1].Job.ID {
		t.Fatalf("SKIP LOCKED failed to assign distinct jobs: %+v %+v", claims[0], claims[1])
	}

	// 3. Lease expiry + reaper bumps fence_token; zombie worker gets ErrLeaseLost!
	zombie := claims[0]
	if err := store.StartJob(ctx, zombie.Job, 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(250 * time.Millisecond)
	reaped, err := store.ReapExpiredLeases(ctx, 20*time.Millisecond)
	if err != nil || reaped != 2 {
		t.Fatalf("expected 2 reaped expired leases, got %d err=%v", reaped, err)
	}

	// Zombie tries RenewLease / CompleteJob / FailJob with stale fence_token -> ALL rejected!
	if _, err := store.RenewLease(ctx, zombie.Job, time.Second); !errors.Is(err, queue.ErrLeaseLost) {
		t.Fatalf("zombie RenewLease must fail with ErrLeaseLost, got %v", err)
	}
	if err := store.CompleteJob(ctx, zombie.Job, queue.ReportPayload{
		Report: &domain.RunReport{RunID: zombie.RunID, Verdict: domain.VerdictPass, ExitCode: 0},
	}); !errors.Is(err, queue.ErrLeaseLost) {
		t.Fatalf("zombie CompleteJob must fail with ErrLeaseLost, got %v", err)
	}
	if err := store.FailJob(ctx, zombie.Job, "late fail", true, false, time.Second); !errors.Is(err, queue.ErrLeaseLost) {
		t.Fatalf("zombie FailJob must fail with ErrLeaseLost, got %v", err)
	}

	// Wait for backoff then reclaim with bumped fence_token and finish with FAIL invariant verdict!
	time.Sleep(80 * time.Millisecond)
	fresh, err := store.ClaimNext(ctx, "w2", 5*time.Second)
	if err != nil || fresh == nil {
		t.Fatalf("reclaim failed: fresh=%v err=%v", fresh, err)
	}
	if fresh.Job.FenceToken <= zombie.Job.FenceToken {
		t.Fatalf("expected bumped fence_token > %d, got %d", zombie.Job.FenceToken, fresh.Job.FenceToken)
	}
	failRep := &domain.RunReport{
		SchemaVersion: "1",
		RunID:         fresh.RunID,
		Verdict:       domain.VerdictFail,
		ExitCode:      domain.ExitInvariant,
		Invariants: []domain.InvariantResult{
			{Name: "one_charge_per_checkout", Verdict: domain.VerdictFail, Expected: "1", Actual: "2"},
		},
		Events: []domain.Event{
			{RunID: fresh.RunID, Sequence: 1, Component: "checker", Type: "done", OccurredAt: time.Now().UTC(), Payload: json.RawMessage(`{"authorization":"Bearer topsecret"}`)},
		},
	}
	if err := store.CompleteJob(ctx, fresh.Job, queue.ReportPayload{Report: failRep}); err != nil {
		t.Fatal(err)
	}
	runDone, err := store.GetRun(ctx, fresh.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if runDone.Status != queue.RunCompleted || runDone.Verdict == nil || *runDone.Verdict != "FAIL" {
		t.Fatalf("expected run completed/FAIL on app invariant violation, got %+v", runDone)
	}
	evs, err := store.ListRunEvents(ctx, fresh.RunID, queue.EventFilter{})
	if err != nil || len(evs) != 1 || !json.Valid(evs[0].Payload) {
		t.Fatalf("expected 1 persisted event, got %+v err=%v", evs, err)
	}
	if string(evs[0].Payload) == `{"authorization":"Bearer topsecret"}` {
		t.Fatalf("secret leaked into run_events: %s", evs[0].Payload)
	}

	// 4. Exhaust max_attempts transitions job to failed and run to failed/ERROR.
	second, err := store.ClaimNext(ctx, "w2", 150*time.Millisecond)
	if err != nil || second == nil {
		t.Fatalf("expected second job reclaim, got %v err=%v", second, err)
	}
	time.Sleep(220 * time.Millisecond)
	if _, err := store.ReapExpiredLeases(ctx, 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	exhausted, err := store.GetRun(ctx, second.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if exhausted.Status != queue.RunFailed || exhausted.Verdict == nil || *exhausted.Verdict != "ERROR" {
		t.Fatalf("expected exhausted run failed/ERROR, got status=%s verdict=%v", exhausted.Status, exhausted.Verdict)
	}

	// 5. Cancel queued run immediately vs active run heartbeat flag.
	rq, _, _, err := store.CreateRun(ctx, queue.CreateRunParams{ProjectID: proj.ID, Config: cfg1})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := store.CancelRun(ctx, rq.ID)
	if err != nil || cancelled.Status != queue.RunCancelled || !cancelled.CancelRequested {
		t.Fatalf("expected immediate cancellation of queued run, got %+v err=%v", cancelled, err)
	}
	// Active run receives cancel_requested via RenewLease.
	ra, _, _, err := store.CreateRun(ctx, queue.CreateRunParams{ProjectID: proj.ID, Config: cfg1})
	if err != nil {
		t.Fatal(err)
	}
	ca, err := store.ClaimNext(ctx, "w1", 5*time.Second)
	if err != nil || ca == nil || ca.RunID != ra.ID {
		t.Fatalf("expected claim of ra=%s, got %+v err=%v", ra.ID, ca, err)
	}
	if _, err := store.CancelRun(ctx, ra.ID); err != nil {
		t.Fatal(err)
	}
	cancelFlag, err := store.RenewLease(ctx, ca.Job, 5*time.Second)
	if err != nil || !cancelFlag {
		t.Fatalf("expected cancel_requested=true on heartbeat, got %v err=%v", cancelFlag, err)
	}

	// 6. RequeueOnShutdown releases job without consuming an attempt or incrementing failed_jobs.
	rs, _, _, err := store.CreateRun(ctx, queue.CreateRunParams{ProjectID: proj.ID, Config: cfg1, MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := store.ClaimNext(ctx, "w1", 5*time.Second)
	if err != nil || cs == nil || cs.RunID != rs.ID {
		t.Fatalf("expected claim of rs=%s, got %+v err=%v", rs.ID, cs, err)
	}
	wBefore, _ := store.GetWorker(ctx, "w1")
	if err := store.RequeueOnShutdown(ctx, cs.Job, "graceful SIGTERM"); err != nil {
		t.Fatal(err)
	}
	wAfter, _ := store.GetWorker(ctx, "w1")
	if wAfter.FailedJobs != wBefore.FailedJobs {
		t.Fatalf("RequeueOnShutdown must not increment failed_jobs: before=%d after=%d", wBefore.FailedJobs, wAfter.FailedJobs)
	}
	cs2, err := store.ClaimNext(ctx, "w2", 5*time.Second)
	if err != nil || cs2 == nil || cs2.RunID != rs.ID || cs2.Job.Attempts != 1 || cs2.Job.FenceToken <= cs.Job.FenceToken {
		t.Fatalf("expected reclaimed rs with attempts=1 and bumped fence, got %+v err=%v", cs2, err)
	}

	// 7. Cross-project scenario_id is rejected by composite FK.
	proj2, err := store.CreateProject(ctx, "other-int", "", "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := store.CreateScenario(ctx, proj.ID, cfg1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.CreateRun(ctx, queue.CreateRunParams{ProjectID: proj2.ID, ScenarioID: &sc.ID, Config: cfg1}); !errors.Is(err, queue.ErrNotFound) {
		t.Fatalf("expected composite FK rejection (ErrNotFound) for cross-project scenario_id, got %v", err)
	}

	// 8. Secret literal header rejected at creation.
	secretCfg := sampleConfig(t, "secret-scen")
	secretCfg.Scenario.Request.Headers = map[string]string{"Authorization": "Bearer live_secret"}
	if _, err := store.CreateScenario(ctx, proj.ID, secretCfg); !errors.Is(err, queue.ErrInvalidInput) {
		t.Fatalf("expected ErrInvalidInput for literal Authorization header, got %v", err)
	}
}

func TestWorkerNotifyWakeupAndFencedArtifacts(t *testing.T) {
	store, _ := setupTestStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	artStore, err := artifacts.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	proj, err := store.CreateProject(ctx, "wk-demo", "", "main", nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	wk, err := worker.New(store, func(jobCtx context.Context, cj *queue.ClaimedJob, outDir string) (*domain.RunReport, error) {
		if err := os.MkdirAll(outDir, 0o750); err != nil {
			return nil, err
		}
		repFile := filepath.Join(outDir, "report.json")
		if err := os.WriteFile(repFile, []byte(`{"ok":true}`), 0o600); err != nil {
			return nil, err
		}
		done <- cj.RunID
		return &domain.RunReport{
			SchemaVersion: "1",
			RunID:         cj.RunID,
			Verdict:       domain.VerdictPass,
			ExitCode:      0,
			Artifacts:     []string{repFile},
			Invariants:    []domain.InvariantResult{{Name: "one_order_per_checkout", Verdict: domain.VerdictPass}},
		}, nil
	}, worker.Options{
		WorkerID:      "worker-int-1",
		Version:       "test",
		PollInterval:  10 * time.Second, // Prove LISTEN/NOTIFY wakes well before poll interval!
		LeaseDuration: 5 * time.Second,
		ArtifactStore: artStore,
	})
	if err != nil {
		t.Fatal(err)
	}
	wkErr := make(chan error, 1)
	go func() { wkErr <- wk.Run(ctx) }()

	time.Sleep(150 * time.Millisecond) // Let worker LISTEN attach.
	start := time.Now()
	run, _, _, err := store.CreateRun(ctx, queue.CreateRunParams{ProjectID: proj.ID, Config: sampleConfig(t, "notify-scen")})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case gotID := <-done:
		if gotID != run.ID {
			t.Fatalf("executed %s, want %s", gotID, run.ID)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("NOTIFY wake-up too slow: %s", elapsed)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for LISTEN/NOTIFY wake-up execution")
	}

	// Verify fenced artifact survived tmpOut cleanup and is readable via OpenByStoragePath.
	var arts []queue.ArtifactRecord
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		arts, err = store.ListRunArtifacts(ctx, run.ID)
		if err == nil && len(arts) == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(arts) != 1 || arts[0].Filename != "report.json" {
		t.Fatalf("expected 1 persisted fenced artifact report.json, got %+v err=%v", arts, err)
	}
	rc, _, err := artStore.OpenByStoragePath(arts[0].StoragePath)
	if err != nil {
		t.Fatalf("failed opening fenced artifact %q: %v", arts[0].StoragePath, err)
	}
	_ = rc.Close()

	cancel()
	<-wkErr
}
