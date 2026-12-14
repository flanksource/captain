// Package objectstore is the blob storage Captain keeps session transcripts in:
// a local directory or an S3-compatible bucket, named by one URL.
package objectstore

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/captainconfig"
)

// EnvURL overrides the configured transcript store URL for one process.
const EnvURL = "CAPTAIN_TRANSCRIPT_STORE"

// ErrNotFound reports a key the store does not hold.
var ErrNotFound = errors.New("object not found")

// Store holds immutable objects under slash-separated keys.
type Store interface {
	Put(ctx context.Context, key string, data []byte) error
	// Get returns ErrNotFound for a missing key.
	Get(ctx context.Context, key string) ([]byte, error)
	// DeletePrefix removes every object whose key starts with prefix.
	DeletePrefix(ctx context.Context, prefix string) error
	// URL identifies the store, for logs and cache keys.
	URL() string
}

// Open opens the store a URL names:
//
//   - file:///abs/dir, or a plain path, keeps objects as files under dir;
//   - s3://bucket/prefix keeps them in a bucket. Query parameters: region,
//     endpoint (an S3-compatible service such as MinIO, R2 or GCS interop) and
//     pathStyle=true. Credentials come from the AWS SDK's default chain.
func Open(ctx context.Context, rawURL string) (Store, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("transcript store URL is empty")
	}
	if !strings.Contains(rawURL, "://") {
		return NewFileStore(rawURL)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("parse transcript store URL %q: %w", rawURL, err)
	}
	switch parsed.Scheme {
	case "file":
		return NewFileStore(parsed.Path)
	case "s3":
		return newS3Store(ctx, parsed)
	default:
		return nil, fmt.Errorf("transcript store URL %q: unsupported scheme %q; want file or s3", rawURL, parsed.Scheme)
	}
}

// DefaultURL is the transcript store this host uses: $CAPTAIN_TRANSCRIPT_STORE,
// else sessions.storage.url in ~/.captain.yaml, else a directory under the
// user's data home.
func DefaultURL() (string, error) {
	if value := strings.TrimSpace(os.Getenv(EnvURL)); value != "" {
		return value, nil
	}
	cfg, _, err := captainconfig.Load()
	if err != nil {
		return "", err
	}
	if value := strings.TrimSpace(cfg.Sessions.Storage.URL); value != "" {
		return value, nil
	}
	base := os.Getenv("XDG_DATA_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
		base = filepath.Join(home, ".local", "share")
	}
	return "file://" + filepath.Join(base, "captain", "transcripts"), nil
}

// OpenDefault opens DefaultURL.
func OpenDefault(ctx context.Context) (Store, error) {
	rawURL, err := DefaultURL()
	if err != nil {
		return nil, err
	}
	return Open(ctx, rawURL)
}
