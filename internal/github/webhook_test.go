package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func signBody(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"action":"opened"}`)
	secret := "test-webhook-secret"
	valid := signBody(secret, body)

	if err := VerifySignature(secret, body, valid); err != nil {
		t.Fatalf("expected valid signature, got %v", err)
	}
	if err := VerifySignature("", body, valid); !errors.Is(err, ErrWebhookDisabled) {
		t.Fatalf("expected ErrWebhookDisabled when secret unset, got %v", err)
	}
	if err := VerifySignature(secret, body, "sha1="+valid[7:]); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature for sha1 prefix, got %v", err)
	}
	if err := VerifySignature(secret, []byte(`{"action":"closed"}`), valid); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature for tampered body, got %v", err)
	}
	if err := VerifySignature(secret, body, "sha256=not-hex"); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature for non-hex, got %v", err)
	}
}

func TestValidateHelpers(t *testing.T) {
	if _, err := ValidateDeliveryID("123e4567-e89b-12d3-a456-426614174000"); err != nil {
		t.Fatalf("valid UUID delivery ID rejected: %v", err)
	}
	if _, err := ValidateDeliveryID("../evil"); err == nil {
		t.Fatal("expected traversal delivery ID rejected")
	}
	if repo, err := NormalizeRepo("Pratyush122/Faultline-Backend-Reliability"); err != nil || repo != "pratyush122/faultline-backend-reliability" {
		t.Fatalf("unexpected repo normalization: %q err=%v", repo, err)
	}
	for _, bad := range []string{"onlyone", "a/b/c", "a/../b", "../b", "a/b c"} {
		if _, err := NormalizeRepo(bad); err == nil {
			t.Fatalf("expected bad repo %q rejected", bad)
		}
	}
	if _, err := ValidateCommitSHA("0123456789abcdef0123456789abcdef01234567"); err != nil {
		t.Fatalf("valid SHA rejected: %v", err)
	}
	if _, err := ValidateCommitSHA("deadbeef"); err == nil {
		t.Fatal("expected short SHA rejected")
	}
}

func TestParseWebhookEvent(t *testing.T) {
	sha := "0123456789abcdef0123456789abcdef01234567"

	ping, err := ParseWebhookEvent("ping", []byte(`{"repository":{"full_name":"Pratyush122/Faultline"}}`))
	if err != nil || ping.EventType != "ping" || ping.Repository != "pratyush122/faultline" {
		t.Fatalf("unexpected ping parse: %+v err=%v", ping, err)
	}

	prBody := []byte(`{
		"action": "opened",
		"number": 42,
		"repository": {"full_name": "pratyush122/faultline-backend-reliability"},
		"pull_request": {
			"number": 42,
			"head": {
				"sha": "` + sha + `",
				"repo": {"fork": false, "full_name": "pratyush122/faultline-backend-reliability"}
			}
		}
	}`)
	ev, err := ParseWebhookEvent("pull_request", prBody)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ev.Action != "opened" || ev.PRNumber != 42 || ev.CommitSHA != sha || ev.IsFork || ev.Ignored {
		t.Fatalf("unexpected parsed PR event: %+v", ev)
	}

	forkBody := []byte(`{
		"action": "synchronize",
		"number": 43,
		"repository": {"full_name": "pratyush122/faultline-backend-reliability"},
		"pull_request": {
			"head": {
				"sha": "` + sha + `",
				"repo": {"fork": true, "full_name": "attacker/faultline-backend-reliability"}
			}
		}
	}`)
	fev, err := ParseWebhookEvent("pull_request", forkBody)
	if err != nil || !fev.IsFork {
		t.Fatalf("expected fork detected, got %+v err=%v", fev, err)
	}

	// Missing or empty head repo / full_name must fail closed as untrusted fork.
	for _, tc := range []struct {
		name string
		repo string
	}{
		{"null_repo", `null`},
		{"empty_object", `{}`},
		{"empty_full_name", `{"fork": false, "full_name": ""}`},
		{"mismatched_repo", `{"fork": false, "full_name": "other/faultline-backend-reliability"}`},
	} {
		raw := []byte(`{"action":"opened","number":44,"repository":{"full_name":"pratyush122/faultline-backend-reliability"},"pull_request":{"head":{"sha":"` + sha + `","repo":` + tc.repo + `}}}`)
		dev, err := ParseWebhookEvent("pull_request", raw)
		if err != nil || !dev.IsFork {
			t.Fatalf("%s: expected IsFork=true, got %+v err=%v", tc.name, dev, err)
		}
	}

	// Closed action remains valid even if head.sha is omitted.
	closedNoSHA := []byte(`{"action":"closed","number":42,"repository":{"full_name":"pratyush122/faultline-backend-reliability"},"pull_request":{"head":{"sha":"","repo":{"fork":false,"full_name":"pratyush122/faultline-backend-reliability"}}}}`)
	cev, err := ParseWebhookEvent("pull_request", closedNoSHA)
	if err != nil || cev.Action != "closed" || cev.CommitSHA != "" {
		t.Fatalf("expected closed without SHA accepted, got %+v err=%v", cev, err)
	}

	// Oversized repo name (>201 chars) rejected.
	longRepo := strings.Repeat("a", 150) + "/" + strings.Repeat("b", 60)
	if _, err := NormalizeRepo(longRepo); err == nil {
		t.Fatal("expected oversized repo rejected")
	}

	// Unsupported PR action ignored cleanly.
	labeled := []byte(`{"action":"labeled","number":42,"repository":{"full_name":"a/b"},"pull_request":{"head":{"sha":"` + sha + `"}}}`)
	lev, err := ParseWebhookEvent("pull_request", labeled)
	if err != nil || !lev.Ignored {
		t.Fatalf("expected labeled action ignored, got %+v err=%v", lev, err)
	}

	// Unknown event ignored cleanly.
	unk, err := ParseWebhookEvent("issues", []byte(`{}`))
	if err != nil || !unk.Ignored {
		t.Fatalf("expected unknown event ignored, got %+v err=%v", unk, err)
	}
}
