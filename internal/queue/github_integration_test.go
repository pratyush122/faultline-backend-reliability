//go:build integration

package queue_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	gh "github.com/pratyush122/faultline-backend-reliability/internal/github"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
)

func TestGitHubWebhookDedupForkAndCancel(t *testing.T) {
	ctx := context.Background()
	store, _ := setupTestStore(t)

	p1, err := store.CreateProject(ctx, "gh-proj-1", "https://github.com/pratyush122/faultline-backend-reliability", "main", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	p2, err := store.CreateProject(ctx, "gh-proj-2", "", "main", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(filepath.Join("..", "..", "configs", "examples", "basic-checkout.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	sc, err := store.CreateScenario(ctx, p1.ID, *cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Cross-project scenario_id must fail with ErrNotFound.
	if _, err := store.UpsertGitHubInstallation(ctx, queue.UpsertGitHubInstallationParams{
		ID:           999,
		AccountLogin: "pratyush122",
		Repository:   "pratyush122/cross",
		ProjectID:    p2.ID,
		ScenarioID:   &sc.ID,
	}); !errors.Is(err, queue.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-project scenario, got %v", err)
	}

	inst, err := store.UpsertGitHubInstallation(ctx, queue.UpsertGitHubInstallationParams{
		ID:           1001,
		AccountLogin: "pratyush122",
		Repository:   "Pratyush122/Faultline-Backend-Reliability",
		ProjectID:    p1.ID,
		ScenarioID:   &sc.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if inst.Repository != "pratyush122/faultline-backend-reliability" {
		t.Fatalf("expected lowercase repo, got %q", inst.Repository)
	}

	sha1 := "1111111111111111111111111111111111111111"
	sha2 := "2222222222222222222222222222222222222222"
	digest := gh.PayloadSHA256([]byte(`{}`))

	// 1. PR opened -> enqueues run pinned to sha1.
	ev1 := &gh.ParsedEvent{EventType: "pull_request", Action: "opened", Repository: inst.Repository, PRNumber: 42, CommitSHA: sha1}
	res1, err := store.ProcessGitHubWebhook(ctx, "deliv-1", digest, ev1)
	if err != nil || res1.Status != "processed" || res1.Duplicate || !res1.RunCreated || res1.RunID == "" {
		t.Fatalf("opened failed: res=%+v err=%v", res1, err)
	}

	// 2. Duplicate delivery ID -> ignored with zero new runs.
	resDup, err := store.ProcessGitHubWebhook(ctx, "deliv-1", digest, ev1)
	if err != nil || !resDup.Duplicate || resDup.RunCreated || resDup.RunID != "" {
		t.Fatalf("duplicate failed: res=%+v err=%v", resDup, err)
	}

	// 2b. Different delivery ID for exact same (repo, PR, sha1, scenario) reuses existing run without incrementing RunCreated.
	resReplay, err := store.ProcessGitHubWebhook(ctx, "deliv-1b", digest, ev1)
	if err != nil || resReplay.Duplicate || resReplay.RunCreated || resReplay.RunID != res1.RunID {
		t.Fatalf("same-SHA redelivery should reuse run: res=%+v err=%v", resReplay, err)
	}

	// 3. Fork PR -> ignored fail-closed with zero new runs.
	evFork := &gh.ParsedEvent{EventType: "pull_request", Action: "opened", Repository: inst.Repository, PRNumber: 43, CommitSHA: sha1, IsFork: true}
	resFork, err := store.ProcessGitHubWebhook(ctx, "deliv-fork", digest, evFork)
	if err != nil || resFork.Status != "ignored" || resFork.RunID != "" {
		t.Fatalf("fork should be ignored: res=%+v err=%v", resFork, err)
	}

	// 4. PR synchronize with sha2 -> cancels obsolete sha1 run and queues sha2 run.
	ev2 := &gh.ParsedEvent{EventType: "pull_request", Action: "synchronize", Repository: inst.Repository, PRNumber: 42, CommitSHA: sha2}
	res2, err := store.ProcessGitHubWebhook(ctx, "deliv-2", digest, ev2)
	if err != nil || res2.Status != "processed" || res2.CancelledRuns != 1 || res2.RunID == "" || res2.RunID == res1.RunID {
		t.Fatalf("synchronize failed: res=%+v err=%v", res2, err)
	}
	oldRun, err := store.GetRun(ctx, res1.RunID)
	if err != nil || oldRun.Status != queue.RunCancelled {
		t.Fatalf("expected sha1 run cancelled, got %+v err=%v", oldRun, err)
	}

	// 5. PR closed -> cancels sha2 run.
	evClose := &gh.ParsedEvent{EventType: "pull_request", Action: "closed", Repository: inst.Repository, PRNumber: 42, CommitSHA: sha2}
	resClose, err := store.ProcessGitHubWebhook(ctx, "deliv-3", digest, evClose)
	if err != nil || resClose.Status != "processed" || resClose.CancelledRuns != 1 {
		t.Fatalf("closed failed: res=%+v err=%v", resClose, err)
	}
	newRun, err := store.GetRun(ctx, res2.RunID)
	if err != nil || newRun.Status != queue.RunCancelled {
		t.Fatalf("expected sha2 run cancelled, got %+v err=%v", newRun, err)
	}
}
