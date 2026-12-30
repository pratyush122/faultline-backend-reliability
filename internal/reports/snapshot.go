package reports

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const (
	MaxReportFileBytes        = 16 << 20 // 16 MiB per input report
	MaxSnapshotReports        = 100
	MaxSnapshotAggregateBytes = 64 << 20 // 64 MiB total input bytes
)

// ErrSnapshotIO wraps filesystem errors encountered while writing snapshot output so CLI callers
// can distinguish infrastructure failures (exit 3) from invalid input reports (exit 2).
var ErrSnapshotIO = errors.New("snapshot write failed")

// DemoSnapshot is the portable, redacted JSON bundle powering Phase 10's static-demo dashboard on GitHub Pages.
type DemoSnapshot struct {
	SchemaVersion    string             `json:"schema_version"`
	FaultlineVersion string             `json:"faultline_version"`
	GeneratedAt      time.Time          `json:"generated_at"`
	Runs             []domain.RunReport `json:"runs"`
}

// WriteDemoSnapshot reads one or more real CI-captured report.json files, double-redacts all
// headers, paths, invariants, error strings, and event payloads, strips host artifact paths,
// and atomically writes a single 0600 snapshot JSON file.
func WriteDemoSnapshot(outPath, faultlineVersion string, reportPaths []string) (*DemoSnapshot, error) {
	if strings.TrimSpace(outPath) == "" {
		return nil, errors.New("snapshot output path must not be empty")
	}
	if len(reportPaths) == 0 {
		return nil, errors.New("at least one report.json path is required")
	}
	if len(reportPaths) > MaxSnapshotReports {
		return nil, fmt.Errorf("too many reports (%d > %d)", len(reportPaths), MaxSnapshotReports)
	}

	runs := make([]domain.RunReport, 0, len(reportPaths))
	seen := make(map[string]struct{}, len(reportPaths))
	var aggregateBytes int64
	for _, p := range reportPaths {
		f, err := os.Open(p)
		if err != nil {
			return nil, fmt.Errorf("open report %q: %w", p, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(f, MaxReportFileBytes+1))
		_ = f.Close()
		if readErr != nil {
			return nil, fmt.Errorf("read report %q: %w", p, readErr)
		}
		if len(data) > MaxReportFileBytes {
			return nil, fmt.Errorf("report %q exceeds max size of %d bytes", p, MaxReportFileBytes)
		}
		aggregateBytes += int64(len(data))
		if aggregateBytes > MaxSnapshotAggregateBytes {
			return nil, fmt.Errorf("aggregate report size exceeds max %d bytes", MaxSnapshotAggregateBytes)
		}

		var rep domain.RunReport
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rep); err != nil {
			return nil, fmt.Errorf("decode report %q: %w", p, err)
		}
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("decode report %q: unexpected trailing JSON data", p)
		}
		if rep.SchemaVersion != "1" {
			return nil, fmt.Errorf("report %q has unsupported schema_version %q", p, rep.SchemaVersion)
		}
		if strings.TrimSpace(rep.RunID) == "" {
			return nil, fmt.Errorf("report %q is missing run_id", p)
		}
		if _, dup := seen[rep.RunID]; dup {
			return nil, fmt.Errorf("duplicate run_id %q in report %q", rep.RunID, p)
		}
		seen[rep.RunID] = struct{}{}

		clean, err := sanitizeRunReport(rep)
		if err != nil {
			return nil, fmt.Errorf("sanitize report %q: %w", p, err)
		}
		runs = append(runs, clean)
	}

	snap := &DemoSnapshot{
		SchemaVersion:    "1",
		FaultlineVersion: faultlineVersion,
		GeneratedAt:      time.Now().UTC(),
		Runs:             runs,
	}

	encoded, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal snapshot: %w", err)
	}

	dir := filepath.Dir(outPath)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("%w: create directory %q: %v", ErrSnapshotIO, dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".snapshot-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("%w: create temp file: %v", ErrSnapshotIO, err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() { _ = os.Remove(tmpPath) }
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		return nil, fmt.Errorf("%w: write temp file: %v", ErrSnapshotIO, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanupTmp()
		return nil, fmt.Errorf("%w: sync temp file: %v", ErrSnapshotIO, err)
	}
	if err := tmp.Close(); err != nil {
		cleanupTmp()
		return nil, fmt.Errorf("%w: close temp file: %v", ErrSnapshotIO, err)
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		cleanupTmp()
		return nil, fmt.Errorf("%w: rename %q: %v", ErrSnapshotIO, outPath, err)
	}
	return snap, nil
}

func sanitizeRunReport(rep domain.RunReport) (domain.RunReport, error) {
	rep.AppImage = telemetry.RedactDSN(rep.AppImage)
	rep.InfraError = telemetry.RedactDSN(rep.InfraError)

	reqs := make([]domain.RequestRecord, len(rep.Requests))
	for i, r := range rep.Requests {
		cp := r
		cp.CorrelationID = telemetry.RedactDSN(r.CorrelationID)
		cp.Path = telemetry.SanitizePath(r.Path)
		cp.IdempotencyKey = telemetry.RedactDSN(r.IdempotencyKey)
		cp.Headers = telemetry.RedactHeaders(r.Headers)
		cp.Error = telemetry.RedactDSN(r.Error)
		reqs[i] = cp
	}
	rep.Requests = reqs

	if rep.Invariants != nil {
		invs := make([]domain.InvariantResult, len(rep.Invariants))
		for i, inv := range rep.Invariants {
			cp := inv
			cp.Expected = telemetry.RedactDSN(inv.Expected)
			cp.Actual = telemetry.RedactDSN(inv.Actual)
			cp.Message = telemetry.RedactDSN(inv.Message)
			if inv.Evidence != nil {
				if red, ok := telemetry.RedactAny(inv.Evidence).(map[string]any); ok {
					cp.Evidence = red
				}
			}
			invs[i] = cp
		}
		rep.Invariants = invs
	}

	evs := make([]domain.Event, len(rep.Events))
	for i, ev := range rep.Events {
		cp := ev
		cp.CorrelationID = telemetry.RedactDSN(ev.CorrelationID)
		if len(ev.Payload) > 0 {
			dec := json.NewDecoder(bytes.NewReader(ev.Payload))
			dec.UseNumber()
			var decoded any
			if err := dec.Decode(&decoded); err != nil {
				return domain.RunReport{}, fmt.Errorf("decode event %d payload: %w", ev.Sequence, err)
			}
			var extra any
			if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
				return domain.RunReport{}, fmt.Errorf("event %d payload contains trailing JSON", ev.Sequence)
			}
			redacted, err := json.Marshal(telemetry.RedactAny(decoded))
			if err != nil {
				return domain.RunReport{}, fmt.Errorf("marshal redacted event %d payload: %w", ev.Sequence, err)
			}
			cp.Payload = redacted
		}
		evs[i] = cp
	}
	rep.Events = evs

	if len(rep.Artifacts) > 0 {
		stripped := make([]string, 0, len(rep.Artifacts))
		for _, a := range rep.Artifacts {
			base := path.Base(strings.ReplaceAll(a, "\\", "/"))
			if base == "" || base == "." || base == "/" {
				continue
			}
			stripped = append(stripped, base)
		}
		rep.Artifacts = stripped
	}
	return rep, nil
}
