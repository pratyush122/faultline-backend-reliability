package replay

import (
	"os"
	"path/filepath"
	"testing"
)

func FuzzLoadYAML(f *testing.F) {
	f.Add([]byte("schema_version: \"1\"\nreplay_mode: exact_boundary\n"))
	f.Add([]byte("---\na: 1\n---\nb: 2\n"))
	f.Add([]byte("requests:\n  - path: ../../etc/passwd\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		p := filepath.Join(t.TempDir(), "fuzz.yaml")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return
		}
		_, _ = LoadYAML(p)
	})
}
