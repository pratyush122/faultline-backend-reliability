package reports

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const (
	SARIFSchemaURI          = "https://json.schemastore.org/sarif-2.1.0.json"
	SARIFVersion            = "2.1.0"
	SARIFToolName           = "Faultline"
	FaultlineInformationURI = "https://github.com/pratyush122/faultline-backend-reliability"
	sarifInfraErrorRuleID   = "infra_error"
	defaultSARIFArtifactURI = "faultline.yaml"
)

// ErrSARIFIO wraps filesystem errors encountered while writing SARIF output so CLI callers
// can distinguish infrastructure/output failures (exit 3) from invalid input reports (exit 2).
var ErrSARIFIO = errors.New("sarif write failed")

// SARIFLog is an OASIS SARIF v2.1.0 log document suitable for GitHub Code Scanning.
type SARIFLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []SARIFRun `json:"runs"`
}

// SARIFRun represents one aggregated Faultline analysis run within a SARIF log.
type SARIFRun struct {
	Tool    SARIFTool     `json:"tool"`
	Results []SARIFResult `json:"results"`
}

// SARIFTool identifies the producer tool for a SARIF run.
type SARIFTool struct {
	Driver SARIFDriver `json:"driver"`
}

// SARIFDriver contains tool metadata and deduplicated rule definitions.
type SARIFDriver struct {
	Name           string      `json:"name"`
	Version        string      `json:"version,omitempty"`
	InformationURI string      `json:"informationUri"`
	Rules          []SARIFRule `json:"rules"`
}

// SARIFRule describes one Faultline invariant or infrastructure failure rule.
type SARIFRule struct {
	ID                   string                       `json:"id"`
	ShortDescription     SARIFMessage                 `json:"shortDescription"`
	FullDescription      SARIFMessage                 `json:"fullDescription"`
	DefaultConfiguration *SARIFReportingConfiguration `json:"defaultConfiguration,omitempty"`
}

// SARIFReportingConfiguration records the default severity level for a rule.
type SARIFReportingConfiguration struct {
	Level string `json:"level"`
}

// SARIFResult records a single non-PASS, non-SKIPPED invariant or infrastructure finding.
type SARIFResult struct {
	RuleID              string            `json:"ruleId"`
	RuleIndex           int               `json:"ruleIndex"`
	Level               string            `json:"level"`
	Message             SARIFMessage      `json:"message"`
	Locations           []SARIFLocation   `json:"locations"`
	PartialFingerprints map[string]string `json:"partialFingerprints"`
	Properties          map[string]any    `json:"properties,omitempty"`
}

// SARIFMessage wraps human-readable text in SARIF format.
type SARIFMessage struct {
	Text string `json:"text"`
}

// SARIFLocation locates a finding relative to a Faultline config or sanitized run artifact.
type SARIFLocation struct {
	PhysicalLocation SARIFPhysicalLocation `json:"physicalLocation"`
}

// SARIFPhysicalLocation identifies an artifact URI and optional region.
type SARIFPhysicalLocation struct {
	ArtifactLocation SARIFArtifactLocation `json:"artifactLocation"`
	Region           *SARIFRegion          `json:"region,omitempty"`
}

// SARIFArtifactLocation carries a relative, host-path-stripped URI.
type SARIFArtifactLocation struct {
	URI string `json:"uri"`
}

// SARIFRegion provides a 1-based line anchor for inline annotation compatibility.
type SARIFRegion struct {
	StartLine int `json:"startLine"`
}

type ruleDescription struct {
	short string
	full  string
}

var builtinRuleDescriptions = map[string]ruleDescription{
	"one_order_per_checkout": {
		short: "At most one order per checkout idempotency key",
		full:  "Verifies that no logical checkout idempotency key produces duplicate orders in the checkout database.",
	},
	"one_charge_per_checkout": {
		short: "At most one succeeded charge per checkout reference",
		full:  "Verifies that no logical checkout reference produces multiple succeeded charges in the independent payment ledger.",
	},
	"inventory_consistent": {
		short: "Inventory remains non-negative and matches completed orders",
		full:  "Verifies that product stock never goes negative and equals initial stock minus completed order quantities.",
	},
	"payment_order_reconciled": {
		short: "Completed orders reconcile 1-to-1 with succeeded charges",
		full:  "Verifies 1-to-1 consistency of idempotency key, amount, and currency between completed orders and succeeded payment charges.",
	},
	sarifInfraErrorRuleID: {
		short: "Faultline infrastructure or execution error",
		full:  "Indicates that a Faultline scenario failed to execute or evaluate due to an infrastructure error rather than a verified invariant pass.",
	},
}

// BuildSARIF converts one or more Faultline RunReports into a redacted OASIS SARIF v2.1.0 log.
// Only non-PASS, non-SKIPPED invariant outcomes are emitted as results (FAIL -> "error",
// ERROR/INCONCLUSIVE/unknown -> "warning"), plus an infra_error warning when a report has
// an infra_error and no emitted invariant results.
func BuildSARIF(reps []*domain.RunReport) (*SARIFLog, error) {
	rules := make([]SARIFRule, 0)
	ruleIndex := make(map[string]int)
	results := make([]SARIFResult, 0)

	ensureRule := func(ruleID, level string) int {
		if idx, ok := ruleIndex[ruleID]; ok {
			if level == "error" && rules[idx].DefaultConfiguration != nil && rules[idx].DefaultConfiguration.Level != "error" {
				rules[idx].DefaultConfiguration.Level = "error"
			}
			return idx
		}
		desc, ok := builtinRuleDescriptions[ruleID]
		if !ok {
			desc = ruleDescription{
				short: fmt.Sprintf("Faultline invariant: %s", ruleID),
				full:  fmt.Sprintf("Persistent-data reliability invariant %q evaluated by Faultline.", ruleID),
			}
		}
		idx := len(rules)
		ruleIndex[ruleID] = idx
		rules = append(rules, SARIFRule{
			ID:               ruleID,
			ShortDescription: SARIFMessage{Text: desc.short},
			FullDescription:  SARIFMessage{Text: desc.full},
			DefaultConfiguration: &SARIFReportingConfiguration{
				Level: level,
			},
		})
		return idx
	}

	var toolVersion string
	for i, rep := range reps {
		if rep == nil {
			return nil, fmt.Errorf("report at index %d is nil", i)
		}
		if toolVersion == "" {
			toolVersion = strings.TrimSpace(telemetry.RedactDSN(rep.FaultlineVersion))
		}

		artifactURI := sarifArtifactURI(rep)
		emittedForReport := false

		for _, inv := range rep.Invariants {
			level, include := sarifLevelForVerdict(inv.Verdict)
			if !include {
				continue
			}
			emittedForReport = true

			ruleID := sanitizeRuleID(inv.Name)
			rIdx := ensureRule(ruleID, level)
			msg := formatInvariantSARIFMessage(ruleID, inv)
			props := map[string]any{
				"run_id":        telemetry.RedactDSN(rep.RunID),
				"scenario":      telemetry.RedactDSN(rep.Scenario),
				"scenario_type": telemetry.RedactDSN(rep.ScenarioType),
				"verdict":       telemetry.RedactDSN(string(inv.Verdict)),
			}
			if exp := telemetry.RedactDSN(inv.Expected); exp != "" {
				props["expected"] = exp
			}
			if act := telemetry.RedactDSN(inv.Actual); act != "" {
				props["actual"] = act
			}

			results = append(results, SARIFResult{
				RuleID:    ruleID,
				RuleIndex: rIdx,
				Level:     level,
				Message:   SARIFMessage{Text: msg},
				Locations: []SARIFLocation{
					{
						PhysicalLocation: SARIFPhysicalLocation{
							ArtifactLocation: SARIFArtifactLocation{URI: artifactURI},
							Region:           &SARIFRegion{StartLine: 1},
						},
					},
				},
				PartialFingerprints: map[string]string{
					"primaryLocationLineHash": sarifFingerprint(ruleID, rep.Project, rep.Scenario, rep.ScenarioType, artifactURI),
				},
				Properties: props,
			})
		}

		if !emittedForReport && strings.TrimSpace(rep.InfraError) != "" {
			rIdx := ensureRule(sarifInfraErrorRuleID, "warning")
			verdictStr := string(rep.Verdict)
			if strings.TrimSpace(verdictStr) == "" {
				verdictStr = string(domain.VerdictError)
			}
			infraMsg := telemetry.RedactDSN(fmt.Sprintf("[ERROR] %s: %s", sarifInfraErrorRuleID, telemetry.RedactDSN(rep.InfraError)))
			props := map[string]any{
				"run_id":        telemetry.RedactDSN(rep.RunID),
				"scenario":      telemetry.RedactDSN(rep.Scenario),
				"scenario_type": telemetry.RedactDSN(rep.ScenarioType),
				"verdict":       telemetry.RedactDSN(verdictStr),
			}
			results = append(results, SARIFResult{
				RuleID:    sarifInfraErrorRuleID,
				RuleIndex: rIdx,
				Level:     "warning",
				Message:   SARIFMessage{Text: infraMsg},
				Locations: []SARIFLocation{
					{
						PhysicalLocation: SARIFPhysicalLocation{
							ArtifactLocation: SARIFArtifactLocation{URI: artifactURI},
							Region:           &SARIFRegion{StartLine: 1},
						},
					},
				},
				PartialFingerprints: map[string]string{
					"primaryLocationLineHash": sarifFingerprint(sarifInfraErrorRuleID, rep.Project, rep.Scenario, rep.ScenarioType, artifactURI),
				},
				Properties: props,
			})
		}
	}

	return &SARIFLog{
		Schema:  SARIFSchemaURI,
		Version: SARIFVersion,
		Runs: []SARIFRun{
			{
				Tool: SARIFTool{
					Driver: SARIFDriver{
						Name:           SARIFToolName,
						Version:        toolVersion,
						InformationURI: FaultlineInformationURI,
						Rules:          rules,
					},
				},
				Results: results,
			},
		},
	}, nil
}

// WriteSARIF encodes a SARIF v2.1.0 log built from reps onto w with deterministic formatting.
func WriteSARIF(w io.Writer, reps []*domain.RunReport) error {
	if w == nil {
		return errors.New("sarif output writer must not be nil")
	}
	logDoc, err := BuildSARIF(reps)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(logDoc); err != nil {
		return fmt.Errorf("encode sarif log: %w", err)
	}
	return nil
}

// WriteSARIFFile atomically writes a SARIF v2.1.0 log to outPath, refusing directories and symlinks.
func WriteSARIFFile(outPath string, reps []*domain.RunReport) error {
	trimmed := strings.TrimSpace(outPath)
	if trimmed == "" {
		return fmt.Errorf("%w: output path must not be empty", ErrSARIFIO)
	}
	cleaned := filepath.Clean(trimmed)
	if fi, err := os.Lstat(cleaned); err == nil {
		if fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: refusing to write SARIF to directory or symlink %q", ErrSARIFIO, cleaned)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: stat %q: %v", ErrSARIFIO, cleaned, err)
	}

	logDoc, err := BuildSARIF(reps)
	if err != nil {
		return err
	}
	dir := filepath.Dir(cleaned)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("%w: create directory %q: %v", ErrSARIFIO, dir, err)
	}
	if err := writeFileAtomic(cleaned, func(w io.Writer) error {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		return enc.Encode(logDoc)
	}); err != nil {
		return fmt.Errorf("%w: %v", ErrSARIFIO, err)
	}
	return nil
}

func sarifLevelForVerdict(v domain.Verdict) (string, bool) {
	switch v {
	case domain.VerdictPass, domain.VerdictSkipped:
		return "", false
	case domain.VerdictFail:
		return "error", true
	case domain.VerdictError, domain.VerdictInconclusive:
		return "warning", true
	default:
		// Fail closed: unknown verdicts must never be silently treated as PASS.
		return "warning", true
	}
}

func sanitizeRuleID(name string) string {
	cleaned := strings.TrimSpace(telemetry.RedactDSN(name))
	if cleaned == "" {
		return "unknown_invariant"
	}
	return cleaned
}

func formatInvariantSARIFMessage(ruleID string, inv domain.InvariantResult) string {
	parts := []string{fmt.Sprintf("[%s] %s", telemetry.RedactDSN(string(inv.Verdict)), ruleID)}
	if m := strings.TrimSpace(telemetry.RedactDSN(inv.Message)); m != "" {
		parts = append(parts, m)
	}
	if exp := strings.TrimSpace(telemetry.RedactDSN(inv.Expected)); exp != "" {
		parts = append(parts, "expected: "+exp)
	}
	if act := strings.TrimSpace(telemetry.RedactDSN(inv.Actual)); act != "" {
		parts = append(parts, "actual: "+act)
	}
	return telemetry.RedactDSN(strings.Join(parts, " — "))
}

func sarifArtifactURI(rep *domain.RunReport) string {
	for _, a := range rep.Artifacts {
		norm := strings.ReplaceAll(strings.TrimSpace(a), "\\", "/")
		if norm == "" {
			continue
		}
		base := path.Base(norm)
		if base == "" || base == "." || base == "/" || base == ".." {
			continue
		}
		if strings.HasSuffix(base, ":") && len(base) == 2 {
			continue
		}
		red := strings.TrimSpace(telemetry.RedactDSN(base))
		if red != "" && red != "." && red != "/" && red != ".." {
			return red
		}
	}
	return defaultSARIFArtifactURI
}

func sarifFingerprint(ruleID, project, scenario, scenarioType, artifactURI string) string {
	h := sha256.New()
	for _, part := range []string{ruleID, project, scenario, scenarioType, artifactURI} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}
