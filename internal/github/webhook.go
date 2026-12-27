package github

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const MaxRepoLength = 201

var (
	deliveryIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	repoPartRe   = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	commitSHARe  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	eventTypeRe  = regexp.MustCompile(`^[a-z_]{1,64}$`)

	ErrInvalidSignature = errors.New("invalid webhook signature")
	ErrWebhookDisabled  = errors.New("webhook secret is not configured")
	ErrInvalidWebhook   = errors.New("invalid webhook payload")
)

// ParsedEvent captures the normalized, verified fields extracted from a GitHub webhook payload.
type ParsedEvent struct {
	EventType  string
	Action     string
	Repository string
	PRNumber   int
	CommitSHA  string
	IsFork     bool
	Ignored    bool
}

// VerifySignature validates GitHub's X-Hub-Signature-256 header using constant-time HMAC-SHA256.
// Fails closed if the configured secret is empty.
func VerifySignature(secret string, body []byte, sigHeader string) error {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return ErrWebhookDisabled
	}
	sigHeader = strings.TrimSpace(sigHeader)
	const prefix = "sha256="
	if len(sigHeader) != len(prefix)+64 || !strings.HasPrefix(sigHeader, prefix) {
		return ErrInvalidSignature
	}
	provided, err := hex.DecodeString(sigHeader[len(prefix):])
	if err != nil || len(provided) != sha256.Size {
		return ErrInvalidSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := mac.Sum(nil)
	if !hmac.Equal(provided, expected) {
		return ErrInvalidSignature
	}
	return nil
}

// ValidateDeliveryID validates X-GitHub-Delivery against a strict character allowlist.
func ValidateDeliveryID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if !deliveryIDRe.MatchString(id) {
		return "", fmt.Errorf("%w: invalid X-GitHub-Delivery header", ErrInvalidWebhook)
	}
	return id, nil
}

// ValidateEventType validates X-GitHub-Event against lowercase event identifier characters.
func ValidateEventType(ev string) (string, error) {
	ev = strings.TrimSpace(strings.ToLower(ev))
	if !eventTypeRe.MatchString(ev) {
		return "", fmt.Errorf("%w: invalid X-GitHub-Event header", ErrInvalidWebhook)
	}
	return ev, nil
}

// NormalizeRepo validates an owner/repo identifier and returns its lowercase canonical form.
func NormalizeRepo(fullName string) (string, error) {
	trimmed := strings.TrimSpace(fullName)
	if len(trimmed) < 3 || len(trimmed) > MaxRepoLength {
		return "", fmt.Errorf("%w: repository must be 3..%d characters", ErrInvalidWebhook, MaxRepoLength)
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) != 2 {
		return "", fmt.Errorf("%w: repository must be owner/repo", ErrInvalidWebhook)
	}
	owner, repo := parts[0], parts[1]
	if owner == "." || owner == ".." || repo == "." || repo == ".." ||
		!repoPartRe.MatchString(owner) || !repoPartRe.MatchString(repo) ||
		strings.Contains(owner, "..") || strings.Contains(repo, "..") {
		return "", fmt.Errorf("%w: invalid repository identifier", ErrInvalidWebhook)
	}
	return strings.ToLower(owner + "/" + repo), nil
}

// ValidateCommitSHA ensures a commit SHA is an exact 40-character lowercase hex digest.
func ValidateCommitSHA(sha string) (string, error) {
	sha = strings.TrimSpace(strings.ToLower(sha))
	if !commitSHARe.MatchString(sha) {
		return "", fmt.Errorf("%w: commit SHA must be 40 hex characters", ErrInvalidWebhook)
	}
	return sha, nil
}

// PayloadSHA256 computes the lowercase hex SHA-256 digest of a raw webhook body.
func PayloadSHA256(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// ParseWebhookEvent decodes supported GitHub webhook events (`ping`, `pull_request`).
// Unsupported events or PR actions return Ignored=true without error.
func ParseWebhookEvent(eventType string, raw []byte) (*ParsedEvent, error) {
	evType, err := ValidateEventType(eventType)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, fmt.Errorf("%w: empty payload", ErrInvalidWebhook)
	}

	switch evType {
	case "ping":
		var ping struct {
			Repository *struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
		}
		if err := json.Unmarshal(raw, &ping); err != nil {
			return nil, fmt.Errorf("%w: malformed ping JSON", ErrInvalidWebhook)
		}
		pe := &ParsedEvent{EventType: "ping"}
		if ping.Repository != nil && strings.TrimSpace(ping.Repository.FullName) != "" {
			if norm, err := NormalizeRepo(ping.Repository.FullName); err == nil {
				pe.Repository = norm
			}
		}
		return pe, nil

	case "pull_request":
		var pr struct {
			Action     string `json:"action"`
			Number     int    `json:"number"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
			PullRequest struct {
				Number int `json:"number"`
				Head   struct {
					SHA  string `json:"sha"`
					Repo *struct {
						Fork     bool   `json:"fork"`
						FullName string `json:"full_name"`
					} `json:"repo"`
				} `json:"head"`
			} `json:"pull_request"`
		}
		if err := json.Unmarshal(raw, &pr); err != nil {
			return nil, fmt.Errorf("%w: malformed pull_request JSON", ErrInvalidWebhook)
		}
		repo, err := NormalizeRepo(pr.Repository.FullName)
		if err != nil {
			return nil, err
		}
		prNum := pr.Number
		if prNum == 0 {
			prNum = pr.PullRequest.Number
		}
		if prNum <= 0 {
			return nil, fmt.Errorf("%w: pull_request number must be positive", ErrInvalidWebhook)
		}
		action := strings.TrimSpace(strings.ToLower(pr.Action))
		switch action {
		case "opened", "synchronize", "reopened", "closed":
		default:
			return &ParsedEvent{
				EventType:  "pull_request",
				Action:     action,
				Repository: repo,
				PRNumber:   prNum,
				Ignored:    true,
			}, nil
		}

		var sha string
		if action == "closed" {
			if rawSHA := strings.TrimSpace(pr.PullRequest.Head.SHA); rawSHA != "" {
				if v, vErr := ValidateCommitSHA(rawSHA); vErr == nil {
					sha = v
				}
			}
		} else {
			sha, err = ValidateCommitSHA(pr.PullRequest.Head.SHA)
			if err != nil {
				return nil, err
			}
		}

		// Fail-closed fork detection: only treat PR as same-repo when head.repo is present,
		// fork is false, and normalized head full_name explicitly matches the target repo.
		isFork := true
		if pr.PullRequest.Head.Repo != nil && !pr.PullRequest.Head.Repo.Fork {
			if headFull := strings.TrimSpace(pr.PullRequest.Head.Repo.FullName); headFull != "" {
				if normHead, nErr := NormalizeRepo(headFull); nErr == nil && normHead == repo {
					isFork = false
				}
			}
		}
		return &ParsedEvent{
			EventType:  "pull_request",
			Action:     action,
			Repository: repo,
			PRNumber:   prNum,
			CommitSHA:  sha,
			IsFork:     isFork,
		}, nil

	default:
		return &ParsedEvent{
			EventType: evType,
			Ignored:   true,
		}, nil
	}
}
