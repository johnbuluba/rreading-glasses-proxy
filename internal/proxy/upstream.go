package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// upstream is one rreading-glasses instance.
type upstream struct {
	base     *url.URL
	label    string // metrics/log label: host[:port]
	timeout  time.Duration
	public   bool
	cooldown *cooldown // nil for the public instance
	rt       http.RoundTripper
}

var errAttemptTimeout = errors.New("upstream did not answer in time")

// target builds the upstream URL for the client's request path and query.
func (u *upstream) target(r *http.Request) *url.URL {
	t := *u.base
	t.Path = strings.TrimSuffix(u.base.Path, "/") + r.URL.Path
	t.RawPath = ""
	if u.base.RawPath != "" || r.URL.RawPath != "" {
		t.RawPath = strings.TrimSuffix(u.base.EscapedPath(), "/") + r.URL.EscapedPath()
	}
	t.RawQuery = r.URL.RawQuery
	return &t
}

// attempt sends req to the upstream. The per-attempt timeout covers the time
// until response headers arrive; after that only ctx (the overall request
// deadline) limits the body. The returned cancel func must be called once the
// body is no longer needed.
func (u *upstream) attempt(ctx context.Context, req *http.Request) (*http.Response, context.CancelFunc, error) {
	actx, cancel := context.WithCancelCause(ctx)
	timer := time.AfterFunc(u.timeout, func() { cancel(errAttemptTimeout) })
	resp, err := u.rt.RoundTrip(req.WithContext(actx))
	stopped := timer.Stop()
	done := func() { cancel(context.Canceled) }
	if err != nil {
		done()
		if !stopped || errors.Is(context.Cause(actx), errAttemptTimeout) {
			return nil, func() {}, errAttemptTimeout
		}
		if ctx.Err() != nil {
			return nil, func() {}, context.Cause(ctx)
		}
		return nil, func() {}, err
	}
	return resp, done, nil
}

// outcomeOf classifies an attempt error for logs and metrics.
func outcomeOf(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, errAttemptTimeout), errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	default:
		return "error"
	}
}

// hopHeaders are removed when forwarding in either direction (RFC 9110 7.6.1).
var hopHeaders = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

func removeHopHeaders(h http.Header) {
	for _, f := range h.Values("Connection") {
		for _, name := range strings.Split(f, ",") {
			if name = strings.TrimSpace(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range hopHeaders {
		h.Del(name)
	}
}

// localRequest builds the request for a local instance: the client's request
// with hop-by-hop headers removed and X-Forwarded-* added.
func localRequest(ctx context.Context, r *http.Request, u *upstream, reqID string, body io.Reader) (*http.Request, error) {
	out, err := http.NewRequestWithContext(ctx, r.Method, u.target(r).String(), body)
	if err != nil {
		return nil, err
	}
	out.Header = r.Header.Clone()
	removeHopHeaders(out.Header)
	out.ContentLength = r.ContentLength
	if ip, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		if prior := out.Header.Get("X-Forwarded-For"); prior != "" {
			ip = prior + ", " + ip
		}
		out.Header.Set("X-Forwarded-For", ip)
	}
	proto := "http"
	if r.TLS != nil {
		proto = "https"
	}
	out.Header.Set("X-Forwarded-Proto", proto)
	if r.Host != "" {
		out.Header.Set("X-Forwarded-Host", r.Host)
	}
	out.Header.Set("X-Request-Id", reqID)
	if _, ok := out.Header["User-Agent"]; !ok {
		out.Header.Set("User-Agent", "") // stop Go from adding its own
	}
	return out, nil
}

// publicRequest builds the request for the public instance. Only Accept,
// Accept-Encoding and User-Agent are sent: nothing identifying the client.
func publicRequest(ctx context.Context, r *http.Request, u *upstream, userAgent string) (*http.Request, error) {
	method := http.MethodGet
	if r.Method == http.MethodHead {
		method = http.MethodHead
	}
	out, err := http.NewRequestWithContext(ctx, method, u.target(r).String(), nil)
	if err != nil {
		return nil, err
	}
	accept := r.Header.Get("Accept")
	if accept == "" {
		accept = "application/json"
	}
	out.Header.Set("Accept", accept)
	out.Header.Set("Accept-Encoding", "gzip")
	out.Header.Set("User-Agent", userAgent)
	return out, nil
}

// rewriteLocation turns an absolute Location pointing at the upstream itself
// into a path on the proxy, so clients keep talking to the proxy.
func rewriteLocation(h http.Header, u *upstream) {
	loc := h.Get("Location")
	if loc == "" {
		return
	}
	l, err := url.Parse(loc)
	if err != nil || !l.IsAbs() || !strings.EqualFold(l.Host, u.base.Host) {
		return
	}
	p := l.EscapedPath()
	if prefix := strings.TrimSuffix(u.base.EscapedPath(), "/"); prefix != "" {
		p = strings.TrimPrefix(p, prefix)
	}
	if p == "" {
		p = "/"
	}
	if l.RawQuery != "" {
		p += "?" + l.RawQuery
	}
	h.Set("Location", p)
}

// acceptsGzip reports whether the client accepts gzip responses.
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(strings.Join(r.Header.Values("Accept-Encoding"), ","), ",") {
		coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		coding = strings.ToLower(strings.TrimSpace(coding))
		if coding != "gzip" && coding != "*" {
			continue
		}
		q := strings.ReplaceAll(strings.ToLower(params), " ", "")
		if q == "q=0" || strings.HasPrefix(q, "q=0.0") && strings.Trim(strings.TrimPrefix(q, "q="), "0.") == "" {
			continue
		}
		return true
	}
	return false
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}
