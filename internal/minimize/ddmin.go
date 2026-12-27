package minimize

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/replay"
)

const (
	DefaultMaxAttempts = 30
	MaxAllowedAttempts = 200
	DefaultMaxDuration = 5 * time.Minute
	MaxAllowedDuration = 30 * time.Minute
	DefaultConfirmRuns = 2
	MaxConfirmRuns     = 10
)

// Options configures causal-preserving delta debugging.
type Options struct {
	MaxAttempts     int
	MaxDuration     time.Duration
	ConfirmRuns     int
	TargetSignature string
	ImageOverride   string
	RequireDigest   bool
}

// Result captures the outcome, digest provenance, budgets, and confirmation flakiness of minimization.
type Result struct {
	Status            string           `json:"status"`
	TargetSignature   string           `json:"target_signature"`
	AppImage          string           `json:"app_image"`
	ImageDigest       string           `json:"image_digest,omitempty"`
	DigestPinned      bool             `json:"digest_pinned"`
	DigestNote        string           `json:"digest_note"`
	OriginalRequests  int              `json:"original_requests"`
	MinimizedRequests int              `json:"minimized_requests"`
	AttemptsUsed      int              `json:"attempts_used"`
	InfraErrors       int              `json:"infra_errors"`
	CacheHits         int              `json:"cache_hits"`
	BudgetExhausted   bool             `json:"budget_exhausted"`
	Confirmed         int              `json:"confirmed"`
	ConfirmAttempts   int              `json:"confirm_attempts"`
	FlakinessRate     float64          `json:"flakiness_rate"`
	Flaky             bool             `json:"flaky"`
	Minimized         *replay.Artifact `json:"minimized,omitempty"`
	DurationMS        int64            `json:"duration_ms"`
}

type indexedRequest struct {
	pos int
	req replay.ReplayRequest
}

// Minimize shrinks art.Requests via Zeller's ddmin while preserving causal fault
// correlation IDs, original relative request order, and TargetSignature.
func Minimize(ctx context.Context, art *replay.Artifact, opts Options, runFn replay.RunFunc) (*Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if art == nil {
		return nil, errors.New("artifact is required")
	}
	if runFn == nil {
		return nil, errors.New("run function is required")
	}
	if len(art.Requests) == 0 {
		return nil, errors.New("artifact contains no requests to minimize")
	}

	targetSig := strings.TrimSpace(opts.TargetSignature)
	if targetSig == "" {
		targetSig = strings.TrimSpace(art.FailureSignature)
	}
	if targetSig == "" || targetSig == "none" {
		return nil, errors.New("cannot minimize a passing artifact (target signature is empty or none)")
	}

	maxAttempts := opts.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = DefaultMaxAttempts
	}
	if maxAttempts < 1 || maxAttempts > MaxAllowedAttempts {
		return nil, fmt.Errorf("max attempts %d out of range [1, %d]", maxAttempts, MaxAllowedAttempts)
	}

	maxDuration := opts.MaxDuration
	if maxDuration == 0 {
		maxDuration = DefaultMaxDuration
	}
	if maxDuration < 0 || maxDuration > MaxAllowedDuration {
		return nil, fmt.Errorf("max duration %s out of range [0, %s]", maxDuration, MaxAllowedDuration)
	}

	if opts.ConfirmRuns < 0 || opts.ConfirmRuns > MaxConfirmRuns {
		return nil, fmt.Errorf("confirm runs %d out of range [0, %d]", opts.ConfirmRuns, MaxConfirmRuns)
	}

	image, pinned, digestNote, err := replay.ResolveReplayImage(art, opts.ImageOverride, opts.RequireDigest)
	if err != nil {
		return nil, err
	}
	appImage := art.AppImage
	imageDigest := art.AppImageDigest
	if strings.TrimSpace(opts.ImageOverride) != "" {
		appImage = image
		imageDigest = ""
	}

	start := time.Now()
	base := deepCopyArtifact(art)
	required := extractRequiredCorrelationIDs(base)
	usePosKey := hasDuplicateIndex(base.Requests)

	current := make([]indexedRequest, len(base.Requests))
	for i, r := range base.Requests {
		current[i] = indexedRequest{pos: i, req: r}
	}

	res := &Result{
		TargetSignature:   targetSig,
		AppImage:          appImage,
		ImageDigest:       imageDigest,
		DigestPinned:      pinned,
		DigestNote:        digestNote,
		OriginalRequests:  len(current),
		MinimizedRequests: len(current),
	}
	defer func() {
		res.DurationMS = time.Since(start).Milliseconds()
		if res.ConfirmAttempts > 0 {
			res.FlakinessRate = float64(res.Confirmed) / float64(res.ConfirmAttempts)
			res.Flaky = res.Confirmed > 0 && res.Confirmed < res.ConfirmAttempts
		}
	}()

	deadlineCtx := ctx
	cancel := func() {}
	if maxDuration > 0 {
		deadlineCtx, cancel = context.WithTimeout(ctx, maxDuration)
	}
	defer cancel()

	if ctx.Err() != nil {
		return res, ctx.Err()
	}

	cache := make(map[string]bool)
	probe := func(cand []indexedRequest) (matched bool, stopped bool, canceled bool) {
		key := candidateKey(cand, usePosKey)
		if cached, ok := cache[key]; ok {
			res.CacheHits++
			return cached, false, false
		}
		if ctx.Err() != nil {
			return false, true, true
		}
		if res.AttemptsUsed >= maxAttempts || deadlineCtx.Err() != nil {
			return false, true, false
		}

		reqs := unwrapRequests(cand)
		cfg := adjustConfigForRequests(base.Config, reqs)
		rep, runErr := runFn(deadlineCtx, cfg, image, base.Seed, reqs)
		res.AttemptsUsed++

		if ctx.Err() != nil {
			return false, true, true
		}
		hit := matchesSignature(rep, runErr, targetSig)
		if isInfraFailure(rep, runErr) {
			res.InfraErrors++
		}
		if deadlineCtx.Err() != nil {
			if hit {
				cache[key] = true
				return true, false, false
			}
			return false, true, false
		}
		cache[key] = hit
		return hit, false, false
	}

	// Step 1: confirm baseline reproduces targetSig before attempting to shrink.
	baseMatched, stopped, canceled := probe(current)
	if canceled {
		return res, ctx.Err()
	}
	if stopped && !baseMatched {
		res.BudgetExhausted = true
		res.Status = "budget_exhausted"
		return res, nil
	}
	if !baseMatched {
		if res.InfraErrors > 0 {
			res.Status = "inconclusive"
		} else {
			res.Status = "baseline_not_reproduced"
		}
		return res, nil
	}

	// Step 2: Zeller's ddmin loop over contiguous complement partitions.
	granularity := 2
	for len(current) >= 2 && !res.BudgetExhausted {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if deadlineCtx.Err() != nil {
			res.BudgetExhausted = true
			break
		}

		chunks := partition(current, granularity)
		reduced := false
		for _, chunk := range chunks {
			cand := complement(current, chunk)
			if !isValidCandidate(cand, required) {
				continue
			}
			matched, probeStopped, probeCanceled := probe(cand)
			if probeCanceled {
				return res, ctx.Err()
			}
			if probeStopped {
				res.BudgetExhausted = true
				break
			}
			if matched {
				current = cand
				if granularity-1 > 2 {
					granularity--
				} else {
					granularity = 2
				}
				reduced = true
				break
			}
		}
		if res.BudgetExhausted {
			break
		}
		if !reduced {
			if granularity >= len(current) {
				break
			}
			granularity *= 2
			if granularity > len(current) {
				granularity = len(current)
			}
		}
	}

	// Step 3: construct minimized artifact and classify status before confirmation probes.
	res.MinimizedRequests = len(current)
	res.Minimized = minimizedArtifact(base, current, targetSig)
	switch {
	case len(current) < res.OriginalRequests:
		res.Status = "minimized"
	case res.BudgetExhausted:
		res.Status = "budget_exhausted"
	default:
		res.Status = "already_minimal"
	}

	// Step 4: run uncached confirmation probes bounded by remaining budget/deadline.
	for i := 0; i < opts.ConfirmRuns; i++ {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if res.AttemptsUsed >= maxAttempts || deadlineCtx.Err() != nil {
			res.BudgetExhausted = true
			break
		}
		reqs := unwrapRequests(current)
		cfg := adjustConfigForRequests(base.Config, reqs)
		rep, runErr := runFn(deadlineCtx, cfg, image, base.Seed, reqs)
		res.AttemptsUsed++
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		hit := matchesSignature(rep, runErr, targetSig)
		if isInfraFailure(rep, runErr) {
			res.InfraErrors++
		}
		if !hit && deadlineCtx.Err() != nil {
			res.BudgetExhausted = true
			break
		}
		res.ConfirmAttempts++
		if hit {
			res.Confirmed++
		}
		if deadlineCtx.Err() != nil {
			res.BudgetExhausted = true
			break
		}
	}
	if res.ConfirmAttempts > 0 && res.Confirmed == 0 {
		if res.InfraErrors >= res.ConfirmAttempts {
			res.Status = "inconclusive"
		} else {
			res.Status = "unconfirmed"
		}
	}

	return res, nil
}

// FormatMinimizeTerminal writes a concise human-readable minimization summary.
func FormatMinimizeTerminal(w io.Writer, res *Result) {
	if w == nil || res == nil {
		return
	}
	fmt.Fprintf(w, "Minimize Result: %s (%s)\n", res.Status, res.TargetSignature)
	fmt.Fprintf(w, "Image: %s (digest_pinned=%t — %s)\n", res.AppImage, res.DigestPinned, res.DigestNote)
	fmt.Fprintf(w, "Requests: %d -> %d\n", res.OriginalRequests, res.MinimizedRequests)
	fmt.Fprintf(w, "Attempts: %d (cache hits: %d, infra errors: %d)\n", res.AttemptsUsed, res.CacheHits, res.InfraErrors)
	if res.BudgetExhausted {
		fmt.Fprintln(w, "Budget exhausted: true")
	}
	if res.ConfirmAttempts > 0 {
		fmt.Fprintf(w, "Confirmed: %d/%d (rate: %.2f, flaky: %t)\n", res.Confirmed, res.ConfirmAttempts, res.FlakinessRate, res.Flaky)
	}
	fmt.Fprintf(w, "Duration: %dms\n", res.DurationMS)
}

func extractRequiredCorrelationIDs(art *replay.Artifact) map[string]struct{} {
	present := make(map[string]struct{}, len(art.Requests))
	for _, r := range art.Requests {
		if r.CorrelationID != "" {
			present[r.CorrelationID] = struct{}{}
		}
	}
	required := make(map[string]struct{})
	for _, ev := range art.FaultSchedule {
		if ev.Type != "fault_triggered" || ev.CorrelationID == "" {
			continue
		}
		if _, ok := present[ev.CorrelationID]; ok {
			required[ev.CorrelationID] = struct{}{}
		}
	}
	return required
}

func isValidCandidate(cand []indexedRequest, required map[string]struct{}) bool {
	if len(cand) == 0 {
		return false
	}
	for i := 1; i < len(cand); i++ {
		if cand[i].pos <= cand[i-1].pos {
			return false
		}
	}
	if len(required) == 0 {
		return true
	}
	seen := make(map[string]struct{}, len(cand))
	for _, c := range cand {
		if c.req.CorrelationID != "" {
			seen[c.req.CorrelationID] = struct{}{}
		}
	}
	for cid := range required {
		if _, ok := seen[cid]; !ok {
			return false
		}
	}
	return true
}

func isInfraFailure(rep *domain.RunReport, runErr error) bool {
	if runErr != nil || rep == nil {
		return true
	}
	return rep.Verdict == domain.VerdictError || rep.Verdict == domain.VerdictInconclusive || rep.Verdict == ""
}

func matchesSignature(rep *domain.RunReport, runErr error, targetSig string) bool {
	if runErr != nil || rep == nil {
		return false
	}
	if rep.Verdict != domain.VerdictFail {
		return false
	}
	return replay.ComputeFailureSignature(rep.Invariants) == targetSig
}

func hasDuplicateIndex(reqs []replay.ReplayRequest) bool {
	seen := make(map[int]struct{}, len(reqs))
	for _, r := range reqs {
		if _, ok := seen[r.Index]; ok {
			return true
		}
		seen[r.Index] = struct{}{}
	}
	return false
}

func candidateKey(cand []indexedRequest, usePosKey bool) string {
	var b strings.Builder
	if usePosKey {
		b.WriteString("p:")
	}
	for i, c := range cand {
		if i > 0 {
			b.WriteByte(',')
		}
		if usePosKey {
			b.WriteString(strconv.Itoa(c.pos))
		} else {
			b.WriteString(strconv.Itoa(c.req.Index))
		}
	}
	return b.String()
}

type chunkSpan struct {
	start int
	end   int
}

func partition(items []indexedRequest, granularity int) []chunkSpan {
	n := len(items)
	if granularity > n {
		granularity = n
	}
	if granularity < 1 {
		granularity = 1
	}
	chunks := make([]chunkSpan, granularity)
	for i := 0; i < granularity; i++ {
		chunks[i] = chunkSpan{
			start: i * n / granularity,
			end:   (i + 1) * n / granularity,
		}
	}
	return chunks
}

func complement(items []indexedRequest, drop chunkSpan) []indexedRequest {
	outLen := len(items) - (drop.end - drop.start)
	out := make([]indexedRequest, 0, outLen)
	out = append(out, items[:drop.start]...)
	out = append(out, items[drop.end:]...)
	return out
}

func unwrapRequests(items []indexedRequest) []replay.ReplayRequest {
	out := make([]replay.ReplayRequest, len(items))
	for i, c := range items {
		out[i] = cloneRequest(c.req)
	}
	return out
}

func minimizedArtifact(base *replay.Artifact, current []indexedRequest, targetSig string) *replay.Artifact {
	out := deepCopyArtifact(base)
	reqs := make([]replay.ReplayRequest, len(current))
	for i, c := range current {
		r := cloneRequest(c.req)
		r.Index = i + 1
		reqs[i] = r
	}
	out.Requests = reqs
	out.Verdict = domain.VerdictFail
	out.FailureSignature = targetSig
	out.Config = *adjustConfigForRequests(base.Config, reqs)
	return out
}

func adjustConfigForRequests(base config.Config, reqs []replay.ReplayRequest) *config.Config {
	cfg := deepCopyConfig(base)
	if cfg.Scenario.Concurrency != nil {
		n := len(reqs)
		cfg.Scenario.Concurrency.Requests = n
		if cfg.Scenario.Concurrency.Workers > n {
			cfg.Scenario.Concurrency.Workers = n
		}
		if cfg.Scenario.Concurrency.Workers < 1 {
			cfg.Scenario.Concurrency.Workers = 1
		}
	}
	return &cfg
}

func cloneRequest(r replay.ReplayRequest) replay.ReplayRequest {
	cp := r
	if r.Headers != nil {
		cp.Headers = make(map[string]string, len(r.Headers))
		for k, v := range r.Headers {
			cp.Headers[k] = v
		}
	}
	return cp
}

func deepCopyArtifact(art *replay.Artifact) *replay.Artifact {
	cp := *art
	cp.Config = deepCopyConfig(art.Config)
	if art.Requests != nil {
		cp.Requests = make([]replay.ReplayRequest, len(art.Requests))
		for i, r := range art.Requests {
			cp.Requests[i] = cloneRequest(r)
		}
	}
	if art.FaultSchedule != nil {
		cp.FaultSchedule = make([]replay.ReplayEvent, len(art.FaultSchedule))
		for i, ev := range art.FaultSchedule {
			ecp := ev
			ecp.Payload = deepCopyAny(ev.Payload)
			cp.FaultSchedule[i] = ecp
		}
	}
	return &cp
}

func deepCopyConfig(cfg config.Config) config.Config {
	cp := cfg
	if cfg.Dependencies.Payment != nil {
		p := *cfg.Dependencies.Payment
		cp.Dependencies.Payment = &p
	}
	if cfg.Scenario.Seed != nil {
		s := *cfg.Scenario.Seed
		cp.Scenario.Seed = &s
	}
	if cfg.Scenario.Request.Headers != nil {
		cp.Scenario.Request.Headers = make(map[string]string, len(cfg.Scenario.Request.Headers))
		for k, v := range cfg.Scenario.Request.Headers {
			cp.Scenario.Request.Headers[k] = v
		}
	}
	if cfg.Scenario.Request.Body != nil {
		if m, ok := deepCopyAny(cfg.Scenario.Request.Body).(map[string]any); ok {
			cp.Scenario.Request.Body = m
		}
	}
	if cfg.Scenario.Concurrency != nil {
		c := *cfg.Scenario.Concurrency
		cp.Scenario.Concurrency = &c
	}
	if cfg.Scenario.Fault != nil {
		f := *cfg.Scenario.Fault
		if f.Match != nil {
			m := *f.Match
			f.Match = &m
		}
		cp.Scenario.Fault = &f
	}
	if cfg.Scenario.Recovery != nil {
		r := *cfg.Scenario.Recovery
		cp.Scenario.Recovery = &r
	}
	if cfg.Scenario.Verification.Invariants != nil {
		inv := make([]string, len(cfg.Scenario.Verification.Invariants))
		copy(inv, cfg.Scenario.Verification.Invariants)
		cp.Scenario.Verification.Invariants = inv
	}
	return cp
}

func deepCopyAny(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, val := range tv {
			out[k] = deepCopyAny(val)
		}
		return out
	case map[any]any:
		out := make(map[any]any, len(tv))
		for k, val := range tv {
			out[k] = deepCopyAny(val)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(tv))
		for k, val := range tv {
			out[k] = val
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, val := range tv {
			out[i] = deepCopyAny(val)
		}
		return out
	case []string:
		out := make([]string, len(tv))
		copy(out, tv)
		return out
	default:
		return tv
	}
}
