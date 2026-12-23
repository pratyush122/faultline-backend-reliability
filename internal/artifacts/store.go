package artifacts

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const MaxArtifactBytes = 16 << 20 // 16 MiB per stored artifact

var (
	ErrInvalidPath = errors.New("invalid artifact path")
	ErrTooLarge    = errors.New("artifact exceeds maximum size")
	ErrNotFound    = errors.New("artifact not found")

	uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

	allowedFiles = map[string]struct {
		kind        string
		contentType string
	}{
		"report.json":  {kind: "report_json", contentType: "application/json; charset=utf-8"},
		"events.jsonl": {kind: "events_jsonl", contentType: "application/x-ndjson; charset=utf-8"},
		"report.html":  {kind: "report_html", contentType: "text/html; charset=utf-8"},
		"replay.yaml":  {kind: "replay_yaml", contentType: "application/yaml; charset=utf-8"},
	}
)

// StoredMeta summarizes a safely persisted artifact file.
type StoredMeta struct {
	Kind        string
	Filename    string
	ContentType string
	SizeBytes   int64
	SHA256      string
	StoragePath string
}

// Store manages local artifact storage rooted under a single directory with strict traversal checks.
type Store struct {
	rootAbs string
}

// NewStore creates or validates an artifact store rooted at rootDir.
func NewStore(rootDir string) (*Store, error) {
	if strings.TrimSpace(rootDir) == "" {
		return nil, errors.New("artifact root directory is required")
	}
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve artifact root: %w", err)
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return nil, fmt.Errorf("create artifact root: %w", err)
	}
	return &Store{rootAbs: abs}, nil
}

// Root returns the normalized absolute root directory.
func (s *Store) Root() string { return s.rootAbs }

// ValidateFile checks that runID is a lowercase canonical UUID and filename is allowlisted.
func ValidateFile(runID, filename string) (kind, contentType string, err error) {
	if !uuidRe.MatchString(runID) {
		return "", "", fmt.Errorf("%w: run_id must be a canonical UUID", ErrInvalidPath)
	}
	meta, ok := allowedFiles[filename]
	if !ok {
		return "", "", fmt.Errorf("%w: disallowed artifact filename %q", ErrInvalidPath, filename)
	}
	return meta.kind, meta.contentType, nil
}

func (s *Store) resolvePath(runID string, fenceToken *int64, filename string) (abs, rel, kind, contentType string, err error) {
	kind, contentType, err = ValidateFile(runID, filename)
	if err != nil {
		return "", "", "", "", err
	}
	if fenceToken != nil {
		if *fenceToken < 0 {
			return "", "", "", "", fmt.Errorf("%w: negative fence token", ErrInvalidPath)
		}
		rel = filepath.Join(runID, strconv.FormatInt(*fenceToken, 10), filename)
	} else {
		rel = filepath.Join(runID, filename)
	}
	abs = filepath.Join(s.rootAbs, rel)
	check, err := filepath.Rel(s.rootAbs, abs)
	if err != nil || strings.HasPrefix(check, "..") || filepath.IsAbs(check) {
		return "", "", "", "", fmt.Errorf("%w: path escapes root", ErrInvalidPath)
	}
	return abs, filepath.ToSlash(rel), kind, contentType, nil
}

// Save atomically writes bounded artifact bytes under <runID>/<filename>.
func (s *Store) Save(runID, filename string, data []byte) (StoredMeta, error) {
	return s.saveInternal(runID, nil, filename, data)
}

// SaveFenced atomically writes bounded artifact bytes under <runID>/<fenceToken>/<filename>
// so a zombie worker cannot overwrite a winning worker's committed artifacts.
func (s *Store) SaveFenced(runID string, fenceToken int64, filename string, data []byte) (StoredMeta, error) {
	return s.saveInternal(runID, &fenceToken, filename, data)
}

func (s *Store) saveInternal(runID string, fenceToken *int64, filename string, data []byte) (StoredMeta, error) {
	if int64(len(data)) > MaxArtifactBytes {
		return StoredMeta{}, fmt.Errorf("%w: %d > %d", ErrTooLarge, len(data), MaxArtifactBytes)
	}
	abs, rel, kind, contentType, err := s.resolvePath(runID, fenceToken, filename)
	if err != nil {
		return StoredMeta{}, err
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return StoredMeta{}, fmt.Errorf("create run artifact dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".art-*.tmp")
	if err != nil {
		return StoredMeta{}, fmt.Errorf("create temp artifact: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpPath) }
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		cleanup()
		return StoredMeta{}, fmt.Errorf("chmod temp artifact: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return StoredMeta{}, fmt.Errorf("write temp artifact: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return StoredMeta{}, fmt.Errorf("sync temp artifact: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return StoredMeta{}, fmt.Errorf("close temp artifact: %w", err)
	}
	if err := os.Rename(tmpPath, abs); err != nil {
		cleanup()
		return StoredMeta{}, fmt.Errorf("commit artifact: %w", err)
	}
	sum := sha256.Sum256(data)
	return StoredMeta{
		Kind:        kind,
		Filename:    filename,
		ContentType: contentType,
		SizeBytes:   int64(len(data)),
		SHA256:      hex.EncodeToString(sum[:]),
		StoragePath: rel,
	}, nil
}

// SaveFromFile ingests an existing non-symlink bounded file into <runID>/<filename>.
func (s *Store) SaveFromFile(runID, filename, srcPath string) (StoredMeta, error) {
	return s.saveFromFileInternal(runID, nil, filename, srcPath)
}

// SaveFromFileFenced ingests an existing non-symlink bounded file into <runID>/<fenceToken>/<filename>.
func (s *Store) SaveFromFileFenced(runID string, fenceToken int64, filename, srcPath string) (StoredMeta, error) {
	return s.saveFromFileInternal(runID, &fenceToken, filename, srcPath)
}

func (s *Store) saveFromFileInternal(runID string, fenceToken *int64, filename, srcPath string) (StoredMeta, error) {
	li, err := os.Lstat(srcPath)
	if err != nil {
		return StoredMeta{}, fmt.Errorf("stat source artifact: %w", err)
	}
	if li.Mode()&os.ModeSymlink != 0 || !li.Mode().IsRegular() {
		return StoredMeta{}, fmt.Errorf("%w: source artifact must be a regular non-symlink file", ErrInvalidPath)
	}
	f, err := os.Open(srcPath)
	if err != nil {
		return StoredMeta{}, fmt.Errorf("open source artifact: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxArtifactBytes+1))
	if err != nil {
		return StoredMeta{}, fmt.Errorf("read source artifact: %w", err)
	}
	if int64(len(data)) > MaxArtifactBytes {
		return StoredMeta{}, fmt.Errorf("%w: %d > %d", ErrTooLarge, len(data), MaxArtifactBytes)
	}
	return s.saveInternal(runID, fenceToken, filename, data)
}

// DeleteFenceDir removes staged artifacts for a rejected/fenced worker attempt.
func (s *Store) DeleteFenceDir(runID string, fenceToken int64) error {
	if !uuidRe.MatchString(runID) || fenceToken < 0 {
		return ErrInvalidPath
	}
	rel := filepath.Join(runID, strconv.FormatInt(fenceToken, 10))
	abs := filepath.Join(s.rootAbs, rel)
	check, err := filepath.Rel(s.rootAbs, abs)
	if err != nil || strings.HasPrefix(check, "..") || filepath.IsAbs(check) {
		return ErrInvalidPath
	}
	return os.RemoveAll(abs)
}

// Open opens a stored artifact under <runID>/<filename>.
func (s *Store) Open(runID, filename string) (io.ReadCloser, string, error) {
	abs, _, _, contentType, err := s.resolvePath(runID, nil, filename)
	if err != nil {
		return nil, "", err
	}
	return openVerified(s.rootAbs, abs, contentType)
}

// OpenByStoragePath safely opens an artifact from a DB-recorded relative storage path
// (<runID>/<filename> or <runID>/<fenceToken>/<filename>) using os.OpenRoot.
func (s *Store) OpenByStoragePath(storagePath string) (io.ReadCloser, string, error) {
	clean := filepath.ToSlash(strings.TrimSpace(storagePath))
	parts := strings.Split(clean, "/")
	var runID, filename string
	switch len(parts) {
	case 2:
		runID, filename = parts[0], parts[1]
	case 3:
		runID, filename = parts[0], parts[2]
		if n, err := strconv.ParseInt(parts[1], 10, 64); err != nil || n < 0 {
			return nil, "", fmt.Errorf("%w: invalid fence directory", ErrInvalidPath)
		}
	default:
		return nil, "", fmt.Errorf("%w: invalid storage path layout", ErrInvalidPath)
	}
	_, contentType, err := ValidateFile(runID, filename)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(s.rootAbs)
	if err != nil {
		return nil, "", fmt.Errorf("open artifact root: %w", err)
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(clean))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", ErrNotFound
		}
		return nil, "", fmt.Errorf("open artifact: %w", err)
	}
	return f, contentType, nil
}

func openVerified(rootAbs, abs, contentType string) (io.ReadCloser, string, error) {
	rel, err := filepath.Rel(rootAbs, abs)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return nil, "", ErrInvalidPath
	}
	root, err := os.OpenRoot(rootAbs)
	if err != nil {
		return nil, "", fmt.Errorf("open artifact root: %w", err)
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", ErrNotFound
		}
		return nil, "", fmt.Errorf("open artifact: %w", err)
	}
	return f, contentType, nil
}
