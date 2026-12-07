package cache

import (
	"context"
	"errors"
	"time"

	"github.com/dgraph-io/ristretto/v2"
	lib_store "github.com/eko/gocache/lib/v4/store"
	ristretto_store "github.com/eko/gocache/store/ristretto/v4"
)

// Memory is an in-process cache bounded by total entry size.
type Memory struct {
	client *ristretto.Cache[string, []byte]
	store  *ristretto_store.RistrettoStore[string, []byte]
}

// NewMemory creates a memory store holding at most maxBytes of entries.
func NewMemory(maxBytes int64) (*Memory, error) {
	// Ristretto recommends ~10 counters per expected item; assume small
	// entries (~4 KiB) so counters are never the limiting factor.
	counters := max(maxBytes/4096*10, 1000)
	client, err := ristretto.NewCache(&ristretto.Config[string, []byte]{
		NumCounters:        counters,
		MaxCost:            maxBytes,
		BufferItems:        64,
		IgnoreInternalCost: true,
	})
	if err != nil {
		return nil, err
	}
	return &Memory{client: client, store: ristretto_store.NewRistretto[string, []byte](client)}, nil
}

func (m *Memory) Get(ctx context.Context, key string) (*Entry, bool, error) {
	v, err := m.store.Get(ctx, key)
	if errors.Is(err, lib_store.NotFound{}) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	e, err := Decode(v.([]byte))
	if err != nil {
		return nil, false, err
	}
	return e, true, nil
}

// errNotAdmitted is returned when the memory cache declines an entry (it is
// larger than the whole cache or the admission policy dropped it).
var errNotAdmitted = errors.New("memory cache did not admit entry")

func (m *Memory) Set(ctx context.Context, key string, e *Entry, ttl time.Duration) error {
	b, err := Encode(e)
	if err != nil {
		return err
	}
	// gocache's error message embeds the value, which may be megabytes; use our own.
	if err := m.store.Set(ctx, key, b,
		lib_store.WithCost(int64(len(b))),
		lib_store.WithExpiration(ttl),
		lib_store.WithSynchronousSet(),
	); err != nil {
		return errNotAdmitted
	}
	return nil
}

func (m *Memory) Ping(context.Context) error { return nil }

func (m *Memory) Close() error {
	m.client.Close()
	return nil
}
