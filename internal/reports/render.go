package reports

import (
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"os"
	"path/filepath"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

const htmlReportTemplate = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>Faultline Report — {{.RunID}}</title>
  <style>
    body { background: #0B1020; color: #F1F5F9; font-family: Inter, system-ui, sans-serif; margin: 0; padding: 2rem; }
    .card { background: #182235; border: 1px solid #293548; border-radius: 10px; padding: 1.25rem; margin-bottom: 1rem; }
    .badge { display: inline-block; padding: 0.2rem 0.6rem; border-radius: 6px; font-weight: 700; font-size: 0.8rem; }
    .PASS { background: rgba(34,197,94,0.18); color: #22C55E; }
    .FAIL { background: rgba(239,68,68,0.18); color: #EF4444; }
    .ERROR, .INCONCLUSIVE { background: rgba(245,158,11,0.18); color: #F59E0B; }
    .SKIPPED { background: rgba(148,163,184,0.18); color: #94A3B8; }
    table { width: 100%; border-collapse: collapse; font-size: 0.9rem; }
    th, td { text-align: left; padding: 0.55rem; border-bottom: 1px solid #293548; }
    code { font-family: "JetBrains Mono", ui-monospace, monospace; font-size: 0.85rem; }
  </style>
</head>
<body>
  <div class="card">
    <span class="badge {{.Verdict}}">{{.Verdict}}</span>
    <h1>{{.Scenario}} — <code>{{.RunID}}</code></h1>
    <p>Project: <strong>{{.Project}}</strong> · Image: <code>{{.AppImage}}</code> · Seed: <code>{{.Seed}}</code> · Duration: <code>{{.DurationMS}} ms</code></p>
    {{if .InfraError}}<p style="color:#EF4444">Infrastructure error: {{.InfraError}}</p>{{end}}
  </div>
  <div class="card">
    <h2>Invariants</h2>
    <table>
      <thead><tr><th>Name</th><th>Verdict</th><th>Expected</th><th>Actual</th><th>Message</th></tr></thead>
      <tbody>
      {{range .Invariants}}
        <tr>
          <td><code>{{.Name}}</code></td>
          <td><span class="badge {{.Verdict}}">{{.Verdict}}</span></td>
          <td>{{.Expected}}</td>
          <td>{{.Actual}}</td>
          <td>{{.Message}}</td>
        </tr>
      {{end}}
      </tbody>
    </table>
  </div>
  {{if .Deploy}}
  <div class="card">
    <h2>Deploy Summary</h2>
    <p>
      Signal: <code>{{.Deploy.Signal}}</code> ·
      App Exit: <code>{{.Deploy.AppExitCode}}</code> ·
      OOM Killed: <code>{{.Deploy.AppOOMKilled}}</code> ·
      Drain: <code>{{.Deploy.DrainDurationMS}} ms</code>{{if .Deploy.DrainTimeoutExceeded}} <span class="badge FAIL">DRAIN TIMEOUT</span>{{end}} ·
      Readiness Gap: <code>{{.Deploy.ReadinessGapMS}} ms</code>{{if .Deploy.ReadinessUnrestored}} <span class="badge FAIL">UNRESTORED</span>{{end}} ·
      Recovery: <code>{{.Deploy.RecoveryTimeMS}} ms</code>
    </p>
    <p>
      Requests: <code>{{.Deploy.RequestsCompleted}}/{{.Deploy.RequestsAttempted}}</code> completed (<code>{{.Deploy.AvailabilityPct}}%</code>) ·
      In-flight interrupted: <code>{{.Deploy.InFlightInterrupted}}/{{.Deploy.InFlightAtShutdown}}</code> ·
      Recovered: <code>{{.Deploy.RequestsRecovered}}</code> ·
      Data violations: <code>{{.Deploy.DataViolations}}</code> ·
      Latency p50/p95/p99: <code>{{.Deploy.LatencyP50MS}}/{{.Deploy.LatencyP95MS}}/{{.Deploy.LatencyP99MS}} ms</code>
    </p>
  </div>
  {{end}}
  <div class="card">
    <h2>Requests</h2>
    <table>
      <thead><tr><th>#</th><th>Method</th><th>Path</th><th>Status</th><th>Outcome</th><th>In-Flight</th><th>Duration</th><th>Key</th><th>Error</th></tr></thead>
      <tbody>
      {{range .Requests}}
        <tr>
          <td>{{.Index}}</td>
          <td><code>{{.Method}}</code></td>
          <td><code>{{.Path}}</code></td>
          <td>{{.StatusCode}}</td>
          <td><code>{{.Outcome}}</code></td>
          <td>{{.InFlightAtShutdown}}</td>
          <td>{{.DurationMS}} ms</td>
          <td><code>{{.IdempotencyKey}}</code></td>
          <td>{{.Error}}</td>
        </tr>
      {{end}}
      </tbody>
    </table>
  </div>
  {{if .Containers}}
  <div class="card">
    <h2>Containers</h2>
    <table>
      <thead><tr><th>Name</th><th>Role</th><th>Status</th><th>Exit Code</th><th>OOM Killed</th></tr></thead>
      <tbody>
      {{range .Containers}}
        <tr>
          <td><code>{{.Name}}</code></td>
          <td><code>{{.Role}}</code></td>
          <td>{{.Status}}</td>
          <td>{{.ExitCode}}</td>
          <td>{{.OOMKilled}}</td>
        </tr>
      {{end}}
      </tbody>
    </table>
  </div>
  {{end}}
  <div class="card">
    <h2>Event Timeline ({{len .Events}} events)</h2>
    <table>
      <thead><tr><th>Seq</th><th>Offset (ms)</th><th>Component</th><th>Event</th><th>Correlation</th><th>Payload</th></tr></thead>
      <tbody>
      {{range .Events}}
        <tr>
          <td>{{.Sequence}}</td>
          <td>{{offsetMS .OffsetNS}}</td>
          <td><code>{{.Component}}</code></td>
          <td><code>{{.Type}}</code></td>
          <td><code>{{.CorrelationID}}</code></td>
          <td><code>{{payloadText .Payload}}</code></td>
        </tr>
      {{end}}
      </tbody>
    </table>
  </div>
</body>
</html>
`

var compiledHTML = template.Must(template.New("report").Funcs(template.FuncMap{
	"offsetMS": func(ns int64) string {
		return fmt.Sprintf("%.2f", float64(ns)/1e6)
	},
	"payloadText": func(raw json.RawMessage) string {
		return string(raw)
	},
}).Parse(htmlReportTemplate))

// FormatTerminal writes a human-readable CLI summary matching Faultline's report convention.
func FormatTerminal(w io.Writer, r *domain.RunReport) {
	fmt.Fprintf(w, "FAULTLINE %s\n", r.FaultlineVersion)
	fmt.Fprintf(w, "Run ID:   %s\n", r.RunID)
	fmt.Fprintf(w, "Scenario: %s (%s)\n", r.Scenario, r.ScenarioType)
	fmt.Fprintf(w, "Target:   %s (%s)\n", r.Project, r.AppImage)
	fmt.Fprintf(w, "Seed:     %d\n", r.Seed)
	fmt.Fprintf(w, "Duration: %d ms\n\n", r.DurationMS)

	if r.InfraError != "" {
		fmt.Fprintf(w, "[ERROR] infrastructure: %s\n", r.InfraError)
	}
	if d := r.Deploy; d != nil {
		fmt.Fprintf(w, "Deploy: signal=%s exit=%d oom_killed=%t drain=%dms drain_timeout=%t readiness_gap=%dms recovery=%dms\n",
			d.Signal, d.AppExitCode, d.AppOOMKilled, d.DrainDurationMS, d.DrainTimeoutExceeded, d.ReadinessGapMS, d.RecoveryTimeMS)
		fmt.Fprintf(w, "Traffic: attempted=%d completed=%d failed=%d timed_out=%d recovered=%d in_flight=%d (interrupted=%d completed=%d) availability=%.2f%% p50/p95/p99=%d/%d/%dms data_violations=%d\n\n",
			d.RequestsAttempted, d.RequestsCompleted, d.RequestsFailed, d.RequestsTimedOut, d.RequestsRecovered,
			d.InFlightAtShutdown, d.InFlightInterrupted, d.InFlightCompleted, d.AvailabilityPct,
			d.LatencyP50MS, d.LatencyP95MS, d.LatencyP99MS, d.DataViolations)
	}
	for _, inv := range r.Invariants {
		fmt.Fprintf(w, "[%-12s] %s", inv.Verdict, inv.Name)
		if inv.Actual != "" {
			fmt.Fprintf(w, " — %s", inv.Actual)
		} else if inv.Message != "" {
			fmt.Fprintf(w, " — %s", inv.Message)
		}
		fmt.Fprintln(w)
		if inv.Expected != "" && inv.Verdict != domain.VerdictPass {
			fmt.Fprintf(w, "               expected: %s\n", inv.Expected)
		}
	}
	fmt.Fprintf(w, "\nRESULT: %s (exit %d)\n", r.Verdict, r.ExitCode)
	if len(r.Artifacts) > 0 {
		fmt.Fprintf(w, "Artifacts: %s\n", filepath.Dir(r.Artifacts[0]))
	}
}

// WriteArtifacts saves report.json, events.jsonl, and report.html into outDir.
func WriteArtifacts(outDir string, r *domain.RunReport) ([]string, error) {
	if err := os.MkdirAll(outDir, 0o750); err != nil {
		return nil, fmt.Errorf("create artifact directory: %w", err)
	}

	jsonPath := filepath.Join(outDir, "report.json")
	eventsPath := filepath.Join(outDir, "events.jsonl")
	htmlPath := filepath.Join(outDir, "report.html")
	artifacts := append([]string{jsonPath, eventsPath, htmlPath}, r.Artifacts...)
	prevArtifacts := r.Artifacts
	r.Artifacts = artifacts

	jBytes, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		r.Artifacts = prevArtifacts
		return nil, fmt.Errorf("marshal report.json: %w", err)
	}
	if err := writeFileAtomic(jsonPath, func(w io.Writer) error {
		_, err := w.Write(jBytes)
		return err
	}); err != nil {
		r.Artifacts = prevArtifacts
		return nil, fmt.Errorf("write report.json: %w", err)
	}

	if err := writeFileAtomic(eventsPath, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		for _, ev := range r.Events {
			if err := enc.Encode(ev); err != nil {
				return fmt.Errorf("write event line: %w", err)
			}
		}
		return nil
	}); err != nil {
		r.Artifacts = prevArtifacts
		return nil, fmt.Errorf("write events.jsonl: %w", err)
	}

	if err := writeFileAtomic(htmlPath, func(w io.Writer) error {
		if err := compiledHTML.Execute(w, r); err != nil {
			return fmt.Errorf("render report.html: %w", err)
		}
		return nil
	}); err != nil {
		r.Artifacts = prevArtifacts
		return nil, fmt.Errorf("write report.html: %w", err)
	}
	return artifacts, nil
}

func writeFileAtomic(targetPath string, writeFn func(io.Writer) error) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".faultline-artifact-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := writeFn(tmp); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	tmpPath = ""
	return nil
}
