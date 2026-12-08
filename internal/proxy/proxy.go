// Package proxy implements the local-first reverse proxy with public
// fallback and caching of fallback answers.
package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/johnbuluba/rreading-glasses-proxy/internal/cache"
	"github.com/johnbuluba/rreading-glasses-proxy/internal/config"
	"github.com/johnbuluba/rreading-glasses-proxy/internal/version"
)

// Sources reported in X-Metadata-Source, logs and metrics.
const (
	SourceLocal  = "local"
	SourceCache  = "cache"
	SourcePublic = "public"
	SourceNone   = "none"

	// HeaderSource names the response header carrying the source.
	HeaderSource = "X-Metadata-Source"
)

// errorBodyLimit caps how much of an upstream error body is kept to relay later.
const errorBodyLimit = 64 << 10

// verifyLimit caps how much of a public answer is read to check its ID.
const verifyLimit = 64 << 20

// identityPath matches resources whose answer must carry the requested ID as
// its top-level ForeignId. Public instances can answer with a merged,
// canonical record under another ID; serving that makes Bookshelf/Readarr
// treat it as a different author or work and relink or orphan books.
var identityPath = regexp.MustCompile(`^/(author|work|series)/([0-9]+)$`)

// cachedHeaders are the response headers stored with cache entries.
var cachedHeaders = []string{"Content-Type", "Content-Encoding", "Location", "Vary"}

// Proxy is the HTTP handler.
type Proxy struct {
	cfg       *config.Config
	locals    []*upstream
	public    *upstream
	publicSem chan struct{}
	userAgent string
	store     cache.Store
	caching   bool
	log       *slog.Logger
	m         *metrics
}

// New builds the proxy handler.
func New(cfg *config.Config, store cache.Store, reg prometheus.Registerer, log *slog.Logger) (*Proxy, error) {
	m, err := newMetrics(reg)
	if err != nil {
		return nil, err
	}
	if store == nil {
		store = cache.Noop{}
	}
	p := &Proxy{
		cfg:       cfg,
		store:     store,
		caching:   cache.Enabled(store) && cfg.Public.Enabled,
		log:       log,
		m:         m,
		userAgent: cfg.Public.UserAgent,
	}
	if p.userAgent == "" {
		p.userAgent = version.UserAgent()
	}

	for _, raw := range cfg.Local.URLs {
		base, err := url.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("local url %q: %w", raw, err)
		}
		u := &upstream{base: base, label: base.Host, timeout: cfg.Local.Timeout, rt: newTransport()}
		u.cooldown = newCooldown(cfg.Local.Cooldown.Failures, cfg.Local.Cooldown.Duration, func(open bool) {
			if open {
				m.cooldown.WithLabelValues(u.label).Set(1)
				log.Warn("local upstream failing, skipping it for a while", "upstream", u.label,
					"failures", cfg.Local.Cooldown.Failures, "cooldown", cfg.Local.Cooldown.Duration.String())
			} else {
				m.cooldown.WithLabelValues(u.label).Set(0)
				log.Info("local upstream recovered", "upstream", u.label)
			}
		})
		m.cooldown.WithLabelValues(u.label).Set(0)
		p.locals = append(p.locals, u)
	}
	if cfg.Public.Enabled {
		base, err := url.Parse(cfg.Public.URL)
		if err != nil {
			return nil, fmt.Errorf("public url %q: %w", cfg.Public.URL, err)
		}
		p.public = &upstream{base: base, label: base.Host, timeout: cfg.Public.Timeout, public: true, rt: newTransport()}
		p.publicSem = make(chan struct{}, cfg.Public.MaxConcurrent)
	}
	return p, nil
}

func newTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.DisableCompression = true // pass bodies through byte for byte
	t.MaxIdleConnsPerHost = 16
	t.ResponseHeaderTimeout = 0 // per-attempt timeouts are handled in attempt()
	return t
}

// requestLog collects what happened to one client request.
type requestLog struct {
	attempts []any
	upstream string
	cache    string
}

func (l *requestLog) add(u *upstream, outcome string, status int, d time.Duration) {
	a := map[string]any{"upstream": u.label, "outcome": outcome, "durationMs": d.Milliseconds()}
	if status != 0 {
		a["status"] = status
	}
	l.attempts = append(l.attempts, a)
}

// ServeHTTP implements http.Handler.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	reqID := r.Header.Get("X-Request-Id")
	if reqID == "" || len(reqID) > 128 {
		reqID = newRequestID()
	}
	rw := &recorder{ResponseWriter: w}
	rl := &requestLog{}
	if !p.caching {
		rl.cache = "off"
	}

	ctx, cancel := context.WithTimeout(r.Context(), p.cfg.RequestDeadline)
	defer cancel()

	var source string
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		source = p.serveRead(ctx, rw, r, reqID, rl)
	} else {
		source = p.serveWrite(ctx, rw, r, reqID, rl)
	}

	status := rw.status
	if status == 0 {
		status = 499 // client went away before we answered
	}
	d := time.Since(start)
	p.m.requests.WithLabelValues(r.Method, source, strconv.Itoa(status)).Inc()
	p.m.duration.WithLabelValues(source).Observe(d.Seconds())

	attrs := []any{
		"method", r.Method, "path", r.URL.Path, "query", r.URL.RawQuery,
		"status", status, "source", source, "upstream", rl.upstream,
		"durationMs", d.Milliseconds(), "bytes", rw.bytes, "requestId", reqID,
		"attempts", rl.attempts,
	}
	if rl.cache != "" {
		attrs = append(attrs, "cache", rl.cache)
	}
	p.log.Info("request", attrs...)
}

// serveRead handles GET and HEAD: local instances in order, then the cache,
// then the public instance.
func (p *Proxy) serveRead(ctx context.Context, w http.ResponseWriter, r *http.Request, reqID string, rl *requestLog) string {
	var localErr *buffered

	for _, u := range p.locals {
		if ctx.Err() != nil {
			break
		}
		if !u.cooldown.allow() {
			p.m.attempts.WithLabelValues(u.label, "skipped_cooldown").Inc()
			rl.add(u, "skipped_cooldown", 0, 0)
			continue
		}
		req, err := localRequest(ctx, r, u, reqID, nil)
		if err != nil {
			u.cooldown.abort()
			p.fail(w, http.StatusBadRequest, "bad request")
			return SourceNone
		}
		t := time.Now()
		resp, done, err := u.attempt(ctx, req)
		if err != nil {
			if r.Context().Err() != nil {
				u.cooldown.abort()
				return SourceNone
			}
			outcome := outcomeOf(err)
			u.cooldown.failure()
			p.m.attempts.WithLabelValues(u.label, outcome).Inc()
			rl.add(u, outcome, 0, time.Since(t))
			p.log.Debug("local attempt failed", "upstream", u.label, "outcome", outcome, "err", err, "requestId", reqID)
			continue
		}
		if p.isFallbackStatus(resp.StatusCode) {
			localErr = bufferResponse(resp)
			done()
			u.cooldown.failure()
			p.m.attempts.WithLabelValues(u.label, "fallback_status").Inc()
			rl.add(u, "fallback_status", resp.StatusCode, time.Since(t))
			continue
		}
		u.cooldown.success()
		p.m.attempts.WithLabelValues(u.label, "ok").Inc()
		rl.add(u, "ok", resp.StatusCode, time.Since(t))
		rl.upstream = u.label
		p.stream(w, r, resp, u, SourceLocal, false)
		done()
		return SourceLocal
	}

	if r.Context().Err() != nil {
		return SourceNone // client gone: do not start a fallback
	}

	if !p.cfg.Public.AuthorRefresh && isAuthorRefresh(r) {
		// Author refreshes are not answered from another instance: its view of
		// an author (merged records, different works) can rewrite the
		// client's library. The client retries on its next refresh.
		if p.public != nil {
			p.m.attempts.WithLabelValues(p.public.label, "skipped_author_refresh").Inc()
			rl.add(p.public, "skipped_author_refresh", 0, 0)
		}
		p.writeFailure(w, r, localErr)
		return SourceNone
	}

	key := cache.Key(r.URL)
	if p.caching && ctx.Err() == nil {
		e, ok, err := p.store.Get(ctx, key)
		switch {
		case err != nil:
			rl.cache = "error"
			p.m.cacheOps.WithLabelValues("get", "error").Inc()
			p.log.Warn("cache read failed", "err", err, "key", key, "requestId", reqID)
		case ok:
			rl.cache = "hit"
			p.m.cacheOps.WithLabelValues("get", "hit").Inc()
			p.writeEntry(w, r, e, SourceCache)
			return SourceCache
		default:
			rl.cache = "miss"
			p.m.cacheOps.WithLabelValues("get", "miss").Inc()
		}
	}

	var publicErr *buffered
	if p.public != nil && ctx.Err() == nil {
		src, perr := p.servePublic(ctx, w, r, key, rl)
		if src != "" {
			return src
		}
		publicErr = perr
	}

	switch {
	case localErr != nil:
		p.writeBuffered(w, localErr, SourceNone)
	case publicErr != nil:
		p.writeBuffered(w, publicErr, SourceNone)
	default:
		p.writeFailure(w, r, nil)
	}
	return SourceNone
}

// writeFailure answers a read nobody could serve: the local error if there is
// one, else 504 (nothing when the client has gone).
func (p *Proxy) writeFailure(w http.ResponseWriter, r *http.Request, localErr *buffered) {
	switch {
	case localErr != nil:
		p.writeBuffered(w, localErr, SourceNone)
	case r.Context().Err() != nil:
	default:
		p.fail(w, http.StatusGatewayTimeout, "no metadata upstream answered in time")
	}
}

// authorRefreshPath matches GET /author/{id}; with ?edition= it is a book
// lookup instead (the target of /book/{id} redirects).
var authorRefreshPath = regexp.MustCompile(`^/author/[0-9]+$`)

// isAuthorRefresh reports whether r is an author refresh rather than a book lookup.
func isAuthorRefresh(r *http.Request) bool {
	return authorRefreshPath.MatchString(r.URL.Path) && !r.URL.Query().Has("edition")
}

// servePublic tries the public instance. It returns the source if it wrote
// the response, otherwise the buffered error answer (if any).
func (p *Proxy) servePublic(ctx context.Context, w http.ResponseWriter, r *http.Request, key string, rl *requestLog) (string, *buffered) {
	u := p.public
	select {
	case p.publicSem <- struct{}{}:
	case <-ctx.Done():
		p.m.attempts.WithLabelValues(u.label, "timeout").Inc()
		rl.add(u, "timeout", 0, 0)
		return "", nil
	}
	p.m.publicInflght.Inc()
	defer func() {
		<-p.publicSem
		p.m.publicInflght.Dec()
	}()

	req, err := publicRequest(ctx, r, u, p.userAgent)
	if err != nil {
		return "", nil
	}
	t := time.Now()
	resp, done, err := u.attempt(ctx, req)
	if err != nil {
		if r.Context().Err() != nil {
			return "", nil
		}
		outcome := outcomeOf(err)
		p.m.attempts.WithLabelValues(u.label, outcome).Inc()
		rl.add(u, outcome, 0, time.Since(t))
		p.log.Debug("public attempt failed", "outcome", outcome, "err", err)
		return "", nil
	}
	defer done()

	if p.isFallbackStatus(resp.StatusCode) || resp.StatusCode >= 500 {
		p.m.attempts.WithLabelValues(u.label, "fallback_status").Inc()
		rl.add(u, "fallback_status", resp.StatusCode, time.Since(t))
		return "", bufferResponse(resp)
	}
	if resp.StatusCode == http.StatusOK {
		if want, ok := identityID(r.URL.Path); ok {
			body, got, err := readIdentity(resp, r.Method)
			if err != nil || got != want {
				p.m.attempts.WithLabelValues(u.label, "id_mismatch").Inc()
				rl.add(u, "id_mismatch", resp.StatusCode, time.Since(t))
				p.log.Warn("public answer not used: it is for a different id",
					"path", r.URL.Path, "want", want, "got", got, "err", err)
				return "", nil
			}
			resp.Body = struct {
				io.Reader
				io.Closer
			}{bytes.NewReader(body), resp.Body}
		}
	}
	p.m.attempts.WithLabelValues(u.label, "ok").Inc()
	rl.add(u, "ok", resp.StatusCode, time.Since(t))
	rl.upstream = u.label

	cacheable := p.caching && r.Method == http.MethodGet &&
		(resp.StatusCode == http.StatusOK || isRedirect(resp.StatusCode))
	if !cacheable {
		if p.caching {
			rl.cache = "skipped"
			p.m.cacheOps.WithLabelValues("set", "skipped").Inc()
		}
		p.stream(w, r, resp, u, SourcePublic, true)
		return SourcePublic, nil
	}

	// Read up to the cache limit; anything larger is streamed and not cached.
	limit := int64(p.cfg.Cache.MaxEntryBytes)
	head, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		p.m.attempts.WithLabelValues(u.label, "error").Inc()
		return "", nil
	}
	if int64(len(head)) > limit {
		rl.cache = "skipped"
		p.m.cacheOps.WithLabelValues("set", "skipped").Inc()
		resp.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
		p.stream(w, r, resp, u, SourcePublic, true)
		return SourcePublic, nil
	}

	rewriteLocation(resp.Header, u)
	e := &cache.Entry{Status: resp.StatusCode, Header: http.Header{}, Body: head, StoredAt: time.Now().UTC()}
	for _, h := range cachedHeaders {
		if v := resp.Header.Values(h); len(v) > 0 {
			e.Header[h] = v
		}
	}
	p.writeEntry(w, r, e, SourcePublic)

	ttl := cacheTTL(resp.Header, p.cfg.Cache.MaxTTL)
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := p.store.Set(sctx, key, e, ttl); err != nil {
		rl.cache = "error"
		p.m.cacheOps.WithLabelValues("set", "error").Inc()
		p.log.Warn("cache write failed", "err", err, "key", key)
	} else {
		rl.cache = "stored"
		p.m.cacheOps.WithLabelValues("set", "stored").Inc()
	}
	return SourcePublic, nil
}

// identityID returns the ID a response for this path must carry.
func identityID(path string) (string, bool) {
	m := identityPath.FindStringSubmatch(path)
	if m == nil {
		return "", false
	}
	return strings.TrimLeft(m[2], "0"), true
}

// readIdentity reads the whole body and returns it with its top-level
// ForeignId. HEAD answers have no body and cannot be verified.
func readIdentity(resp *http.Response, method string) ([]byte, string, error) {
	if method == http.MethodHead {
		return nil, "", errors.New("HEAD answer cannot be verified")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, verifyLimit+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) > verifyLimit {
		return nil, "", errors.New("answer too large to verify")
	}
	plain := body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		if plain, err = gunzip(body); err != nil {
			return nil, "", err
		}
	}
	var v struct {
		ForeignID json.Number `json:"ForeignId"`
	}
	if err := json.Unmarshal(plain, &v); err != nil {
		return nil, "", err
	}
	return body, strings.TrimLeft(v.ForeignID.String(), "0"), nil
}

// serveWrite forwards non-read methods to the first available local instance
// only: no fallback, no cache.
func (p *Proxy) serveWrite(ctx context.Context, w http.ResponseWriter, r *http.Request, reqID string, rl *requestLog) string {
	u := p.locals[0]
	for _, c := range p.locals {
		if !c.cooldown.open() {
			u = c
			break
		}
	}
	req, err := localRequest(ctx, r, u, reqID, r.Body)
	if err != nil {
		p.fail(w, http.StatusBadRequest, "bad request")
		return SourceNone
	}
	t := time.Now()
	resp, done, err := u.attempt(ctx, req)
	if err != nil {
		outcome := outcomeOf(err)
		p.m.attempts.WithLabelValues(u.label, outcome).Inc()
		rl.add(u, outcome, 0, time.Since(t))
		if r.Context().Err() == nil {
			status := http.StatusBadGateway
			if outcome == "timeout" {
				status = http.StatusGatewayTimeout
			}
			p.fail(w, status, "local metadata upstream unavailable")
		}
		return SourceNone
	}
	defer done()
	p.m.attempts.WithLabelValues(u.label, "ok").Inc()
	rl.add(u, "ok", resp.StatusCode, time.Since(t))
	rl.upstream = u.label
	p.stream(w, r, resp, u, SourceLocal, false)
	return SourceLocal
}

func (p *Proxy) isFallbackStatus(status int) bool {
	return slices.Contains(p.cfg.FallbackOn, status)
}

// stream copies an upstream response to the client. For public answers
// (which we always request gzip-encoded) the body is decompressed if the
// client does not accept gzip.
func (p *Proxy) stream(w http.ResponseWriter, r *http.Request, resp *http.Response, u *upstream, source string, mayDecompress bool) {
	defer resp.Body.Close()
	h := w.Header()
	for k, v := range resp.Header {
		h[k] = v
	}
	removeHopHeaders(h)
	rewriteLocation(h, u)
	h.Set(HeaderSource, source)

	body := io.Reader(resp.Body)
	if mayDecompress && strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") && !acceptsGzip(r) {
		zr, err := gzip.NewReader(resp.Body)
		if err == nil {
			defer zr.Close()
			body = zr
			h.Del("Content-Encoding")
			h.Del("Content-Length")
		}
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	if _, err := io.Copy(w, body); err != nil && r.Context().Err() == nil {
		p.log.Debug("copying response body failed", "err", err, "source", source)
	}
}

// writeEntry writes a cached (or just fetched) entry, decompressing for
// clients that do not accept gzip.
func (p *Proxy) writeEntry(w http.ResponseWriter, r *http.Request, e *cache.Entry, source string) {
	h := w.Header()
	for k, v := range e.Header {
		h[k] = v
	}
	h.Set(HeaderSource, source)
	body := e.Body
	if strings.EqualFold(e.Header.Get("Content-Encoding"), "gzip") && !acceptsGzip(r) {
		if plain, err := gunzip(body); err == nil {
			body = plain
			h.Del("Content-Encoding")
		}
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(e.Status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func gunzip(b []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	return io.ReadAll(zr)
}

// buffered is an upstream error answer kept to relay if nothing better comes.
type buffered struct {
	status int
	header http.Header
	body   []byte
}

func bufferResponse(resp *http.Response) *buffered {
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, errorBodyLimit))
	h := http.Header{}
	for _, k := range []string{"Content-Type", "Content-Encoding", "Retry-After"} {
		if v := resp.Header.Values(k); len(v) > 0 {
			h[k] = v
		}
	}
	return &buffered{status: resp.StatusCode, header: h, body: body}
}

func (p *Proxy) writeBuffered(w http.ResponseWriter, b *buffered, source string) {
	h := w.Header()
	for k, v := range b.header {
		h[k] = v
	}
	h.Set(HeaderSource, source)
	h.Set("Content-Length", strconv.Itoa(len(b.body)))
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body)
}

func (p *Proxy) fail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set(HeaderSource, SourceNone)
	http.Error(w, msg, status)
}

// cacheTTL is min(s-maxage, maxTTL), or maxTTL without s-maxage. no-store is
// ignored on purpose: these are fallback copies and the CDN adds it.
func cacheTTL(h http.Header, maxTTL time.Duration) time.Duration {
	for _, part := range strings.Split(strings.Join(h.Values("Cache-Control"), ","), ",") {
		name, val, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || !strings.EqualFold(name, "s-maxage") {
			continue
		}
		if secs, err := strconv.Atoi(strings.Trim(val, `"`)); err == nil && secs > 0 {
			return min(time.Duration(secs)*time.Second, maxTTL)
		}
	}
	return maxTTL
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// recorder captures status and size for the access log.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
