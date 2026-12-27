package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

// CommentMarker uniquely identifies Faultline's PR summary comment for in-place updates.
const CommentMarker = "<!-- faultline-reliability-report -->"

const (
	DefaultAPIBaseURL  = "https://api.github.com"
	maxResponseBytes   = 10 << 20 // 10 MiB to accommodate large paginated comment responses.
	maxCommentPages    = 5        // Scans up to 500 PR comments when searching for an existing marker.
	maxCellDisplayLen  = 160
	maxViolationRows   = 50
	maxCommentBodySize = 60000 // Stay below GitHub's 65536 char comment limit.
)

var bearerRedactRe = regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`)

// PRMetadata identifies the pull request and commit associated with a rendered report.
type PRMetadata struct {
	Repository string
	PRNumber   int
	CommitSHA  string
}

// ClientConfig configures GitHub REST API comment upsert calls.
type ClientConfig struct {
	BaseURL     string
	Token       string
	Repository  string
	AuthorLogin string // Optional author login filter (e.g., "github-actions[bot]") to prevent marker spoofing.
	HTTPClient  *http.Client
}

// CommentResult summarizes an upsert operation on a pull request comment.
type CommentResult struct {
	CommentID int64  `json:"comment_id"`
	HTMLURL   string `json:"html_url,omitempty"`
	Updated   bool   `json:"updated"`
}

func normalizeVerdict(v domain.Verdict) domain.Verdict {
	switch v {
	case domain.VerdictPass, domain.VerdictFail, domain.VerdictInconclusive, domain.VerdictError, domain.VerdictSkipped:
		return v
	default:
		return domain.VerdictInconclusive
	}
}

func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}

func isControlOrBidi(r rune) bool {
	if unicode.IsControl(r) {
		return true
	}
	// Strip Unicode bidirectional override/isolate controls (Trojan Source / spoofing).
	return (r >= 0x202A && r <= 0x202E) || (r >= 0x2066 && r <= 0x2069)
}

// sanitizeMDCell neutralizes Markdown table breaks, links/images, HTML tags, BiDi/control runes,
// secrets (DSNs and Bearer tokens), and spoofed comment markers inside untrusted report fields.
func sanitizeMDCell(raw string) string {
	s := telemetry.RedactDSN(raw)
	s = bearerRedactRe.ReplaceAllString(s, "Bearer [REDACTED]")
	s = strings.ReplaceAll(s, CommentMarker, "[marker]")
	s = strings.ReplaceAll(s, "<!--", "&lt;!--")
	s = strings.ReplaceAll(s, "-->", "--&gt;")

	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if isControlOrBidi(r) {
			continue
		}
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '|':
			b.WriteString(`\|`)
		case '`':
			b.WriteByte('\'')
		case '[':
			b.WriteString(`\[`)
		case ']':
			b.WriteString(`\]`)
		case '(':
			b.WriteString(`\(`)
		case ')':
			b.WriteString(`\)`)
		case '!':
			b.WriteString(`\!`)
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "—"
	}
	return truncateRunes(out, maxCellDisplayLen)
}

func overallStatus(reports []*domain.RunReport) domain.Verdict {
	hasFail := false
	hasError := false
	hasInconclusive := false
	hasPass := false
	for _, r := range reports {
		if r == nil {
			continue
		}
		switch normalizeVerdict(r.Verdict) {
		case domain.VerdictFail:
			hasFail = true
		case domain.VerdictError:
			hasError = true
		case domain.VerdictInconclusive:
			hasInconclusive = true
		case domain.VerdictPass:
			hasPass = true
		}
	}
	switch {
	case hasFail:
		return domain.VerdictFail
	case hasError:
		return domain.VerdictError
	case hasInconclusive:
		return domain.VerdictInconclusive
	case hasPass:
		return domain.VerdictPass
	default:
		return domain.VerdictSkipped
	}
}

// RenderMarkdownReport produces a deterministic, injection-safe Markdown PR comment
// matching Faultline's single-updating-comment contract.
func RenderMarkdownReport(reports []*domain.RunReport, meta PRMetadata) string {
	var passed, failed, inconclusive, errored, skipped int
	type violationRow struct {
		scenario string
		image    string
		verdict  string
		inv      string
		detail   string
	}
	var violations []violationRow

	for _, r := range reports {
		if r == nil {
			continue
		}
		rv := normalizeVerdict(r.Verdict)
		switch rv {
		case domain.VerdictPass:
			passed++
		case domain.VerdictFail:
			failed++
		case domain.VerdictInconclusive:
			inconclusive++
		case domain.VerdictError:
			errored++
		default:
			skipped++
		}
		if rv == domain.VerdictPass {
			continue
		}
		foundInv := false
		for _, inv := range r.Invariants {
			iv := normalizeVerdict(inv.Verdict)
			if iv != domain.VerdictPass && iv != domain.VerdictSkipped {
				foundInv = true
				detail := inv.Actual
				if detail == "" {
					detail = inv.Message
				}
				violations = append(violations, violationRow{
					scenario: sanitizeMDCell(r.Scenario),
					image:    sanitizeMDCell(r.AppImage),
					verdict:  sanitizeMDCell(string(iv)),
					inv:      sanitizeMDCell(inv.Name),
					detail:   sanitizeMDCell(detail),
				})
			}
		}
		if !foundInv {
			detail := r.InfraError
			if detail == "" {
				detail = string(rv)
			}
			violations = append(violations, violationRow{
				scenario: sanitizeMDCell(r.Scenario),
				image:    sanitizeMDCell(r.AppImage),
				verdict:  sanitizeMDCell(string(rv)),
				inv:      "—",
				detail:   sanitizeMDCell(detail),
			})
		}
	}

	total := passed + failed + inconclusive + errored + skipped
	status := overallStatus(reports)

	var b strings.Builder
	b.WriteString(CommentMarker)
	b.WriteString("\n## Faultline reliability report\n\n")
	fmt.Fprintf(&b, "**Status:** `%s`", status)
	if sha := strings.TrimSpace(meta.CommitSHA); sha != "" {
		safeSHA := sanitizeMDCell(sha)
		short := safeSHA
		if r := []rune(safeSHA); len(r) > 12 {
			short = string(r[:12])
		}
		fmt.Fprintf(&b, " · **Commit:** `%s`", short)
	}
	if repo := strings.TrimSpace(meta.Repository); repo != "" && meta.PRNumber > 0 {
		fmt.Fprintf(&b, " · **PR:** `%s#%d`", sanitizeMDCell(repo), meta.PRNumber)
	}
	b.WriteString("\n\n### Summary\n\n")
	fmt.Fprintf(&b, "- **Scenarios:** %d\n", total)
	fmt.Fprintf(&b, "- **Passed:** %d\n", passed)
	fmt.Fprintf(&b, "- **Failed:** %d\n", failed)
	fmt.Fprintf(&b, "- **Inconclusive:** %d\n", inconclusive)
	fmt.Fprintf(&b, "- **Errors:** %d\n", errored)

	if len(violations) > 0 {
		b.WriteString("\n### Detected violations\n\n")
		b.WriteString("| Scenario | Target | Verdict | Invariant | Details |\n")
		b.WriteString("| --- | --- | --- | --- | --- |\n")
		limit := len(violations)
		if limit > maxViolationRows {
			limit = maxViolationRows
		}
		written := 0
		for _, v := range violations[:limit] {
			row := fmt.Sprintf("| %s | `%s` | `%s` | `%s` | %s |\n", v.scenario, v.image, v.verdict, v.inv, v.detail)
			if b.Len()+len(row) > maxCommentBodySize-512 {
				break
			}
			b.WriteString(row)
			written++
		}
		if omitted := len(violations) - written; omitted > 0 {
			fmt.Fprintf(&b, "\n_(%d additional violation row(s) omitted to stay within GitHub comment limits.)_\n", omitted)
		}
	} else if total > 0 {
		b.WriteString("\nAll checked persistent-data invariants passed.\n")
	}

	b.WriteString("\n### Reproduce\n\n")
	b.WriteString("Download the run artifact (`replay.yaml`) from the workflow run and execute:\n\n")
	b.WriteString("```sh\nfaultline replay replay.yaml\n```\n")

	return b.String()
}

func validatedAPIBase(raw string) (string, error) {
	base := strings.TrimSpace(raw)
	if base == "" {
		base = DefaultAPIBaseURL
	}
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		return "", fmt.Errorf("invalid GitHub API base URL: %w", err)
	}
	host := u.Hostname()
	isLoopback := host == "127.0.0.1" || host == "localhost" || host == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && isLoopback) {
		return "", errors.New("GitHub API base URL must use https:// (http:// allowed only on loopback)")
	}
	if u.User != nil {
		return "", errors.New("GitHub API base URL must not contain embedded credentials")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("GitHub API base URL must not contain query parameters or fragments")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// UpsertPRComment finds an existing Faultline comment on prNumber and PATCHes it in place,
// or POSTs a new comment if none exists. Never follows redirects or leaks tokens.
// If cfg.HTTPClient is supplied, the caller is responsible for setting CheckRedirect.
func UpsertPRComment(ctx context.Context, cfg ClientConfig, prNumber int, body string) (*CommentResult, error) {
	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return nil, errors.New("GITHUB_TOKEN is required to post PR comments")
	}
	repo, err := NormalizeRepo(cfg.Repository)
	if err != nil {
		return nil, err
	}
	if prNumber <= 0 {
		return nil, errors.New("prNumber must be positive")
	}
	if !strings.Contains(body, CommentMarker) {
		return nil, errors.New("comment body must include Faultline comment marker")
	}
	if len(body) > maxCommentBodySize {
		return nil, fmt.Errorf("comment body exceeds %d bytes", maxCommentBodySize)
	}
	base, err := validatedAPIBase(cfg.BaseURL)
	if err != nil {
		return nil, err
	}

	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{
			Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	parts := strings.Split(repo, "/")
	owner, name := parts[0], parts[1]

	existingID, err := findFaultlineCommentID(ctx, client, base, token, owner, name, prNumber, strings.TrimSpace(cfg.AuthorLogin))
	if err != nil {
		return nil, err
	}

	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return nil, err
	}

	var method, endpoint string
	updated := false
	if existingID > 0 {
		method = http.MethodPatch
		endpoint = fmt.Sprintf("%s/repos/%s/%s/issues/comments/%d", base, url.PathEscape(owner), url.PathEscape(name), existingID)
		updated = true
	} else {
		method = http.MethodPost
		endpoint = fmt.Sprintf("%s/repos/%s/%s/issues/%d/comments", base, url.PathEscape(owner), url.PathEscape(name), prNumber)
	}

	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	setGitHubHeaders(req, token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github comment request failed: %s", telemetry.SafeError(err))
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("read github comment response: %w", err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		return nil, fmt.Errorf("github comment API returned HTTP %d", resp.StatusCode)
	}

	var out struct {
		ID      int64  `json:"id"`
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return nil, fmt.Errorf("decode github comment response: %w", err)
	}
	return &CommentResult{
		CommentID: out.ID,
		HTMLURL:   out.HTMLURL,
		Updated:   updated,
	}, nil
}

func findFaultlineCommentID(ctx context.Context, client *http.Client, base, token, owner, name string, prNumber int, authorLogin string) (int64, error) {
	for page := 1; page <= maxCommentPages; page++ {
		endpoint := fmt.Sprintf(
			"%s/repos/%s/%s/issues/%d/comments?per_page=100&page=%s",
			base, url.PathEscape(owner), url.PathEscape(name), prNumber, strconv.Itoa(page),
		)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return 0, err
		}
		setGitHubHeaders(req, token)

		resp, err := client.Do(req)
		if err != nil {
			return 0, fmt.Errorf("list github PR comments failed: %s", telemetry.SafeError(err))
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		_ = resp.Body.Close()
		if readErr != nil {
			return 0, fmt.Errorf("read github PR comments: %w", readErr)
		}
		if resp.StatusCode != http.StatusOK {
			return 0, fmt.Errorf("list github PR comments returned HTTP %d", resp.StatusCode)
		}

		var comments []struct {
			ID   int64  `json:"id"`
			Body string `json:"body"`
			User *struct {
				Login string `json:"login"`
			} `json:"user"`
		}
		if err := json.Unmarshal(data, &comments); err != nil {
			return 0, fmt.Errorf("decode github PR comments: %w", err)
		}
		for _, c := range comments {
			if c.ID <= 0 || !strings.Contains(c.Body, CommentMarker) {
				continue
			}
			if authorLogin != "" && (c.User == nil || !strings.EqualFold(c.User.Login, authorLogin)) {
				continue
			}
			return c.ID, nil
		}
		if len(comments) < 100 {
			break
		}
	}
	return 0, nil
}

func setGitHubHeaders(req *http.Request, token string) {
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "faultline-ci/1.0")
}
