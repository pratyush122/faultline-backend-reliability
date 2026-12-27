package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

func TestRenderMarkdownReportNeutralizesUntrustedInput(t *testing.T) {
	reps := []*domain.RunReport{
		{
			Scenario: "crash-after-payment \\| <script>alert(1)</script> [click](https://evil.test)\nspoofed\u202E",
			AppImage: "faultline/checkout:buggy-payment",
			Verdict:  domain.Verdict("FAIL` | <img src=x> " + CommentMarker),
			Invariants: []domain.InvariantResult{
				{
					Name:    "one_charge_per_checkout",
					Verdict: domain.Verdict("BOGUS` | " + CommentMarker),
					Actual:  "2 charges " + CommentMarker + " <!-- x --> postgresql://user:secretpass@db:5432/app Bearer supersecrettoken123 " + strings.Repeat("é", 120),
				},
			},
		},
		{
			Scenario: "basic-checkout",
			AppImage: "faultline/checkout:correct",
			Verdict:  domain.VerdictPass,
		},
	}

	md := RenderMarkdownReport(reps, PRMetadata{
		Repository: "pratyush122/faultline-backend-reliability",
		PRNumber:   42,
		CommitSHA:  "0123456789abcdef0123456789abcdef01234567",
	})

	if strings.Count(md, CommentMarker) != 1 {
		t.Fatalf("expected exactly 1 comment marker (spoof neutralized), got %d:\n%s", strings.Count(md, CommentMarker), md)
	}
	if strings.Contains(md, "<script>") || strings.Contains(md, "<img") || strings.Contains(md, "secretpass") || strings.Contains(md, "supersecrettoken123") || strings.Contains(md, "\u202E") {
		t.Fatalf("expected HTML/secrets/BiDi neutralized:\n%s", md)
	}
	if strings.Contains(md, "[click](") {
		t.Fatalf("expected markdown link neutralized:\n%s", md)
	}
	if !strings.Contains(md, "**Status:** `INCONCLUSIVE`") || !strings.Contains(md, "0123456789ab") || !strings.Contains(md, "faultline replay replay.yaml") {
		t.Fatalf("missing expected report sections:\n%s", md)
	}
	if !strings.Contains(md, "`INCONCLUSIVE`") {
		t.Fatalf("expected unknown verdict normalized to INCONCLUSIVE:\n%s", md)
	}
}

func TestUpsertPRCommentCreateAndUpdate(t *testing.T) {
	var created, patched bool
	var gotMethod, gotPath, gotBody string
	comments := []map[string]any{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		if r.Header.Get("Authorization") != "Bearer gh_test_token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/pratyush122/faultline/issues/42/comments":
			_ = json.NewEncoder(w).Encode(comments)
		case r.Method == http.MethodPost && r.URL.Path == "/repos/pratyush122/faultline/issues/42/comments":
			created = true
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotBody = body.Body
			comments = append(comments, map[string]any{"id": 901, "body": body.Body, "user": map[string]any{"login": "github-actions[bot]"}})
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 901, "html_url": "https://example.test/c/901"})
		case r.Method == http.MethodPatch && r.URL.Path == "/repos/pratyush122/faultline/issues/comments/901":
			patched = true
			var body struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotBody = body.Body
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 901, "html_url": "https://example.test/c/901"})
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Pre-seed a spoofed marker comment by another user; AuthorLogin filter must skip it.
	comments = append(comments, map[string]any{"id": 500, "body": CommentMarker + " spoof", "user": map[string]any{"login": "random-user"}})
	cfg := ClientConfig{
		BaseURL:     srv.URL,
		Token:       "gh_test_token",
		Repository:  "Pratyush122/Faultline",
		AuthorLogin: "github-actions[bot]",
	}
	res1, err := UpsertPRComment(context.Background(), cfg, 42, CommentMarker+"\nrun 1")
	if err != nil || !created || res1.Updated || res1.CommentID != 901 {
		t.Fatalf("first upsert failed: res=%+v created=%v err=%v", res1, created, err)
	}
	res2, err := UpsertPRComment(context.Background(), cfg, 42, CommentMarker+"\nrun 2")
	if err != nil || !patched || !res2.Updated || res2.CommentID != 901 {
		t.Fatalf("second upsert failed: res=%+v patched=%v method=%s path=%s err=%v", res2, patched, gotMethod, gotPath, err)
	}
	if !strings.Contains(gotBody, "run 2") {
		t.Fatalf("expected updated body, got %q", gotBody)
	}

	// Non-loopback plain HTTP API base must be rejected.
	if _, err := UpsertPRComment(context.Background(), ClientConfig{
		BaseURL:    "http://evil.example.com",
		Token:      "gh_test_token",
		Repository: "a/b",
	}, 1, CommentMarker+"\nx"); err == nil {
		t.Fatal("expected non-loopback http:// rejected")
	}
}

func TestUpsertPRCommentBlocksRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.com/steal", http.StatusFound)
	}))
	defer srv.Close()

	_, err := UpsertPRComment(context.Background(), ClientConfig{
		BaseURL:    srv.URL,
		Token:      "secret_tok_value",
		Repository: "a/b",
	}, 1, CommentMarker+"\nx")
	if err == nil {
		t.Fatal("expected redirect blocked")
	}
	if strings.Contains(err.Error(), "secret_tok_value") {
		t.Fatalf("error leaked token: %v", err)
	}
}
