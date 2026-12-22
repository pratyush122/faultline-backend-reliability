package reports

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const MaxReportFileBytes = 16 << 20 // 16 MiB

// DemoSnapshot is the portable, redacted JSON bundle powering Phase 10's static-demo dashboard on GitHub Pages.
type DemoSnapshot struct {
	SchemaVersion    string             `json:"schema_version"`
	FaultlineVersion string             `json:"faultline_version"`
	GeneratedAt      time.Time          `json:"generated_at"`
	Runs             []domain.RunReport `json:"runs"`
}

// WriteDemoSnapshot reads one or more real CI-captured report.json files, double-redacts all
// headers, error strings, and event payloads, and writes a single snapshot JSON file.
func WriteDemoSnapshot(outPath, faultlineVersion string, reportPaths []string) (*DemoSnapshot, error) {
	if len(reportPaths) == 0 {
		return nil, errors.New("at least one report.json path is required")
	}

	runs := make([]domain.RunReport, 0, len(reportPaths))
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

		var rep domain.RunReport
		if err := json.Unmarshal(data, &rep); err != nil {
			return nil, fmt.Errorf("decode report %q: %w", p, err)
		}
		if rep.RunID == "" {
			return nil, fmt.Errorf("report %q is missing run_id", p)
		}
		runs = append(runs, sanitizeRunReport(rep))
	}

	snap := &DemoSnapshot{
		SchemaVersion:    "1",
		FaultlineVersion: faultlineVersion,
		GeneratedAt:      time.Now().UTC(),
		Runs:             runs,
	}

	if err := os.MkdirAll(filepath.Dir(outPath), 0o750); err != nil {
		return nil, fmt.Errorf("create snapshot directory: %w", err)
	}
	encoded, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal snapshot: %w", err)
	}
	if err := os.WriteFile(outPath, encoded, 0o600); err != nil {
		return nil, fmt.Errorf("write snapshot %q: %w", outPath, err)
	}
	return snap, nil
}

func sanitizeRunReport(rep domain.RunReport) domain.RunReport {
	rep.InfraError = telemetry.RedactDSN(rep.InfraError)

	reqs := make([]domain.RequestRecord, len(rep.Requests))
	for i, r := range rep.Requests {
		cp := r
		cp.Headers = telemetry.RedactHeaders(r.Headers)
		cp.Error = telemetry.RedactDSN(r.Error)
		reqs[i] = cp
	}
	rep.Requests = reqs

	evs := make([]domain.Event, len(rep.Events))
	for i, ev := range rep.Events {
		cp := ev
		if len(ev.Payload) > 0 {
			var decoded any
			if err := json.Unmarshal(ev.Payload, &decoded); err == nil {
				if redacted, err := json.Marshal(telemetry.RedactAny(decoded)); err == nil {
					cp.Payload = redacted
				}
			}
		}
		evs[i] = cp
	}
	rep.Events = evs
	return rep
}
