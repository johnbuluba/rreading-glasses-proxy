package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaults(t *testing.T) {
	cfg, err := Load("", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Default()
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("defaults differ:\n got %+v\nwant %+v", cfg, want)
	}
	if cfg.Listen != ":8788" || cfg.AdminListen != ":9090" {
		t.Errorf("listen = %q, admin = %q", cfg.Listen, cfg.AdminListen)
	}
	if cfg.RequestDeadline != 60*time.Second || cfg.Local.Timeout != 25*time.Second ||
		cfg.Public.Timeout != 30*time.Second || cfg.Cache.MaxTTL != 6*time.Hour {
		t.Errorf("durations wrong: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.FallbackOn, []int{429, 500, 502, 503, 504}) {
		t.Errorf("fallbackOn = %v", cfg.FallbackOn)
	}
	if cfg.Cache.MaxEntryBytes != 8<<20 || cfg.Cache.Memory.MaxBytes != 128<<20 {
		t.Errorf("sizes wrong: %v %v", cfg.Cache.MaxEntryBytes, cfg.Cache.Memory.MaxBytes)
	}
	if cfg.Public.URL != "https://hardcover.bookinfo.pro" || cfg.Public.MaxConcurrent != 4 || !cfg.Public.Enabled || cfg.Public.AuthorRefresh {
		t.Errorf("public wrong: %+v", cfg.Public)
	}
	if cfg.Cache.Type != CacheNone || cfg.Cache.Redis.KeyPrefix != "rrgp:" || cfg.Cache.SQLite.Path != "/data/cache.db" {
		t.Errorf("cache wrong: %+v", cfg.Cache)
	}
	if cfg.Local.Cooldown.Failures != 3 || cfg.Local.Cooldown.Duration != time.Minute {
		t.Errorf("cooldown wrong: %+v", cfg.Local.Cooldown)
	}
}

func TestFileOverridesDefaults(t *testing.T) {
	p := writeFile(t, `
local:
  urls: ["http://a:8788"]
  timeout: 10s
cache:
  type: sqlite
  maxTTL: 2h
  maxEntryBytes: 1MiB
  sqlite:
    path: /tmp/x.db
fallbackOn: [500, 503]
`)
	cfg, err := Load(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cfg.Local.URLs, []string{"http://a:8788"}) || cfg.Local.Timeout != 10*time.Second {
		t.Errorf("local = %+v", cfg.Local)
	}
	if cfg.Cache.Type != CacheSQLite || cfg.Cache.MaxTTL != 2*time.Hour || cfg.Cache.MaxEntryBytes != 1<<20 || cfg.Cache.SQLite.Path != "/tmp/x.db" {
		t.Errorf("cache = %+v", cfg.Cache)
	}
	if cfg.Cache.SQLite.CleanupInterval != 10*time.Minute {
		t.Errorf("untouched default lost: %v", cfg.Cache.SQLite.CleanupInterval)
	}
	if !reflect.DeepEqual(cfg.FallbackOn, []int{500, 503}) {
		t.Errorf("fallbackOn = %v", cfg.FallbackOn)
	}
	if cfg.Local.Cooldown.Failures != 3 {
		t.Errorf("nested default lost: %+v", cfg.Local.Cooldown)
	}
}

func TestEnvOverridesFile(t *testing.T) {
	p := writeFile(t, `
local:
  urls: ["http://file:8788"]
  timeout: 10s
cache:
  type: memory
  maxTTL: 2h
`)
	env := []string{
		"RRGP_CACHE__TYPE=sqlite",
		"RRGP_LOCAL__TIMEOUT=20s",
		"RRGP_LOCAL__URLS=http://a:1, http://b:2",
		"RRGP_CACHE__MAXENTRYBYTES=1MiB",
		"RRGP_CACHE__MAXTTL=3h",
		"RRGP_FALLBACKON=500,502",
		"RRGP_PUBLIC__ENABLED=false",
		"RRGP_PUBLIC__AUTHORREFRESH=true",
		"RRGP_CACHE__REDIS__PASSWORD=s3cret,with,commas",
		"RRGP_CONFIG=/ignored.yaml",
		"OTHER_VAR=1",
	}
	cfg, err := Load(p, env)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.Type != CacheSQLite || cfg.Local.Timeout != 20*time.Second || cfg.Cache.MaxTTL != 3*time.Hour {
		t.Errorf("env did not override: %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.Local.URLs, []string{"http://a:1", "http://b:2"}) {
		t.Errorf("urls = %q", cfg.Local.URLs)
	}
	if cfg.Cache.MaxEntryBytes != 1<<20 {
		t.Errorf("maxEntryBytes = %v", cfg.Cache.MaxEntryBytes)
	}
	if !reflect.DeepEqual(cfg.FallbackOn, []int{500, 502}) {
		t.Errorf("fallbackOn = %v", cfg.FallbackOn)
	}
	if cfg.Public.Enabled || !cfg.Public.AuthorRefresh {
		t.Error("public.enabled/authorRefresh not overridden")
	}
	if cfg.Cache.Redis.Password != "s3cret,with,commas" {
		t.Errorf("password mangled: %q", cfg.Cache.Redis.Password)
	}
}

func valid() *Config {
	c := Default()
	c.Local.URLs = []string{"http://rreading-glasses:8788"}
	return c
}

func TestValidate(t *testing.T) {
	if err := valid().Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	cases := map[string]func(*Config){
		"local.urls must list":   func(c *Config) { c.Local.URLs = nil },
		"scheme must be http":    func(c *Config) { c.Local.URLs = []string{"ftp://x"} },
		"missing host":           func(c *Config) { c.Local.URLs = []string{"http://"} },
		"is not one of none":     func(c *Config) { c.Cache.Type = "mongo" },
		"local.timeout must be":  func(c *Config) { c.Local.Timeout = 0 },
		"requestDeadline must":   func(c *Config) { c.RequestDeadline = -1 },
		"public.maxConcurrent":   func(c *Config) { c.Public.MaxConcurrent = 0 },
		"is not an HTTP status":  func(c *Config) { c.FallbackOn = []int{42} },
		"cache.redis.addr":       func(c *Config) { c.Cache.Type = CacheRedis; c.Cache.Redis.Addr = "" },
		"log.level":              func(c *Config) { c.Log.Level = "loud" },
		"cache.sqlite.path":      func(c *Config) { c.Cache.Type = CacheSQLite; c.Cache.SQLite.Path = "" },
		"cache.memory.maxBytes":  func(c *Config) { c.Cache.Type = CacheMemory; c.Cache.Memory.MaxBytes = 0 },
		"local.cooldown.duratio": func(c *Config) { c.Local.Cooldown.Duration = 0 },
	}
	for want, mutate := range cases {
		c := valid()
		mutate(c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v", want, err)
		}
	}
}

func TestWarnings(t *testing.T) {
	c := valid()
	if w := c.Warnings(); len(w) != 0 {
		t.Fatalf("unexpected warnings: %v", w)
	}
	c.Local.URLs = []string{"http://a", "http://b"} // 2*25s + 30s > 60s
	if w := c.Warnings(); len(w) != 1 || !strings.Contains(w[0], "exceeds requestDeadline") {
		t.Fatalf("warnings = %v", w)
	}
}

func TestRedacted(t *testing.T) {
	c := valid()
	c.Cache.Redis.Password = "hunter2"
	c.Local.URLs = []string{"http://user:pw@host:1"}
	r := c.Redacted()
	if r.Cache.Redis.Password == "hunter2" || strings.Contains(r.Local.URLs[0], "pw") {
		t.Errorf("not redacted: %+v", r)
	}
	if c.Cache.Redis.Password != "hunter2" || c.Local.URLs[0] != "http://user:pw@host:1" {
		t.Error("original modified")
	}
}

func TestByteSize(t *testing.T) {
	for in, want := range map[string]ByteSize{"8MiB": 8 << 20, "1024": 1024, "2 KiB": 2048, "1GB": 1e9, "10b": 10} {
		var b ByteSize
		if err := b.UnmarshalText([]byte(in)); err != nil || b != want {
			t.Errorf("%q -> %d, %v", in, b, err)
		}
	}
	var b ByteSize
	if err := b.UnmarshalText([]byte("lots")); err == nil {
		t.Error("expected error")
	}
	if ByteSize(128<<20).String() != "128MiB" {
		t.Error(ByteSize(128 << 20).String())
	}
}

func TestUnknownKeysRejected(t *testing.T) {
	cfg, err := Load("", []string{"RRGP_CACHE_TYPE=sqlite", "RRGP_LOCAL__URLS=http://a"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cache.Type != CacheNone || len(cfg.Warnings()) != 1 || !strings.Contains(cfg.Warnings()[0], "RRGP_CACHE_TYPE") {
		t.Fatalf("unknown env var not reported: %v", cfg.Warnings())
	}
	p := writeFile(t, "cache:\n  tpye: memory\n")
	if _, err := Load(p, nil); err == nil || !strings.Contains(err.Error(), "cache.tpye") {
		t.Fatalf("typo in file accepted: %v", err)
	}
	// Known keys at every level, including list and map-free leaves, are accepted.
	if _, err := Load("", []string{"RRGP_CACHE__REDIS__KEYPREFIX=x", "RRGP_LOCAL__COOLDOWN__FAILURES=0", "RRGP_LOG__LEVEL=debug"}); err != nil {
		t.Fatal(err)
	}
}
