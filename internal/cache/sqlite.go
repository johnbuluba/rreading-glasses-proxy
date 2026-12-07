package cache

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, no cgo
)

// SQLite is a file-backed store. Only one process may use a file at a time.
type SQLite struct {
	db   *sql.DB
	log  *slog.Logger
	stop chan struct{}
	wg   sync.WaitGroup
	once sync.Once
}

const sqliteSchema = `
CREATE TABLE IF NOT EXISTS entries (
	key        TEXT PRIMARY KEY,
	expires_at INTEGER NOT NULL,
	entry      BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS entries_expires_at ON entries (expires_at);
`

// NewSQLite opens (or creates) the database at path and removes expired rows
// now and every cleanupInterval.
func NewSQLite(ctx context.Context, path string, cleanupInterval time.Duration, log *slog.Logger) (*SQLite, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("creating cache directory: %w", err)
		}
	}
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(NORMAL)")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	if _, err := db.ExecContext(ctx, sqliteSchema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialising sqlite cache %s: %w", path, err)
	}
	s := &SQLite{db: db, log: log, stop: make(chan struct{})}
	s.cleanup(ctx)
	s.wg.Add(1)
	go s.cleanupLoop(cleanupInterval)
	return s, nil
}

func (s *SQLite) cleanupLoop(every time.Duration) {
	defer s.wg.Done()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
			s.cleanup(context.Background())
		}
	}
}

// cleanup deletes expired rows.
func (s *SQLite) cleanup(ctx context.Context) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM entries WHERE expires_at <= ?`, time.Now().UnixMilli())
	if err != nil {
		s.log.Warn("sqlite cache cleanup failed", "err", err)
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		s.log.Debug("sqlite cache cleanup", "deleted", n)
	}
}

func (s *SQLite) Get(ctx context.Context, key string) (*Entry, bool, error) {
	var b []byte
	err := s.db.QueryRowContext(ctx,
		`SELECT entry FROM entries WHERE key = ? AND expires_at > ?`, key, time.Now().UnixMilli()).Scan(&b)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	e, err := Decode(b)
	if err != nil {
		return nil, false, err
	}
	return e, true, nil
}

func (s *SQLite) Set(ctx context.Context, key string, e *Entry, ttl time.Duration) error {
	b, err := Encode(e)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO entries (key, expires_at, entry) VALUES (?, ?, ?)
		 ON CONFLICT (key) DO UPDATE SET expires_at = excluded.expires_at, entry = excluded.entry`,
		key, time.Now().Add(ttl).UnixMilli(), b)
	return err
}

func (s *SQLite) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

func (s *SQLite) Close() error {
	var err error
	s.once.Do(func() {
		close(s.stop)
		s.wg.Wait()
		err = s.db.Close()
	})
	return err
}
