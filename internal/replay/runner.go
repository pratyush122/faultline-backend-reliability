package replay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

// ReplayOptions configures how Reproduce executes replay attempts.
type ReplayOptions struct {
	Repeat        int
	ImageOverride string
	RequireDigest bool
}

// AttemptOutcome records the result of a single replay attempt.
type AttemptOutcome struct {
	Attempt    int            `json:"attempt"`
	Verdict    domain.Verdict `json:"verdict"`
	ExitCode   int            `json:"exit_code"`
	Signature  string         `json:"signature"`
	Matched    bool           `json:"matched"`
	InfraError string         `json:"infra_error,omitempty"`
	DurationMS int64          `json:"duration_ms"`
}

// ReplayResult summarizes one or more replay attempts with honest digest and flakiness metadata.
type ReplayResult struct {
	ArtifactPath      string           `json:"artifact_path,omitempty"`
	OriginalSignature string           `json:"original_signature"`
	AppImage          string           `json:"app_image"`
	ImageDigest       string           `json:"image_digest,omitempty"`
	DigestPinned      bool             `json:"digest_pinned"`
	DigestNote        string           `json:"digest_note"`
	ReplayMode        string           `json:"replay_mode"`
	Attempts          int              `json:"attempts"`
	Reproduced        int              `json:"reproduced"`
	InfraErrors       int              `json:"infra_errors"`
	FlakinessRate     float64          `json:"flakiness_rate"`
	Classification    string           `json:"classification"`
	Detail            []AttemptOutcome `json:"detail"`
}

// Reproduce executes a replay artifact up to opts.Repeat times and classifies reproduction honestly.
func Reproduce(ctx context.Context, art *Artifact, opts ReplayOptions, runFn RunFunc) (*ReplayResult, error) {
	if art == nil {
		return nil, errors.New("replay artifact is nil")
	}
	if runFn == nil {
		return nil, errors.New("replay run function is nil")
	}
	if len(art.Requests) == 0 {
		return nil, errors.New("replay artifact contains no recorded requests")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	repeat := opts.Repeat
	if repeat == 0 {
		repeat = 1
	}
	if repeat < 0 || repeat > MaxReplayRepeat {
		return nil, fmt.Errorf("replay repeat must be between 1 and %d (got %d)", MaxReplayRepeat, opts.Repeat)
	}

	resolvedImage, pinned, note, err := ResolveReplayImage(art, opts.ImageOverride, opts.RequireDigest)
	if err != nil {
		return nil, err
	}

	origSig := art.FailureSignature
	if origSig == "" {
		origSig = "none"
	}
	replayMode := art.ReplayMode
	if replayMode == "" {
		replayMode = "best_effort"
	}

	appImage := art.AppImage
	imageDigest := art.AppImageDigest
	if strings.TrimSpace(opts.ImageOverride) != "" {
		appImage = resolvedImage
		imageDigest = ""
	}

	res := &ReplayResult{
		OriginalSignature: origSig,
		AppImage:          appImage,
		ImageDigest:       imageDigest,
		DigestPinned:      pinned,
		DigestNote:        note,
		ReplayMode:        replayMode,
		Detail:            make([]AttemptOutcome, 0, repeat),
	}

	for i := 1; i <= repeat; i++ {
		if ctxErr := ctx.Err(); ctxErr != nil {
			finalizeReplayResult(res, origSig)
			return res, ctxErr
		}

		start := time.Now()
		rep, runErr := runFn(ctx, CloneConfig(&art.Config), resolvedImage, art.Seed, cloneRequests(art.Requests))
		durMS := time.Since(start).Milliseconds()

		// Caller-initiated cancellation mid-attempt stops cleanly without inflating InfraErrors.
		if ctx.Err() != nil && (runErr != nil || rep == nil || rep.ExitCode == domain.ExitCancelled || rep.Verdict == domain.VerdictError) {
			finalizeReplayResult(res, origSig)
			return res, ctx.Err()
		}

		outcome := AttemptOutcome{
			Attempt:    i,
			DurationMS: durMS,
		}

		switch {
		case runErr != nil:
			outcome.Verdict = domain.VerdictError
			outcome.ExitCode = domain.ExitInfraError
			outcome.InfraError = telemetry.SafeError(runErr)
			res.InfraErrors++
		case rep == nil:
			outcome.Verdict = domain.VerdictError
			outcome.ExitCode = domain.ExitInfraError
			outcome.InfraError = "run function returned nil report"
			res.InfraErrors++
		default:
			outcome.Verdict = rep.Verdict
			outcome.ExitCode = rep.ExitCode
			outcome.Signature = ComputeFailureSignature(rep.Invariants)
			if rep.InfraError != "" {
				outcome.InfraError = telemetry.RedactDSN(rep.InfraError)
			}

			switch rep.Verdict {
			case domain.VerdictError, domain.VerdictInconclusive, "":
				res.InfraErrors++
			default:
				if origSig != "none" {
					if rep.Verdict == domain.VerdictFail && outcome.Signature == origSig {
						outcome.Matched = true
						res.Reproduced++
					}
				} else if rep.Verdict == domain.VerdictPass {
					outcome.Matched = true
					res.Reproduced++
				}
			}
		}

		res.Detail = append(res.Detail, outcome)
		res.Attempts++
	}

	finalizeReplayResult(res, origSig)
	return res, nil
}

func finalizeReplayResult(res *ReplayResult, origSig string) {
	validAttempts := res.Attempts - res.InfraErrors
	if res.Attempts == 0 || validAttempts <= 0 {
		res.FlakinessRate = 0
		res.Classification = "inconclusive"
		return
	}
	res.FlakinessRate = float64(res.Reproduced) / float64(validAttempts)

	if origSig == "none" {
		switch {
		case res.Reproduced == validAttempts && res.InfraErrors == 0:
			res.Classification = "passed"
		case res.Reproduced == validAttempts && res.InfraErrors > 0:
			res.Classification = "inconclusive"
		default:
			res.Classification = "regressed"
		}
		return
	}

	switch {
	case res.Reproduced == validAttempts && res.InfraErrors == 0:
		res.Classification = "reproduced"
	case res.Reproduced > 0:
		res.Classification = "flaky"
	case res.InfraErrors > 0:
		res.Classification = "inconclusive"
	default:
		res.Classification = "not_reproduced"
	}
}

// FormatReplayTerminal writes a concise, honest terminal summary of a ReplayResult.
func FormatReplayTerminal(w io.Writer, res *ReplayResult) {
	if w == nil || res == nil {
		return
	}
	pinLabel := "unpinned"
	if res.DigestPinned {
		pinLabel = "pinned"
	}

	fmt.Fprintf(w, "Faultline Replay Summary\n")
	if res.ArtifactPath != "" {
		fmt.Fprintf(w, "  Artifact:       %s\n", res.ArtifactPath)
	}
	fmt.Fprintf(w, "  Signature:      %s\n", res.OriginalSignature)
	fmt.Fprintf(w, "  Image:          %s (%s: %s)\n", res.AppImage, pinLabel, res.DigestNote)
	if res.ImageDigest != "" {
		fmt.Fprintf(w, "  Image Digest:   %s\n", res.ImageDigest)
	}
	fmt.Fprintf(w, "  Replay Mode:    %s\n", res.ReplayMode)
	fmt.Fprintf(w, "  Classification: %s\n", res.Classification)
	validAttempts := res.Attempts - res.InfraErrors
	if validAttempts < 0 {
		validAttempts = 0
	}
	fmt.Fprintf(w, "  Rate:           %d/%d (%.1f%%)\n", res.Reproduced, validAttempts, res.FlakinessRate*100)
	if res.InfraErrors > 0 {
		fmt.Fprintf(w, "  Infra Errors:   %d\n", res.InfraErrors)
	}
	for _, a := range res.Detail {
		sig := a.Signature
		if sig == "" {
			sig = "-"
		}
		line := fmt.Sprintf("  Attempt %d: verdict=%s matched=%t signature=%s duration=%dms",
			a.Attempt, a.Verdict, a.Matched, sig, a.DurationMS)
		if a.InfraError != "" {
			line += fmt.Sprintf(" infra_error=%q", telemetry.RedactDSN(a.InfraError))
		}
		fmt.Fprintln(w, line)
	}
}

// CloneConfig returns a deep copy of src safe for isolated mutation by replay/minimization probes.
func CloneConfig(src *config.Config) *config.Config {
	if src == nil {
		return nil
	}
	cp := *src
	if src.Dependencies.Payment != nil {
		p := *src.Dependencies.Payment
		cp.Dependencies.Payment = &p
	}
	if src.Scenario.Seed != nil {
		s := *src.Scenario.Seed
		cp.Scenario.Seed = &s
	}
	if src.Scenario.Request.Headers != nil {
		h := make(map[string]string, len(src.Scenario.Request.Headers))
		for k, v := range src.Scenario.Request.Headers {
			h[k] = v
		}
		cp.Scenario.Request.Headers = h
	}
	if src.Scenario.Request.Body != nil {
		if body, ok := CloneAny(src.Scenario.Request.Body).(map[string]any); ok {
			cp.Scenario.Request.Body = body
		}
	}
	if src.Scenario.Concurrency != nil {
		c := *src.Scenario.Concurrency
		cp.Scenario.Concurrency = &c
	}
	if src.Scenario.Deploy != nil {
		d := *src.Scenario.Deploy
		if src.Scenario.Deploy.KeepAlive != nil {
			ka := *src.Scenario.Deploy.KeepAlive
			d.KeepAlive = &ka
		}
		cp.Scenario.Deploy = &d
	}
	if src.Scenario.Fault != nil {
		f := *src.Scenario.Fault
		if f.Match != nil {
			m := *f.Match
			f.Match = &m
		}
		cp.Scenario.Fault = &f
	}
	if src.Scenario.Recovery != nil {
		r := *src.Scenario.Recovery
		cp.Scenario.Recovery = &r
	}
	if src.Scenario.Verification.Invariants != nil {
		inv := make([]string, len(src.Scenario.Verification.Invariants))
		copy(inv, src.Scenario.Verification.Invariants)
		cp.Scenario.Verification.Invariants = inv
	}
	return &cp
}

func cloneRequests(src []ReplayRequest) []ReplayRequest {
	if src == nil {
		return nil
	}
	out := make([]ReplayRequest, len(src))
	for i, r := range src {
		cp := r
		if r.Headers != nil {
			h := make(map[string]string, len(r.Headers))
			for k, v := range r.Headers {
				h[k] = v
			}
			cp.Headers = h
		}
		out[i] = cp
	}
	return out
}

// CloneAny recursively deep-copies JSON/YAML-decoded maps and slices.
func CloneAny(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[k] = CloneAny(val)
		}
		return out
	case map[any]any:
		out := make(map[any]any, len(t))
		for k, val := range t {
			out[k] = CloneAny(val)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(t))
		for k, val := range t {
			out[k] = val
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = CloneAny(val)
		}
		return out
	case []string:
		out := make([]string, len(t))
		copy(out, t)
		return out
	default:
		return v
	}
}
