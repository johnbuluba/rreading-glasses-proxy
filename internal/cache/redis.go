package cache

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"time"

	lib_store "github.com/eko/gocache/lib/v4/store"
	redis_store "github.com/eko/gocache/store/redis/v4"
	"github.com/redis/go-redis/v9"

	"github.com/johnbuluba/rreading-glasses-proxy/internal/config"
)

// Redis stores entries in Redis or a compatible server (Valkey, Dragonfly, KeyDB).
type Redis struct {
	client *redis.Client
	store  *redis_store.RedisStore
	prefix string
}

// NewRedis connects to the configured server and checks it answers.
func NewRedis(ctx context.Context, cfg config.RedisCache) (*Redis, error) {
	opts := &redis.Options{
		Addr:     cfg.Addr,
		DB:       cfg.DB,
		Username: cfg.Username,
		Password: cfg.Password,
	}
	if cfg.TLS {
		opts.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	client := redis.NewClient(opts)
	r := &Redis{client: client, store: redis_store.NewRedis(client), prefix: cfg.KeyPrefix}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := r.Ping(pctx); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("connecting to redis at %s: %w", cfg.Addr, err)
	}
	return r, nil
}

func (r *Redis) Get(ctx context.Context, key string) (*Entry, bool, error) {
	v, err := r.store.Get(ctx, r.prefix+key)
	if errors.Is(err, lib_store.NotFound{}) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	s, ok := v.(string)
	if !ok {
		return nil, false, ErrCorrupt
	}
	e, err := Decode([]byte(s))
	if err != nil {
		return nil, false, err
	}
	return e, true, nil
}

func (r *Redis) Set(ctx context.Context, key string, e *Entry, ttl time.Duration) error {
	b, err := Encode(e)
	if err != nil {
		return err
	}
	return r.store.Set(ctx, r.prefix+key, b, lib_store.WithExpiration(ttl))
}

func (r *Redis) Ping(ctx context.Context) error { return r.client.Ping(ctx).Err() }

func (r *Redis) Close() error { return r.client.Close() }
