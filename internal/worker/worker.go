package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pratyush122/faultline-backend-reliability/internal/artifacts"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

// Executor runs a single claimed job, writing optional artifacts into outDir (owned by Worker until ingestion completes).
// An application invariant FAIL should return (report, nil) so the job succeeds while the run records FAIL.
type Executor func(ctx context.Context, cj *queue.ClaimedJob, outDir string) (*domain.RunReport, error)

// Options configures a single durable Faultline worker loop.
type Options struct {
	WorkerID          string
	Version           string
	PollInterval      time.Duration
	LeaseDuration     time.Duration
	HeartbeatInterval time.Duration
	BaseBackoff       time.Duration
	ReaperInterval    time.Duration
	TempRoot          string
	Capabilities      map[string]any
	ArtifactStore     *artifacts.Store
	Logger            *slog.Logger
}

// Worker claims jobs from PostgreSQL with FOR UPDATE SKIP LOCKED, renews leases under fencing,
// listens on LISTEN/NOTIFY as a wake-up hint, and shuts down gracefully without losing active runs.
type Worker struct {
	store  *queue.Store
	execFn Executor
	opts   Options
	logger *slog.Logger
}

func New(store *queue.Store, execFn Executor, opts Options) (*Worker, error) {
	if store == nil {
		return nil, errors.New("queue store is required")
	}
	if execFn == nil {
		return nil, errors.New("executor function is required")
	}
	if opts.WorkerID == "" {
		return nil, errors.New("worker ID is required")
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = 1 * time.Second
	}
	if opts.LeaseDuration <= 0 {
		opts.LeaseDuration = queue.DefaultLeaseDur
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = opts.LeaseDuration / 6
		if opts.HeartbeatInterval < 20*time.Millisecond {
			opts.HeartbeatInterval = 20 * time.Millisecond
		}
		if opts.HeartbeatInterval > 10*time.Second {
			opts.HeartbeatInterval = 10 * time.Second
		}
	}
	if opts.BaseBackoff <= 0 {
		opts.BaseBackoff = 2 * time.Second
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Worker{
		store:  store,
		execFn: execFn,
		opts:   opts,
		logger: logger,
	}, nil
}

// Run registers the worker and loops (concurrency = 1) until ctx is canceled.
func (w *Worker) Run(ctx context.Context) error {
	capsJSON, err := json.Marshal(w.opts.Capabilities)
	if err != nil || string(capsJSON) == "null" {
		capsJSON = []byte(`{}`)
	}
	if _, err := w.store.RegisterWorker(ctx, w.opts.WorkerID, w.opts.Version, capsJSON); err != nil {
		return fmt.Errorf("register worker %q: %w", w.opts.WorkerID, err)
	}

	wakeCh := make(chan struct{}, 1)
	var bgWG sync.WaitGroup
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		w.listenLoop(ctx, wakeCh)
	}()
	defer func() {
		bgWG.Wait()
		offCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = w.store.HeartbeatWorker(offCtx, w.opts.WorkerID, queue.WorkerOffline)
	}()

	pollTicker := time.NewTicker(w.opts.PollInterval)
	defer pollTicker.Stop()

	var reaperC <-chan time.Time
	if w.opts.ReaperInterval > 0 {
		rt := time.NewTicker(w.opts.ReaperInterval)
		defer rt.Stop()
		reaperC = rt.C
	}

	w.logger.Info("worker started", "worker_id", w.opts.WorkerID, "poll_interval", w.opts.PollInterval.String(), "lease_duration", w.opts.LeaseDuration.String())

	for {
		if ctx.Err() != nil {
			return nil
		}

		// Non-blocking reaper check so heavy job backlogs never starve expired lease recovery.
		if reaperC != nil {
			select {
			case <-reaperC:
				if n, rErr := w.store.ReapExpiredLeases(ctx, w.opts.BaseBackoff); rErr != nil && ctx.Err() == nil {
					w.logger.Error("reap expired leases failed", "error", telemetry.SafeError(rErr))
				} else if n > 0 {
					w.logger.Info("reaped expired leases", "count", n)
				}
			default:
			}
		}

		cj, err := w.store.ClaimNext(ctx, w.opts.WorkerID, w.opts.LeaseDuration)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			w.logger.Error("claim job failed", "worker_id", w.opts.WorkerID, "error", telemetry.SafeError(err))
		} else if cj != nil {
			w.processJob(ctx, cj)
			continue
		}

		// Keep heartbeat fresh while idle.
		_, _ = w.store.HeartbeatWorker(ctx, w.opts.WorkerID, queue.WorkerOnline)

		select {
		case <-ctx.Done():
			return nil
		case <-wakeCh:
		case <-pollTicker.C:
		case <-reaperC:
			if n, rErr := w.store.ReapExpiredLeases(ctx, w.opts.BaseBackoff); rErr != nil && ctx.Err() == nil {
				w.logger.Error("reap expired leases failed", "error", telemetry.SafeError(rErr))
			} else if n > 0 {
				w.logger.Info("reaped expired leases", "count", n)
			}
		}
	}
}

func (w *Worker) listenLoop(ctx context.Context, wakeCh chan<- struct{}) {
	for ctx.Err() == nil {
		conn, err := w.store.Pool().Acquire(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		_, err = conn.Exec(ctx, "LISTEN "+queue.NotifyChannel)
		if err != nil {
			conn.Release()
			if ctx.Err() != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
			continue
		}
		broken := false
		for ctx.Err() == nil {
			waitCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			_, waitErr := conn.Conn().WaitForNotification(waitCtx)
			cancel()
			if waitErr == nil {
				select {
				case wakeCh <- struct{}{}:
				default:
				}
				continue
			}
			if errors.Is(waitErr, context.DeadlineExceeded) && ctx.Err() == nil {
				continue
			}
			if ctx.Err() == nil {
				broken = true
			}
			break
		}
		if broken {
			_ = conn.Conn().Close(context.Background())
		} else {
			unCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_, _ = conn.Exec(unCtx, "UNLISTEN "+queue.NotifyChannel)
			cancel()
		}
		conn.Release()
		if broken && ctx.Err() == nil {
			select {
			case <-ctx.Done():
			case <-time.After(1 * time.Second):
			}
		}
	}
}

func (w *Worker) processJob(parentCtx context.Context, cj *queue.ClaimedJob) {
	if cj.CancelRequested {
		finCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = w.store.FailJob(finCtx, cj.Job, "cancelled before execution", true, true, w.opts.BaseBackoff)
		return
	}

	if err := w.store.StartJob(parentCtx, cj.Job, w.opts.LeaseDuration); err != nil {
		if parentCtx.Err() != nil && !errors.Is(err, queue.ErrLeaseLost) {
			finCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = w.store.RequeueOnShutdown(finCtx, cj.Job, "worker shutting down before start; requeued")
		}
		w.logger.Warn("start job rejected", "job_id", cj.Job.ID, "fence_token", cj.Job.FenceToken, "error", telemetry.SafeError(err))
		return
	}

	tempRoot := w.opts.TempRoot
	if tempRoot == "" && w.opts.ArtifactStore != nil {
		tempRoot = filepath.Join(w.opts.ArtifactStore.Root(), ".tmp")
	}
	if tempRoot != "" {
		_ = os.MkdirAll(tempRoot, 0o750)
	}
	tmpOut, err := os.MkdirTemp(tempRoot, "faultline-job-*")
	if err != nil {
		finCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if parentCtx.Err() != nil {
			_ = w.store.RequeueOnShutdown(finCtx, cj.Job, "worker shutting down; requeued")
		} else {
			_ = w.store.FailJob(finCtx, cj.Job, "create job temp dir: "+telemetry.SafeError(err), false, false, w.opts.BaseBackoff)
		}
		return
	}
	// Owned by Worker so artifacts survive until after fenced ingestion completes.
	defer func() { _ = os.RemoveAll(tmpOut) }()

	jobCtx, cancelJob := context.WithCancel(parentCtx)
	var leaseLost atomic.Bool
	var cancelSeen atomic.Bool

	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(w.opts.HeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-jobCtx.Done():
				return
			case <-ticker.C:
				renewCtx, cancel := context.WithTimeout(context.Background(), min(5*time.Second, w.opts.LeaseDuration/2+50*time.Millisecond))
				cancelReq, err := w.store.RenewLease(renewCtx, cj.Job, w.opts.LeaseDuration)
				cancel()
				if err != nil {
					if errors.Is(err, queue.ErrLeaseLost) {
						leaseLost.Store(true)
						w.logger.Warn("lease lost during heartbeat; cancelling job", "job_id", cj.Job.ID, "fence_token", cj.Job.FenceToken)
						cancelJob()
						return
					}
					w.logger.Warn("lease renewal error", "job_id", cj.Job.ID, "error", telemetry.SafeError(err))
					continue
				}
				if cancelReq {
					cancelSeen.Store(true)
					w.logger.Info("cancel requested for active job", "job_id", cj.Job.ID, "run_id", cj.RunID)
					cancelJob()
					return
				}
			}
		}
	}()

	rep, execErr := w.execFn(jobCtx, cj, filepath.Join(tmpOut, cj.RunID))
	cancelJob()
	<-hbDone

	// Never attempt to persist if another worker owns the fenced lease.
	if leaseLost.Load() {
		return
	}

	finCtx, cancelFin := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelFin()

	// Graceful worker shutdown requeues the job WITHOUT consuming an attempt or incrementing failed_jobs.
	if parentCtx.Err() != nil && !cancelSeen.Load() {
		if err := w.store.RequeueOnShutdown(finCtx, cj.Job, "worker shutting down; requeued"); err != nil && !errors.Is(err, queue.ErrLeaseLost) {
			w.logger.Error("requeue on shutdown failed", "job_id", cj.Job.ID, "error", telemetry.SafeError(err))
		}
		return
	}

	if cancelSeen.Load() {
		if err := w.store.FailJob(finCtx, cj.Job, "cancelled by user request", true, true, w.opts.BaseBackoff); err != nil && !errors.Is(err, queue.ErrLeaseLost) {
			w.logger.Error("mark cancelled failed", "job_id", cj.Job.ID, "error", telemetry.SafeError(err))
		}
		return
	}

	if rep != nil && execErr == nil && rep.Verdict != domain.VerdictError {
		var storedArts []queue.CompletedArtifact
		if w.opts.ArtifactStore != nil {
			storedArts = w.ingestArtifactsFenced(cj.RunID, cj.Job.FenceToken, rep.Artifacts)
		}
		if err := w.store.CompleteJob(finCtx, cj.Job, queue.ReportPayload{
			Report:    rep,
			Artifacts: storedArts,
		}); err != nil {
			var pgErr *pgconn.PgError
			definitePreCommit := errors.Is(err, queue.ErrLeaseLost) || errors.Is(err, queue.ErrInvalidInput) || errors.As(err, &pgErr)
			// Never delete staged artifacts on ambiguous timeout/transport errors where tx.Commit may already have succeeded.
			if definitePreCommit && w.opts.ArtifactStore != nil && len(storedArts) > 0 {
				_ = w.opts.ArtifactStore.DeleteFenceDir(cj.RunID, cj.Job.FenceToken)
			}
			if errors.Is(err, queue.ErrLeaseLost) {
				w.logger.Warn("complete job fenced out (ErrLeaseLost)", "job_id", cj.Job.ID, "fence_token", cj.Job.FenceToken)
			} else {
				w.logger.Error("complete job failed", "job_id", cj.Job.ID, "ambiguous_commit", !definitePreCommit, "error", telemetry.SafeError(err))
			}
			return
		}
		w.logger.Info("job completed", "job_id", cj.Job.ID, "run_id", cj.RunID, "verdict", rep.Verdict, "exit_code", rep.ExitCode)
		return
	}

	errMsg := "executor returned infrastructure error"
	if execErr != nil {
		errMsg = telemetry.SafeError(execErr)
	} else if rep != nil && rep.InfraError != "" {
		errMsg = rep.InfraError
	}
	if err := w.store.FailJob(finCtx, cj.Job, errMsg, false, false, w.opts.BaseBackoff); err != nil && !errors.Is(err, queue.ErrLeaseLost) {
		w.logger.Error("fail job update failed", "job_id", cj.Job.ID, "error", telemetry.SafeError(err))
	}
}

func (w *Worker) ingestArtifactsFenced(runID string, fenceToken int64, paths []string) []queue.CompletedArtifact {
	out := make([]queue.CompletedArtifact, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		base := filepath.Base(p)
		if _, dup := seen[base]; dup {
			continue
		}
		if _, _, err := artifacts.ValidateFile(runID, base); err != nil {
			continue
		}
		meta, err := w.opts.ArtifactStore.SaveFromFileFenced(runID, fenceToken, base, p)
		if err != nil {
			w.logger.Warn("ingest artifact failed", "run_id", runID, "fence_token", fenceToken, "filename", base, "error", telemetry.SafeError(err))
			continue
		}
		seen[base] = struct{}{}
		out = append(out, queue.CompletedArtifact{
			Kind:        meta.Kind,
			Filename:    meta.Filename,
			ContentType: meta.ContentType,
			SizeBytes:   meta.SizeBytes,
			SHA256:      meta.SHA256,
			StoragePath: meta.StoragePath,
		})
	}
	return out
}
