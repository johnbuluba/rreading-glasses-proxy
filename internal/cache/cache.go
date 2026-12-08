// Package cache stores answers from the public fallback instance so they can
// be served again when every upstream is failing.
package cache

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/johnbuluba/rreading-glasses-proxy/internal/config"
)

// Entry is one cached HTTP response.
type Entry struct {
	Status   int
	Header   http.Header
	Body     []byte
	StoredAt time.Time
}

// Size is the approximate memory footprint of the entry.
func (e *Entry) Size() int {
	n := len(e.Body) + 64
	for k, vs := range e.Header {
		n += len(k)
		for _, v := range vs {
			n += len(v)
		}
	}
	return n
}

// Store is a cache backend. Implementations must be safe for concurrent use.
type Store interface {
	// Get returns the entry for key. A missing or expired key returns
	// (nil, false, nil).
	Get(ctx context.Context, key string) (*Entry, bool, error)
	// Set stores the entry for key for ttl.
	Set(ctx context.Context, key string, e *Entry, ttl time.Duration) error
	// Ping reports whether the backend is usable.
	Ping(ctx context.Context) error
	// Close releases resources.
	Close() error
}

// KeyVersion prefixes every key so the entry format can change later.
// v2: entries for /author, /work and /series are verified to carry the
// requested ID; v1 entries may not be and are never read.
const KeyVersion = "v2:"

// Key returns the cache key for a request URL: path plus query with the
// parameters sorted by name (values keep their order).
func Key(u *url.URL) string {
	k := KeyVersion + u.EscapedPath()
	if q := u.Query(); len(q) > 0 {
		k += "?" + q.Encode()
	}
	return k
}

// New creates the store selected by cfg.Type.
func New(ctx context.Context, cfg config.Cache, log *slog.Logger) (Store, error) {
	switch cfg.Type {
	case config.CacheNone, "":
		return Noop{}, nil
	case config.CacheMemory:
		return NewMemory(int64(cfg.Memory.MaxBytes))
	case config.CacheSQLite:
		return NewSQLite(ctx, cfg.SQLite.Path, cfg.SQLite.CleanupInterval, log)
	case config.CacheRedis:
		return NewRedis(ctx, cfg.Redis)
	}
	return nil, fmt.Errorf("unknown cache type %q", cfg.Type)
}

// Noop is the store used when caching is disabled.
type Noop struct{}

func (Noop) Get(context.Context, string) (*Entry, bool, error)        { return nil, false, nil }
func (Noop) Set(context.Context, string, *Entry, time.Duration) error { return nil }
func (Noop) Ping(context.Context) error                               { return nil }
func (Noop) Close() error                                             { return nil }

// Enabled reports whether s actually caches.
func Enabled(s Store) bool {
	_, noop := s.(Noop)
	return s != nil && !noop
}

// Encoding: 1 byte format version, 4 bytes big-endian metadata length,
// metadata as JSON, then the raw body.
const formatV1 = 1

type meta struct {
	Status   int         `json:"s"`
	Header   http.Header `json:"h,omitempty"`
	StoredAt time.Time   `json:"t"`
}

// MaxEncodedSize bounds an encoded entry. The proxy caches far smaller
// answers (cache.maxEntryBytes); this guards the format's 32-bit length field
// and the allocation below against misuse of the package.
const MaxEncodedSize = 1 << 30

// ErrTooLarge is returned by Encode for entries above MaxEncodedSize.
var ErrTooLarge = errors.New("cache entry too large")

// encodedSizeOK reports whether metadata and body of these lengths fit.
func encodedSizeOK(metaLen, bodyLen int) bool {
	return metaLen <= MaxEncodedSize && bodyLen <= MaxEncodedSize-5-metaLen
}

// Encode serialises an entry.
func Encode(e *Entry) ([]byte, error) {
	m, err := json.Marshal(meta{Status: e.Status, Header: e.Header, StoredAt: e.StoredAt})
	if err != nil {
		return nil, err
	}
	if !encodedSizeOK(len(m), len(e.Body)) {
		return nil, ErrTooLarge
	}
	out := make([]byte, 0, 5+len(m)+len(e.Body))
	out = append(out, formatV1)
	out = binary.BigEndian.AppendUint32(out, uint32(len(m)))
	out = append(out, m...)
	return append(out, e.Body...), nil
}

// ErrCorrupt is returned for entries that cannot be decoded.
var ErrCorrupt = errors.New("corrupt cache entry")

// Decode parses an entry produced by Encode.
func Decode(b []byte) (*Entry, error) {
	if len(b) < 5 || b[0] != formatV1 {
		return nil, ErrCorrupt
	}
	n := int(binary.BigEndian.Uint32(b[1:5]))
	if 5+n > len(b) {
		return nil, ErrCorrupt
	}
	var m meta
	if err := json.Unmarshal(b[5:5+n], &m); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	body := make([]byte, len(b)-5-n)
	copy(body, b[5+n:])
	return &Entry{Status: m.Status, Header: m.Header, Body: body, StoredAt: m.StoredAt}, nil
}
