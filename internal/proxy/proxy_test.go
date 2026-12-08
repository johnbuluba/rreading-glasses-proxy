package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/johnbuluba/rreading-glasses-proxy/internal/cache"
	"github.com/johnbuluba/rreading-glasses-proxy/internal/config"
)

// fake is a scripted upstream that records what it received.
type fake struct {
	*httptest.Server
	hits    atomic.Int32
	mu      sync.Mutex
	headers []http.Header
	methods []string
}

func newFake(t *testing.T, h http.HandlerFunc) *fake {
	t.Helper()
	f := &fake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.mu.Lock()
		f.headers = append(f.headers, r.Header.Clone())
		f.methods = append(f.methods, r.Method)
		f.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fake) lastHeader() http.Header {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.headers[len(f.headers)-1]
}

func status(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = io.WriteString(w, body)
	}
}

func gz(s string) []byte {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, _ = zw.Write([]byte(s))
	_ = zw.Close()
	return b.Bytes()
}

// publicJSON mimics the public instance: gzip body, s-maxage, CDN no-store.
func publicJSON(body string, maxAge int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "public, s-maxage="+strconv.Itoa(maxAge)+", no-store")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gz(body))
			return
		}
		_, _ = io.WriteString(w, body)
	}
}

type setup struct {
	cfg   *config.Config
	store cache.Store
	reg   *prometheus.Registry
	p     *Proxy
	logs  *bytes.Buffer
}

func newProxy(t *testing.T, locals []string, public string, mutate ...func(*config.Config)) *setup {
	t.Helper()
	cfg := config.Default()
	cfg.Local.URLs = locals
	cfg.Local.Timeout = 300 * time.Millisecond
	cfg.Public.Timeout = 300 * time.Millisecond
	cfg.RequestDeadline = 2 * time.Second
	if public == "" {
		cfg.Public.Enabled = false
	} else {
		cfg.Public.URL = public
	}
	for _, m := range mutate {
		m(cfg)
	}
	s := &setup{cfg: cfg, reg: prometheus.NewRegistry(), logs: &bytes.Buffer{}}
	s.store = cache.Noop{}
	if cfg.Cache.Type == config.CacheMemory {
		mem, err := cache.NewMemory(16 << 20)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = mem.Close() })
		s.store = mem
	}
	log := slog.New(slog.NewJSONHandler(&syncWriter{w: s.logs}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	p, err := New(cfg, s.store, s.reg, log)
	if err != nil {
		t.Fatal(err)
	}
	s.p = p
	return s
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(b)
}

func withMemoryCache(c *config.Config) { c.Cache.Type = config.CacheMemory }

func (s *setup) do(method, target string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	s.p.ServeHTTP(rec, req)
	return rec
}

func expect(t *testing.T, rec *httptest.ResponseRecorder, code int, source, body string) {
	t.Helper()
	if rec.Code != code || rec.Header().Get(HeaderSource) != source || (body != "" && rec.Body.String() != body) {
		t.Fatalf("got %d %q %q, want %d %q %q", rec.Code, rec.Header().Get(HeaderSource), rec.Body.String(), code, source, body)
	}
}

func TestLocalOK(t *testing.T) {
	local := newFake(t, status(200, `{"author":1}`))
	pub := newFake(t, status(200, "public"))
	s := newProxy(t, []string{local.URL}, pub.URL)
	expect(t, s.do("GET", "/author/67839"), 200, SourceLocal, `{"author":1}`)
	if pub.hits.Load() != 0 {
		t.Fatal("public hit although local answered")
	}
}

func TestLocalClientErrorsPassThrough(t *testing.T) {
	for _, code := range []int{404, 400} {
		local := newFake(t, status(code, "nope"))
		pub := newFake(t, status(200, "public"))
		s := newProxy(t, []string{local.URL}, pub.URL)
		expect(t, s.do("GET", "/author/999999999"), code, SourceLocal, "nope")
		if pub.hits.Load() != 0 {
			t.Fatalf("%d: public hit", code)
		}
	}
}

func TestFallbackStatuses(t *testing.T) {
	for _, code := range []int{429, 500, 502, 503, 504} {
		local := newFake(t, status(code, "broken"))
		pub := newFake(t, publicJSON(`{"from":"public"}`, 60))
		s := newProxy(t, []string{local.URL}, pub.URL)
		expect(t, s.do("GET", "/search/1"), 200, SourcePublic, `{"from":"public"}`)
	}
}

func TestLocalTimeoutFallsBack(t *testing.T) {
	local := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	pub := newFake(t, publicJSON(`{"p":1}`, 60))
	s := newProxy(t, []string{local.URL}, pub.URL)
	start := time.Now()
	expect(t, s.do("GET", "/search?q=x"), 200, SourcePublic, `{"p":1}`)
	if d := time.Since(start); d < 250*time.Millisecond || d > 1500*time.Millisecond {
		t.Fatalf("fallback after %s, want ~local.timeout", d)
	}
}

func TestOverallDeadline(t *testing.T) {
	slow := func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}
	local, pub := newFake(t, slow), newFake(t, slow)
	s := newProxy(t, []string{local.URL}, pub.URL, func(c *config.Config) {
		c.RequestDeadline = 500 * time.Millisecond
		c.Local.Timeout = 400 * time.Millisecond
		c.Public.Timeout = 400 * time.Millisecond
	})
	start := time.Now()
	expect(t, s.do("GET", "/search/1"), 504, SourceNone, "")
	if d := time.Since(start); d > 900*time.Millisecond {
		t.Fatalf("took %s, deadline is 500ms", d)
	}
}

func TestLocalsTriedInOrder(t *testing.T) {
	first := newFake(t, status(500, "first down"))
	second := newFake(t, status(200, "second"))
	s := newProxy(t, []string{first.URL, second.URL}, "")
	expect(t, s.do("GET", "/search/w1"), 200, SourceLocal, "second")
	if first.hits.Load() != 1 {
		t.Fatal("first not tried")
	}
}

func TestCooldownSkipsFailingLocal(t *testing.T) {
	local := newFake(t, status(500, "down"))
	pub := newFake(t, publicJSON(`{}`, 60))
	s := newProxy(t, []string{local.URL}, pub.URL, func(c *config.Config) {
		c.Local.Cooldown.Duration = 200 * time.Millisecond
	})
	for range 3 {
		expect(t, s.do("GET", "/search/1"), 200, SourcePublic, "")
	}
	if got := testutil.ToFloat64(s.p.m.cooldown.WithLabelValues(s.p.locals[0].label)); got != 1 {
		t.Fatalf("cooldown gauge = %v", got)
	}
	expect(t, s.do("GET", "/search/1"), 200, SourcePublic, "")
	if local.hits.Load() != 3 {
		t.Fatalf("local hit during cooldown: %d", local.hits.Load())
	}
	time.Sleep(250 * time.Millisecond)
	expect(t, s.do("GET", "/search/1"), 200, SourcePublic, "") // probe
	if local.hits.Load() != 4 {
		t.Fatal("no probe after cooldown")
	}
}

func TestAllLocalsInCooldownGoStraightToPublic(t *testing.T) {
	slow := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	pub := newFake(t, publicJSON(`{}`, 60))
	s := newProxy(t, []string{slow.URL}, pub.URL)
	for range 3 {
		s.do("GET", "/search/1")
	}
	start := time.Now()
	expect(t, s.do("GET", "/search/1"), 200, SourcePublic, "")
	if d := time.Since(start); d > 150*time.Millisecond {
		t.Fatalf("waited %s although local is in cooldown", d)
	}
}

func TestCooldownRecovers(t *testing.T) {
	var down atomic.Bool
	down.Store(true)
	local := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			w.WriteHeader(500)
			return
		}
		_, _ = io.WriteString(w, "back")
	})
	pub := newFake(t, publicJSON(`{}`, 60))
	s := newProxy(t, []string{local.URL}, pub.URL, func(c *config.Config) { c.Local.Cooldown.Duration = 100 * time.Millisecond })
	for range 3 {
		s.do("GET", "/a")
	}
	down.Store(false)
	time.Sleep(150 * time.Millisecond)
	expect(t, s.do("GET", "/a"), 200, SourceLocal, "back")
	expect(t, s.do("GET", "/a"), 200, SourceLocal, "back")
	if testutil.ToFloat64(s.p.m.cooldown.WithLabelValues(s.p.locals[0].label)) != 0 {
		t.Fatal("cooldown gauge not reset")
	}
}

func TestPublicAnswerCachedAndServedFromCache(t *testing.T) {
	local := newFake(t, status(500, "down"))
	var pubDown atomic.Bool
	pub := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if pubDown.Load() {
			w.WriteHeader(524)
			return
		}
		publicJSON(`{"cached":true}`, 600)(w, r)
	})
	s := newProxy(t, []string{local.URL}, pub.URL, withMemoryCache, func(c *config.Config) { c.Local.Cooldown.Failures = 0 })
	expect(t, s.do("GET", "/search/1?b=2&a=1", "Accept-Encoding", "gzip"), 200, SourcePublic, "")
	pubDown.Store(true)
	rec := s.do("GET", "/search/1?a=1&b=2", "Accept-Encoding", "gzip")
	expect(t, rec, 200, SourceCache, "")
	if rec.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(rec.Body.Bytes(), gz(`{"cached":true}`)) {
		t.Fatalf("cached body/encoding wrong: %q", rec.Header())
	}
	// Local still wins when it is back.
	if pub.hits.Load() != 1 {
		t.Fatalf("public hits = %d", pub.hits.Load())
	}
	if !strings.Contains(s.logs.String(), `"cache":"stored"`) || !strings.Contains(s.logs.String(), `"cache":"hit"`) {
		t.Fatalf("access log lacks cache field: %s", s.logs.String())
	}
}

func TestLocalAlwaysPreferredOverCache(t *testing.T) {
	var localDown atomic.Bool
	localDown.Store(true)
	local := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		if localDown.Load() {
			w.WriteHeader(500)
			return
		}
		_, _ = io.WriteString(w, "fresh local")
	})
	pub := newFake(t, publicJSON(`{}`, 600))
	s := newProxy(t, []string{local.URL}, pub.URL, withMemoryCache, func(c *config.Config) { c.Local.Cooldown.Failures = 0 })
	s.do("GET", "/search/w1")
	localDown.Store(false)
	expect(t, s.do("GET", "/search/w1"), 200, SourceLocal, "fresh local")
}

func TestCacheTTL(t *testing.T) {
	h := http.Header{"Cache-Control": {"public, s-maxage=600, no-store"}}
	if got := cacheTTL(h, time.Hour); got != 10*time.Minute {
		t.Fatal(got)
	}
	h = http.Header{"Cache-Control": {"public, s-maxage=693165"}}
	if got := cacheTTL(h, 6*time.Hour); got != 6*time.Hour {
		t.Fatal(got)
	}
	if got := cacheTTL(http.Header{}, 6*time.Hour); got != 6*time.Hour {
		t.Fatal(got)
	}
}

func TestPublic404PassedThroughNotCached(t *testing.T) {
	local := newFake(t, status(500, "down"))
	pub := newFake(t, status(404, "not found"))
	s := newProxy(t, []string{local.URL}, pub.URL, withMemoryCache, func(c *config.Config) { c.Local.Cooldown.Failures = 0 })
	expect(t, s.do("GET", "/search/5"), 404, SourcePublic, "not found")
	expect(t, s.do("GET", "/search/5"), 404, SourcePublic, "not found")
	if pub.hits.Load() != 2 {
		t.Fatal("404 was cached")
	}
}

func TestAllFailedReturnsLocalError(t *testing.T) {
	local := newFake(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(429)
		_, _ = io.WriteString(w, "local says slow down")
	})
	pub := newFake(t, status(524, "cloudflare timeout"))
	s := newProxy(t, []string{local.URL}, pub.URL)
	rec := s.do("GET", "/search?q=x")
	expect(t, rec, 429, SourceNone, "local says slow down")
	if rec.Header().Get("Retry-After") != "30" {
		t.Fatal("Retry-After lost")
	}
}

func TestAllFailedReturnsPublicErrorWhenLocalTimedOut(t *testing.T) {
	local := newFake(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	pub := newFake(t, status(502, "bad gateway upstream"))
	s := newProxy(t, []string{local.URL}, pub.URL)
	expect(t, s.do("GET", "/x"), 502, SourceNone, "bad gateway upstream")
}

func TestWritesGoToLocalOnly(t *testing.T) {
	for _, method := range []string{"POST", "DELETE"} {
		var gotBody string
		local := newFake(t, func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			if r.Method == "POST" {
				http.Redirect(w, r, "/book/bulk?id=1&id=2", http.StatusSeeOther)
				return
			}
			w.WriteHeader(500)
		})
		pub := newFake(t, status(200, "public"))
		s := newProxy(t, []string{local.URL}, pub.URL)
		req := httptest.NewRequest(method, "/book/bulk", strings.NewReader("[1,2]"))
		rec := httptest.NewRecorder()
		s.p.ServeHTTP(rec, req)
		if pub.hits.Load() != 0 {
			t.Fatalf("%s reached public", method)
		}
		if method == "POST" && (rec.Code != 303 || rec.Header().Get("Location") != "/book/bulk?id=1&id=2" || gotBody != "[1,2]") {
			t.Fatalf("POST: %d %q body %q", rec.Code, rec.Header().Get("Location"), gotBody)
		}
		if method == "DELETE" && rec.Code != 500 {
			t.Fatalf("DELETE: %d", rec.Code)
		}
	}
}

func TestRedirectsAndLocationRewrite(t *testing.T) {
	local := newFake(t, status(503, ""))
	var pubURL string
	pub := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", pubURL+"/work/42?x=1")
		w.WriteHeader(http.StatusSeeOther)
	})
	pubURL = pub.URL
	s := newProxy(t, []string{local.URL}, pub.URL, withMemoryCache)
	rec := s.do("GET", "/book/isbn/9780008297145")
	if rec.Code != 303 || rec.Header().Get("Location") != "/work/42?x=1" || rec.Header().Get(HeaderSource) != SourcePublic {
		t.Fatalf("got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	pub.Close()
	rec = s.do("GET", "/book/isbn/9780008297145")
	if rec.Code != 303 || rec.Header().Get("Location") != "/work/42?x=1" || rec.Header().Get(HeaderSource) != SourceCache {
		t.Fatalf("cached redirect: %d %q %q", rec.Code, rec.Header().Get("Location"), rec.Header().Get(HeaderSource))
	}

	// Relative local redirects pass through unchanged.
	local2 := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/search/1?edition=2", http.StatusSeeOther)
	})
	s2 := newProxy(t, []string{local2.URL}, "")
	rec = s2.do("GET", "/book/2")
	if rec.Code != 303 || rec.Header().Get("Location") != "/search/1?edition=2" {
		t.Fatalf("local redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
}

func TestHead(t *testing.T) {
	local := newFake(t, status(200, "body"))
	s := newProxy(t, []string{local.URL}, "")
	rec := s.do("HEAD", "/search/1")
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get(HeaderSource) != SourceLocal {
		t.Fatalf("%d %q", rec.Code, rec.Body.String())
	}

	down := newFake(t, status(500, ""))
	pub := newFake(t, publicJSON(`{}`, 60))
	s = newProxy(t, []string{down.URL}, pub.URL, withMemoryCache)
	rec = s.do("HEAD", "/search/1")
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get(HeaderSource) != SourcePublic {
		t.Fatalf("public HEAD: %d %q", rec.Code, rec.Header())
	}
	if pub.methods[0] != "HEAD" {
		t.Fatalf("public got %s", pub.methods[0])
	}
	// HEAD answers are not cached.
	pub.Close()
	expect(t, s.do("GET", "/search/1"), 500, SourceNone, "")
}

func TestHeadServedFromGetCacheEntry(t *testing.T) {
	down := newFake(t, status(500, ""))
	pub := newFake(t, publicJSON(`{"a":1}`, 60))
	s := newProxy(t, []string{down.URL}, pub.URL, withMemoryCache, func(c *config.Config) { c.Local.Cooldown.Failures = 0 })
	s.do("GET", "/search/1")
	pub.Close()
	rec := s.do("HEAD", "/search/1")
	if rec.Code != 200 || rec.Body.Len() != 0 || rec.Header().Get(HeaderSource) != SourceCache {
		t.Fatalf("%d %q", rec.Code, rec.Header())
	}
}

func TestGzipDecompressedForPlainClients(t *testing.T) {
	down := newFake(t, status(500, ""))
	pub := newFake(t, publicJSON(`{"plain":true}`, 60))
	s := newProxy(t, []string{down.URL}, pub.URL, withMemoryCache, func(c *config.Config) { c.Local.Cooldown.Failures = 0 })

	rec := s.do("GET", "/search/1") // no Accept-Encoding
	expect(t, rec, 200, SourcePublic, `{"plain":true}`)
	if rec.Header().Get("Content-Encoding") != "" || rec.Header().Get("Content-Length") != "14" {
		t.Fatalf("headers %q", rec.Header())
	}
	rec = s.do("GET", "/search/1", "Accept-Encoding", "identity")
	expect(t, rec, 200, SourceCache, `{"plain":true}`)
	if rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("encoding not removed")
	}
	rec = s.do("GET", "/search/1", "Accept-Encoding", "gzip, deflate")
	if rec.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(rec.Body.Bytes(), gz(`{"plain":true}`)) {
		t.Fatal("gzip client got wrong body")
	}

	// Without a cache the live public response is decompressed while streaming.
	s2 := newProxy(t, []string{down.URL}, pub.URL)
	rec = s2.do("GET", "/search/1")
	expect(t, rec, 200, SourcePublic, `{"plain":true}`)
}

func TestAcceptsGzip(t *testing.T) {
	cases := map[string]bool{
		"gzip": true, "gzip, deflate, br": true, "br;q=1.0, gzip;q=0.8": true, "*": true,
		"": false, "identity": false, "gzip;q=0": false, "deflate": false, "gzip; q=0.000": false,
	}
	for v, want := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		if v != "" {
			r.Header.Set("Accept-Encoding", v)
		}
		if got := acceptsGzip(r); got != want {
			t.Errorf("%q: %v", v, got)
		}
	}
}

func TestPublicGetsNoClientDetails(t *testing.T) {
	down := newFake(t, status(500, ""))
	pub := newFake(t, publicJSON(`{}`, 60))
	s := newProxy(t, []string{down.URL}, pub.URL)
	s.do("GET", "/search/1", "X-Forwarded-For", "10.1.2.3", "Cookie", "a=b", "User-Agent", "Bookshelf/1.0", "X-Api-Key", "k")
	h := pub.lastHeader()
	for _, k := range []string{"X-Forwarded-For", "Cookie", "X-Api-Key", "X-Request-Id", "X-Forwarded-Proto"} {
		if h.Get(k) != "" {
			t.Errorf("%s sent to public: %q", k, h.Get(k))
		}
	}
	if !strings.HasPrefix(h.Get("User-Agent"), "rreading-glasses-proxy/") || h.Get("Accept-Encoding") != "gzip" {
		t.Errorf("headers %q", h)
	}
	lh := down.lastHeader()
	if lh.Get("X-Forwarded-For") != "10.1.2.3, 192.0.2.1" || lh.Get("User-Agent") != "Bookshelf/1.0" || lh.Get("X-Request-Id") == "" {
		t.Errorf("local headers %q", lh)
	}
}

func TestPublicConcurrencyLimit(t *testing.T) {
	down := newFake(t, status(500, ""))
	var cur, peak atomic.Int32
	pub := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
		cur.Add(-1)
		_, _ = io.WriteString(w, "ok")
	})
	s := newProxy(t, []string{down.URL}, pub.URL, func(c *config.Config) {
		c.Public.MaxConcurrent = 2
		c.Local.Cooldown.Failures = 0
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { s.do("GET", "/search/1") })
	}
	wg.Wait()
	if peak.Load() > 2 {
		t.Fatalf("peak concurrency %d > 2", peak.Load())
	}
}

func TestClientCancelDoesNotFallBack(t *testing.T) {
	local := newFake(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	pub := newFake(t, publicJSON(`{}`, 60))
	s := newProxy(t, []string{local.URL}, pub.URL, func(c *config.Config) { c.Local.Timeout = time.Second })
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("GET", "/search/1", nil).WithContext(ctx)
	time.AfterFunc(100*time.Millisecond, cancel)
	s.p.ServeHTTP(httptest.NewRecorder(), req)
	if pub.hits.Load() != 0 {
		t.Fatal("public hit after client cancelled")
	}
	if !s.p.locals[0].cooldown.allow() {
		t.Fatal("client cancel counted as upstream failure")
	}
}

func TestSlowBodyNotCutByAttemptTimeout(t *testing.T) {
	local := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		for range 5 {
			time.Sleep(100 * time.Millisecond) // total 500ms > local.timeout (300ms)
			_, _ = io.WriteString(w, "chunk")
			w.(http.Flusher).Flush()
		}
	})
	s := newProxy(t, []string{local.URL}, "")
	expect(t, s.do("GET", "/search/1"), 200, SourceLocal, strings.Repeat("chunk", 5))
}

func TestLargePublicAnswerStreamedNotCached(t *testing.T) {
	down := newFake(t, status(500, ""))
	big := strings.Repeat("x", 4096)
	pub := newFake(t, status(200, big))
	s := newProxy(t, []string{down.URL}, pub.URL, withMemoryCache, func(c *config.Config) {
		c.Cache.MaxEntryBytes = 1024
		c.Local.Cooldown.Failures = 0
	})
	expect(t, s.do("GET", "/search/1"), 200, SourcePublic, big)
	pub.Close()
	expect(t, s.do("GET", "/search/1"), 500, SourceNone, "")
}

func TestPublicDisabled(t *testing.T) {
	down := newFake(t, status(503, "down"))
	s := newProxy(t, []string{down.URL}, "")
	expect(t, s.do("GET", "/search/1"), 503, SourceNone, "down")
}

func TestMetricsAndAccessLog(t *testing.T) {
	local := newFake(t, status(500, ""))
	pub := newFake(t, publicJSON(`{}`, 60))
	s := newProxy(t, []string{local.URL}, pub.URL)
	s.do("GET", "/search/1?x=1", "X-Request-Id", "req-123")
	if got := testutil.ToFloat64(s.p.m.requests.WithLabelValues("GET", SourcePublic, "200")); got != 1 {
		t.Fatalf("requests metric = %v", got)
	}
	if got := testutil.ToFloat64(s.p.m.attempts.WithLabelValues(s.p.locals[0].label, "fallback_status")); got != 1 {
		t.Fatalf("attempts metric = %v", got)
	}
	logs := s.logs.String()
	for _, want := range []string{`"msg":"request"`, `"path":"/search/1"`, `"query":"x=1"`, `"source":"public"`,
		`"requestId":"req-123"`, `"outcome":"fallback_status"`, `"cache":"off"`, `"status":200`} {
		if !strings.Contains(logs, want) {
			t.Errorf("log lacks %s: %s", want, logs)
		}
	}
	if local.lastHeader().Get("X-Request-Id") != "req-123" {
		t.Error("request id not forwarded to local")
	}
}

func TestBasePathInUpstreamURL(t *testing.T) {
	var gotPath string
	local := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.RequestURI()
		_, _ = io.WriteString(w, "ok")
	})
	s := newProxy(t, []string{local.URL + "/rg/"}, "")
	expect(t, s.do("GET", "/search/1?a=b"), 200, SourceLocal, "ok")
	if gotPath != "/rg/search/1?a=b" {
		t.Fatalf("path %q", gotPath)
	}
}

// publicAuthor mimics the public instance answering an author request with
// the given ForeignId (gzip, like the real instance).
func publicAuthor(foreignID int) http.HandlerFunc {
	return publicJSON(`{"ForeignId":`+strconv.Itoa(foreignID)+`,"Name":"x","Works":[]}`, 600)
}

func TestPublicAnswerWithDifferentIDIsRejected(t *testing.T) {
	local := newFake(t, status(500, "local over quota"))
	pub := newFake(t, publicAuthor(344588)) // merged/canonical author
	s := newProxy(t, []string{local.URL}, pub.URL, withMemoryCache, withAuthorRefresh, func(c *config.Config) { c.Local.Cooldown.Failures = 0 })

	expect(t, s.do("GET", "/author/62001", "Accept-Encoding", "gzip"), 500, SourceNone, "local over quota")
	expect(t, s.do("GET", "/author/62001"), 500, SourceNone, "local over quota")
	if pub.hits.Load() != 2 {
		t.Fatalf("mismatched answer was cached: public hits = %d", pub.hits.Load())
	}
	if got := testutil.ToFloat64(s.p.m.attempts.WithLabelValues(s.p.public.label, "id_mismatch")); got != 2 {
		t.Fatalf("id_mismatch metric = %v", got)
	}
	if !strings.Contains(s.logs.String(), `"outcome":"id_mismatch"`) || !strings.Contains(s.logs.String(), `"want":"62001"`) {
		t.Fatalf("log lacks mismatch details: %s", s.logs.String())
	}
}

func TestPublicAnswerWithSameIDIsUsed(t *testing.T) {
	local := newFake(t, status(500, ""))
	pub := newFake(t, publicAuthor(67839))
	s := newProxy(t, []string{local.URL}, pub.URL, withMemoryCache, withAuthorRefresh, func(c *config.Config) { c.Local.Cooldown.Failures = 0 })
	rec := s.do("GET", "/author/67839")
	expect(t, rec, 200, SourcePublic, `{"ForeignId":67839,"Name":"x","Works":[]}`)
	pub.Close()
	expect(t, s.do("GET", "/author/67839?edition=5"), 500, SourceNone, "") // different key, not cached
	expect(t, s.do("GET", "/author/67839"), 200, SourceCache, `{"ForeignId":67839,"Name":"x","Works":[]}`)
}

func TestIdentityCheckedForWorksAndSeriesToo(t *testing.T) {
	for _, path := range []string{"/work/10", "/series/10"} {
		local := newFake(t, status(503, "down"))
		pub := newFake(t, publicJSON(`{"ForeignId":11}`, 60))
		s := newProxy(t, []string{local.URL}, pub.URL)
		expect(t, s.do("GET", path), 503, SourceNone, "down")
	}
}

func TestIdentityCheckEdgeCases(t *testing.T) {
	local := newFake(t, status(500, "down"))
	for name, h := range map[string]http.HandlerFunc{
		"no ForeignId": publicJSON(`{"Name":"x"}`, 60),
		"not JSON":     status(200, "<html>"),
		"broken gzip": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = io.WriteString(w, "nope")
		},
		"string id": publicJSON(`{"ForeignId":"12"}`, 60),
	} {
		pub := newFake(t, h)
		s := newProxy(t, []string{local.URL}, pub.URL, withAuthorRefresh)
		if rec := s.do("GET", "/author/7"); rec.Code != 500 || rec.Header().Get(HeaderSource) != SourceNone {
			t.Errorf("%s: got %d %q", name, rec.Code, rec.Header().Get(HeaderSource))
		}
	}
	// HEAD on an identity path cannot be verified, so it is not answered from public.
	pub := newFake(t, publicAuthor(7))
	s := newProxy(t, []string{local.URL}, pub.URL, withAuthorRefresh)
	if rec := s.do("HEAD", "/author/7"); rec.Code != 500 {
		t.Errorf("HEAD: got %d", rec.Code)
	}
	// Redirects (e.g. /book/isbn lookups) are not identity paths; the target is checked on the next hop.
	if _, ok := identityID("/book/isbn/9780008297145"); ok {
		t.Error("book lookups must not be identity-checked")
	}
	if id, ok := identityID("/author/007"); !ok || id != "7" {
		t.Errorf("leading zeros: %q %v", id, ok)
	}
}

func withAuthorRefresh(c *config.Config) { c.Public.AuthorRefresh = true }

func TestAuthorRefreshNotAnsweredFromPublicByDefault(t *testing.T) {
	local := newFake(t, status(500, "local over quota"))
	pub := newFake(t, publicAuthor(67839))
	s := newProxy(t, []string{local.URL}, pub.URL, withMemoryCache, func(c *config.Config) { c.Local.Cooldown.Failures = 0 })

	start := time.Now()
	expect(t, s.do("GET", "/author/67839"), 500, SourceNone, "local over quota")
	if pub.hits.Load() != 0 {
		t.Fatalf("author refresh reached the public instance")
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("author refresh waited for the public instance")
	}
	if got := testutil.ToFloat64(s.p.m.attempts.WithLabelValues(s.p.public.label, "skipped_author_refresh")); got != 1 {
		t.Fatalf("skipped_author_refresh metric = %v", got)
	}

	// Book lookups (the /book/{id} redirect target) still fall back, ID-checked.
	expect(t, s.do("GET", "/author/67839?edition=5"), 200, SourcePublic, "")
	if pub.hits.Load() != 1 {
		t.Fatalf("book lookup did not fall back: hits = %d", pub.hits.Load())
	}
}

func TestAuthorRefreshNotServedFromCacheByDefault(t *testing.T) {
	local := newFake(t, status(500, "down"))
	pub := newFake(t, publicAuthor(1))
	allowed := newProxy(t, []string{local.URL}, pub.URL, withMemoryCache, withAuthorRefresh)
	disallowed := newProxy(t, []string{local.URL}, pub.URL)
	disallowed.p.store, disallowed.p.caching = allowed.p.store, true // share one cache

	expect(t, allowed.do("GET", "/author/1"), 200, SourcePublic, "")
	expect(t, disallowed.do("GET", "/author/1"), 500, SourceNone, "down")
}

func TestAuthorRefreshWithoutAnyLocalAnswer(t *testing.T) {
	local := newFake(t, func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	pub := newFake(t, publicAuthor(1))
	s := newProxy(t, []string{local.URL}, pub.URL)
	expect(t, s.do("GET", "/author/1"), 504, SourceNone, "")
	if pub.hits.Load() != 0 {
		t.Fatal("public hit")
	}
}

func TestIsAuthorRefresh(t *testing.T) {
	for target, want := range map[string]bool{
		"/author/1": true, "/author/123?x=1": true, "/author/1?edition=2": false,
		"/author/changed": false, "/work/1": false, "/author/1/x": false,
	} {
		if got := isAuthorRefresh(httptest.NewRequest("GET", target, nil)); got != want {
			t.Errorf("%s: %v", target, got)
		}
	}
}
