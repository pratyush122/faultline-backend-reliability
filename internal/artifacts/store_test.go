package artifacts

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreSaveOpenAndTraversalGuards(t *testing.T) {
	const runID = "11111111-2222-3333-4444-555555555555"
	st, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	payload := []byte(`{"ok":true}`)
	meta, err := st.Save(runID, "report.json", payload)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	if meta.Kind != "report_json" || meta.SizeBytes != int64(len(payload)) || meta.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected metadata: %+v", meta)
	}

	rc, ct, err := st.Open(runID, "report.json")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != string(payload) || ct == "" {
		t.Fatalf("unexpected read: %q ct=%q", got, ct)
	}

	// Reject traversal, invalid UUID, and non-allowlisted filename.
	for _, bad := range [][2]string{
		{"../escape", "report.json"},
		{runID, "../secret.txt"},
		{runID, "arbitrary.sh"},
		{"not-a-uuid", "report.json"},
	} {
		if _, err := st.Save(bad[0], bad[1], payload); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("expected ErrInvalidPath for %v, got %v", bad, err)
		}
		if _, _, err := st.Open(bad[0], bad[1]); !errors.Is(err, ErrInvalidPath) {
			t.Fatalf("expected ErrInvalidPath on Open for %v, got %v", bad, err)
		}
	}

	// Missing valid file returns ErrNotFound.
	if _, _, err := st.Open(runID, "replay.yaml"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// Oversized Save rejected.
	if _, err := st.Save(runID, "events.jsonl", make([]byte, MaxArtifactBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}

	// SaveFromFile round-trip.
	src := filepath.Join(t.TempDir(), "src.yaml")
	if err := os.WriteFile(src, []byte("schema_version: \"1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m2, err := st.SaveFromFile(runID, "replay.yaml", src)
	if err != nil || m2.Kind != "replay_yaml" {
		t.Fatalf("SaveFromFile failed: %+v err=%v", m2, err)
	}

	// Fenced saves isolate attempts and allow safe deletion of rejected attempt dirs.
	mf1, err := st.SaveFenced(runID, 1, "report.json", []byte(`{"attempt":1}`))
	if err != nil {
		t.Fatal(err)
	}
	mf2, err := st.SaveFenced(runID, 2, "report.json", []byte(`{"attempt":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if mf1.StoragePath == mf2.StoragePath {
		t.Fatalf("expected distinct fenced paths, got %q", mf1.StoragePath)
	}
	rc2, _, err := st.OpenByStoragePath(mf2.StoragePath)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := io.ReadAll(rc2)
	_ = rc2.Close()
	if string(b2) != `{"attempt":2}` {
		t.Fatalf("unexpected fenced read: %q", b2)
	}
	if err := st.DeleteFenceDir(runID, 1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.OpenByStoragePath(mf1.StoragePath); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after DeleteFenceDir, got %v", err)
	}
	if _, _, err := st.OpenByStoragePath(runID + "/../escape/report.json"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for traversal storage path, got %v", err)
	}
}
