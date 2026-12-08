// Package config loads the proxy configuration from built-in defaults, an
// optional YAML file and RRGP_* environment variables, in that order.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/knadh/koanf/providers/confmap"
	"github.com/knadh/koanf/v2"
	"go.yaml.in/yaml/v3"
)

// EnvPrefix is the prefix of environment variables that override config.
const EnvPrefix = "RRGP_"

// Cache types.
const (
	CacheNone   = "none"
	CacheMemory = "memory"
	CacheSQLite = "sqlite"
	CacheRedis  = "redis"
)

// Config is the full proxy configuration.
type Config struct {
	Listen          string        `koanf:"listen" yaml:"listen"`
	AdminListen     string        `koanf:"adminlisten" yaml:"adminListen"`
	RequestDeadline time.Duration `koanf:"requestdeadline" yaml:"requestDeadline"`
	FallbackOn      []int         `koanf:"fallbackon" yaml:"fallbackOn"`
	Local           Local         `koanf:"local" yaml:"local"`
	Public          Public        `koanf:"public" yaml:"public"`
	Cache           Cache         `koanf:"cache" yaml:"cache"`
	Log             Log           `koanf:"log" yaml:"log"`

	unknownEnv []string // RRGP_* variables that match no config key
}

// Local configures the user's own rreading-glasses instances.
type Local struct {
	URLs     []string      `koanf:"urls" yaml:"urls"`
	Timeout  time.Duration `koanf:"timeout" yaml:"timeout"`
	Cooldown Cooldown      `koanf:"cooldown" yaml:"cooldown"`
}

// Cooldown configures skipping a failing local instance for a while.
type Cooldown struct {
	Failures int           `koanf:"failures" yaml:"failures"`
	Duration time.Duration `koanf:"duration" yaml:"duration"`
}

// Public configures the public fallback instance.
type Public struct {
	Enabled       bool          `koanf:"enabled" yaml:"enabled"`
	URL           string        `koanf:"url" yaml:"url"`
	Timeout       time.Duration `koanf:"timeout" yaml:"timeout"`
	MaxConcurrent int           `koanf:"maxconcurrent" yaml:"maxConcurrent"`
	UserAgent     string        `koanf:"useragent" yaml:"userAgent"`
	// AuthorRefresh allows author refreshes (GET /author/{id} without
	// ?edition=) to be answered from the public instance or the cache.
	AuthorRefresh bool `koanf:"authorrefresh" yaml:"authorRefresh"`
}

// Cache configures the cache of public fallback answers.
type Cache struct {
	Type          string        `koanf:"type" yaml:"type"`
	MaxTTL        time.Duration `koanf:"maxttl" yaml:"maxTTL"`
	MaxEntryBytes ByteSize      `koanf:"maxentrybytes" yaml:"maxEntryBytes"`
	Memory        MemoryCache   `koanf:"memory" yaml:"memory"`
	SQLite        SQLiteCache   `koanf:"sqlite" yaml:"sqlite"`
	Redis         RedisCache    `koanf:"redis" yaml:"redis"`
}

// MemoryCache configures the in-memory cache.
type MemoryCache struct {
	MaxBytes ByteSize `koanf:"maxbytes" yaml:"maxBytes"`
}

// SQLiteCache configures the SQLite cache.
type SQLiteCache struct {
	Path            string        `koanf:"path" yaml:"path"`
	CleanupInterval time.Duration `koanf:"cleanupinterval" yaml:"cleanupInterval"`
}

// RedisCache configures the Redis (or Valkey, Dragonfly, KeyDB) cache.
type RedisCache struct {
	Addr      string `koanf:"addr" yaml:"addr"`
	DB        int    `koanf:"db" yaml:"db"`
	Username  string `koanf:"username" yaml:"username"`
	Password  string `koanf:"password" yaml:"password"`
	TLS       bool   `koanf:"tls" yaml:"tls"`
	KeyPrefix string `koanf:"keyprefix" yaml:"keyPrefix"`
}

// Log configures logging.
type Log struct {
	Level  string `koanf:"level" yaml:"level"`
	Format string `koanf:"format" yaml:"format"`
}

// Default returns the built-in defaults.
func Default() *Config {
	return &Config{
		Listen:          ":8788",
		AdminListen:     ":9090",
		RequestDeadline: 60 * time.Second,
		FallbackOn:      []int{429, 500, 502, 503, 504},
		Local: Local{
			Timeout:  25 * time.Second,
			Cooldown: Cooldown{Failures: 3, Duration: 60 * time.Second},
		},
		Public: Public{
			Enabled:       true,
			URL:           "https://hardcover.bookinfo.pro",
			Timeout:       30 * time.Second,
			MaxConcurrent: 4,
		},
		Cache: Cache{
			Type:          CacheNone,
			MaxTTL:        6 * time.Hour,
			MaxEntryBytes: 8 << 20,
			Memory:        MemoryCache{MaxBytes: 128 << 20},
			SQLite:        SQLiteCache{Path: "/data/cache.db", CleanupInterval: 10 * time.Minute},
			Redis:         RedisCache{Addr: "redis:6379", KeyPrefix: "rrgp:"},
		},
		Log: Log{Level: "info", Format: "json"},
	}
}

// Load builds the configuration. path may be empty (no file). environ is
// usually os.Environ(); only RRGP_* variables are used, with "__" separating
// levels (RRGP_CACHE__TYPE) and commas separating list items.
func Load(path string, environ []string) (*Config, error) {
	k := koanf.New(".")

	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("reading config file: %w", err)
		}
		var m map[string]any
		if err := yaml.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("parsing config file %s: %w", path, err)
		}
		fileKeys := koanf.New(".")
		if err := fileKeys.Load(confmap.Provider(lowerKeys(m), "."), nil); err != nil {
			return nil, err
		}
		if unknown := unknownKeys(fileKeys.Keys()); len(unknown) > 0 {
			return nil, fmt.Errorf("unknown key(s) in %s: %s", path, strings.Join(unknown, ", "))
		}
		if err := k.Merge(fileKeys); err != nil {
			return nil, err
		}
	}

	// Unknown RRGP_* variables only warn: Kubernetes injects <SERVICE>_PORT
	// style variables that may share the prefix.
	envKeys := koanf.New(".")
	if err := envKeys.Load(confmap.Provider(envMap(environ), "."), nil); err != nil {
		return nil, err
	}
	unknownEnv := unknownKeys(envKeys.Keys())
	for _, key := range unknownEnv {
		envKeys.Delete(key)
	}
	if err := k.Merge(envKeys); err != nil {
		return nil, err
	}

	cfg := Default()
	if err := k.Unmarshal("", cfg); err != nil {
		return nil, fmt.Errorf("decoding config: %w", err)
	}
	for i, u := range cfg.Local.URLs {
		cfg.Local.URLs[i] = strings.TrimSpace(u)
	}
	cfg.Cache.Type = strings.ToLower(strings.TrimSpace(cfg.Cache.Type))
	for _, key := range unknownEnv {
		cfg.unknownEnv = append(cfg.unknownEnv, EnvPrefix+strings.ToUpper(strings.ReplaceAll(key, ".", "__")))
	}
	return cfg, nil
}

// listKeys are the config keys whose env values are comma-separated lists.
var listKeys = map[string]bool{"local.urls": true, "fallbackon": true}

// envMap turns RRGP_A__B=v into {"a.b": v}, splitting list keys on commas.
func envMap(environ []string) map[string]any {
	out := map[string]any{}
	for _, kv := range environ {
		key, val, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(key, EnvPrefix) || key == EnvPrefix+"CONFIG" {
			continue
		}
		key = strings.ToLower(strings.TrimPrefix(key, EnvPrefix))
		key = strings.ReplaceAll(key, "__", ".")
		if listKeys[key] {
			items := []any{}
			for _, item := range strings.Split(val, ",") {
				if item = strings.TrimSpace(item); item != "" {
					items = append(items, item)
				}
			}
			out[key] = items
			continue
		}
		out[key] = val
	}
	return out
}

// knownKeys lists every leaf config key, derived from the koanf struct tags.
var knownKeys = func() map[string]bool {
	keys := map[string]bool{}
	var walk func(t reflect.Type, prefix string)
	walk = func(t reflect.Type, prefix string) {
		for i := range t.NumField() {
			f := t.Field(i)
			key := prefix + f.Tag.Get("koanf")
			if f.Type.Kind() == reflect.Struct && f.Type != reflect.TypeFor[time.Duration]() {
				walk(f.Type, key+".")
				continue
			}
			keys[key] = true
		}
	}
	walk(reflect.TypeFor[Config](), "")
	return keys
}()

func unknownKeys(keys []string) []string {
	var out []string
	for _, k := range keys {
		if !knownKeys[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// lowerKeys lowercases map keys recursively so file keys (camelCase) and env
// keys (upper case) address the same config entries.
func lowerKeys(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			v = lowerKeys(sub)
		}
		out[strings.ToLower(k)] = v
	}
	return out
}

// Validate checks the configuration and returns all problems found.
func (c *Config) Validate() error {
	var errs []error
	add := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if c.Listen == "" {
		add("listen must not be empty")
	}
	if c.AdminListen == "" {
		add("adminListen must not be empty")
	}
	if c.RequestDeadline <= 0 {
		add("requestDeadline must be positive")
	}
	for _, s := range c.FallbackOn {
		if s < 100 || s > 599 {
			add("fallbackOn: %d is not an HTTP status", s)
		}
	}
	if len(c.Local.URLs) == 0 {
		add("local.urls must list at least one rreading-glasses instance (env RRGP_LOCAL__URLS)")
	}
	for _, u := range c.Local.URLs {
		if err := checkURL(u); err != nil {
			add("local.urls: %v", err)
		}
	}
	if c.Local.Timeout <= 0 {
		add("local.timeout must be positive")
	}
	if c.Local.Cooldown.Failures < 0 {
		add("local.cooldown.failures must not be negative")
	}
	if c.Local.Cooldown.Failures > 0 && c.Local.Cooldown.Duration <= 0 {
		add("local.cooldown.duration must be positive")
	}
	if c.Public.Enabled {
		if err := checkURL(c.Public.URL); err != nil {
			add("public.url: %v", err)
		}
		if c.Public.Timeout <= 0 {
			add("public.timeout must be positive")
		}
		if c.Public.MaxConcurrent <= 0 {
			add("public.maxConcurrent must be positive")
		}
	}

	switch c.Cache.Type {
	case CacheNone:
	case CacheMemory:
		if c.Cache.Memory.MaxBytes <= 0 {
			add("cache.memory.maxBytes must be positive")
		}
	case CacheSQLite:
		if c.Cache.SQLite.Path == "" {
			add("cache.sqlite.path must not be empty")
		}
		if c.Cache.SQLite.CleanupInterval <= 0 {
			add("cache.sqlite.cleanupInterval must be positive")
		}
	case CacheRedis:
		if c.Cache.Redis.Addr == "" {
			add("cache.redis.addr must not be empty")
		}
	default:
		add("cache.type %q is not one of none, memory, sqlite, redis", c.Cache.Type)
	}
	if c.Cache.Type != CacheNone {
		if c.Cache.MaxTTL <= 0 {
			add("cache.maxTTL must be positive")
		}
		if c.Cache.MaxEntryBytes <= 0 {
			add("cache.maxEntryBytes must be positive")
		}
	}

	switch strings.ToLower(c.Log.Level) {
	case "debug", "info", "warn", "error":
	default:
		add("log.level %q is not one of debug, info, warn, error", c.Log.Level)
	}
	switch strings.ToLower(c.Log.Format) {
	case "json", "text":
	default:
		add("log.format %q is not one of json, text", c.Log.Format)
	}
	return errors.Join(errs...)
}

// Warnings returns non-fatal problems worth logging at start-up.
func (c *Config) Warnings() []string {
	var w []string
	budget := time.Duration(len(c.Local.URLs)) * c.Local.Timeout
	if c.Public.Enabled {
		budget += c.Public.Timeout
	}
	if budget > c.RequestDeadline {
		w = append(w, fmt.Sprintf(
			"local.timeout x %d instance(s) + public.timeout = %s exceeds requestDeadline %s; later attempts may get no time",
			len(c.Local.URLs), budget, c.RequestDeadline))
	}
	if len(c.unknownEnv) > 0 {
		w = append(w, fmt.Sprintf("ignoring unknown environment variable(s) %s (use \"__\" between levels, e.g. RRGP_CACHE__TYPE)",
			strings.Join(c.unknownEnv, ", ")))
	}
	if !c.Public.Enabled && c.Cache.Type != CacheNone {
		w = append(w, "cache is enabled but public fallback is disabled; nothing will be cached")
	}
	return w
}

// Redacted returns a copy safe to log.
func (c *Config) Redacted() *Config {
	cp := *c
	cp.FallbackOn = append([]int(nil), c.FallbackOn...)
	cp.Local.URLs = append([]string(nil), c.Local.URLs...)
	if cp.Cache.Redis.Password != "" {
		cp.Cache.Redis.Password = "REDACTED"
	}
	for i, u := range cp.Local.URLs {
		cp.Local.URLs[i] = redactURL(u)
	}
	return &cp
}

func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return raw
	}
	return u.Redacted()
}

func checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q: %w", raw, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%q: scheme must be http or https", raw)
	}
	if u.Host == "" {
		return fmt.Errorf("%q: missing host", raw)
	}
	return nil
}
