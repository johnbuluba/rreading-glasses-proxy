package cache

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/johnbuluba/rreading-glasses-proxy/internal/config"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func entry(body string) *Entry {
	return &Entry{
		Status:   200,
		Header:   http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}},
		Body:     []byte(body),
		StoredAt: time.Now().UTC().Truncate(time.Millisecond),
	}
}

// runStoreSuite checks the behaviour every backend must share.
func runStoreSuite(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	// Unique keys per run so a shared Redis does not leak state between runs.
	ns := KeyVersion + "/test/" + time.Now().Format("150405.000000000") + "/"

	t.Run("miss", func(t *testing.T) {
		if e, ok, err := s.Get(ctx, ns+"missing"); err != nil || ok || e != nil {
			t.Fatalf("got %v %v %v", e, ok, err)
		}
	})
	t.Run("set and get", func(t *testing.T) {
		want := entry(`{"a":1}`)
		if err := s.Set(ctx, ns+"a", want, time.Minute); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.Get(ctx, ns+"a")
		if err != nil || !ok {
			t.Fatalf("get: %v %v", ok, err)
		}
		if got.Status != 200 || !bytes.Equal(got.Body, want.Body) ||
			got.Header.Get("Content-Encoding") != "gzip" || !got.StoredAt.Equal(want.StoredAt) {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("overwrite", func(t *testing.T) {
		_ = s.Set(ctx, ns+"o", entry("one"), time.Minute)
		_ = s.Set(ctx, ns+"o", entry("two"), time.Minute)
		got, ok, _ := s.Get(ctx, ns+"o")
		if !ok || string(got.Body) != "two" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("expiry", func(t *testing.T) {
		if err := s.Set(ctx, ns+"e", entry("x"), 1100*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		if _, ok, _ := s.Get(ctx, ns+"e"); !ok {
			t.Fatal("expired too early")
		}
		time.Sleep(2100 * time.Millisecond)
		if _, ok, _ := s.Get(ctx, ns+"e"); ok {
			t.Fatal("not expired")
		}
	})
	t.Run("large entry", func(t *testing.T) {
		big := strings.Repeat("x", 1<<20)
		if err := s.Set(ctx, ns+"big", entry(big), time.Minute); err != nil {
			t.Fatal(err)
		}
		got, ok, err := s.Get(ctx, ns+"big")
		if err != nil || !ok || len(got.Body) != 1<<20 {
			t.Fatalf("large: %v %v", ok, err)
		}
	})
	t.Run("ping", func(t *testing.T) {
		if err := s.Ping(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMemoryStore(t *testing.T) {
	s, err := NewMemory(64 << 20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	runStoreSuite(t, s)
}

func TestMemoryStoreRejectsEntryLargerThanCache(t *testing.T) {
	s, err := NewMemory(1 << 20)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_ = s.Set(context.Background(), "k", entry(strings.Repeat("x", 2<<20)), time.Minute)
	if _, ok, _ := s.Get(context.Background(), "k"); ok {
		t.Fatal("entry larger than maxBytes was stored")
	}
}

func TestSQLiteStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "cache.db")
	s, err := NewSQLite(context.Background(), path, time.Hour, quiet)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	runStoreSuite(t, s)
}

func TestSQLiteSurvivesReopenAndCleansUp(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "cache.db")
	s, err := NewSQLite(ctx, path, time.Hour, quiet)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Set(ctx, "keep", entry("k"), time.Hour)
	_ = s.Set(ctx, "old", entry("o"), time.Millisecond)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)

	s, err = NewSQLite(ctx, path, time.Hour, quiet) // cleanup runs on open
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, ok, _ := s.Get(ctx, "keep"); !ok {
		t.Fatal("entry lost across reopen")
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM entries`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows after cleanup = %d, %v", n, err)
	}
}

func TestRedisStore(t *testing.T) {
	addr := os.Getenv("RRGP_TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("RRGP_TEST_REDIS_ADDR not set")
	}
	s, err := NewRedis(context.Background(), config.RedisCache{Addr: addr, KeyPrefix: "rrgp-test:"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	runStoreSuite(t, s)
}

func TestNewSelectsBackend(t *testing.T) {
	ctx := context.Background()
	cfg := config.Default().Cache
	s, err := New(ctx, cfg, quiet)
	if err != nil || Enabled(s) {
		t.Fatalf("none: %T %v", s, err)
	}
	cfg.Type = config.CacheMemory
	if s, err = New(ctx, cfg, quiet); err != nil || !Enabled(s) {
		t.Fatalf("memory: %T %v", s, err)
	}
	_ = s.Close()
	cfg.Type = config.CacheSQLite
	cfg.SQLite.Path = filepath.Join(t.TempDir(), "c.db")
	if s, err = New(ctx, cfg, quiet); err != nil {
		t.Fatalf("sqlite: %v", err)
	}
	_ = s.Close()
	cfg.Type = config.CacheRedis
	cfg.Redis.Addr = "127.0.0.1:1"
	if _, err = New(ctx, cfg, quiet); err == nil {
		t.Fatal("redis with unreachable server should fail")
	}
}

func TestKey(t *testing.T) {
	a, _ := url.Parse("/author/1?b=2&a=1")
	b, _ := url.Parse("/author/1?a=1&b=2")
	if Key(a) != Key(b) || Key(a) != "v1:/author/1?a=1&b=2" {
		t.Fatalf("%q vs %q", Key(a), Key(b))
	}
	c, _ := url.Parse("/work/5")
	if Key(c) != "v1:/work/5" {
		t.Fatal(Key(c))
	}
	d, _ := url.Parse("/book/bulk?id=3&id=1")
	if Key(d) != "v1:/book/bulk?id=3&id=1" {
		t.Fatal(Key(d))
	}
}

func TestCodec(t *testing.T) {
	e := entry("body")
	e.Header.Set("Location", "/work/1")
	b, err := Encode(e)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(b)
	if err != nil || got.Status != 200 || string(got.Body) != "body" || got.Header.Get("Location") != "/work/1" {
		t.Fatalf("%+v %v", got, err)
	}
	for _, bad := range [][]byte{nil, {9, 0, 0, 0, 0}, {1, 0, 0, 0, 99, '{'}} {
		if _, err := Decode(bad); err == nil {
			t.Errorf("decoded garbage %v", bad)
		}
	}
}

func TestEncodedSizeLimit(t *testing.T) {
	for _, c := range []struct {
		meta, body int
		ok         bool
	}{
		{100, 8 << 20, true},
		{100, MaxEncodedSize - 105, true},
		{100, MaxEncodedSize - 104, false},
		{MaxEncodedSize + 1, 0, false},
	} {
		if got := encodedSizeOK(c.meta, c.body); got != c.ok {
			t.Errorf("encodedSizeOK(%d, %d) = %v, want %v", c.meta, c.body, got, c.ok)
		}
	}
}
