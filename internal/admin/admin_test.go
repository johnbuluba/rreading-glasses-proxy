package admin

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/johnbuluba/rreading-glasses-proxy/internal/cache"
)

type failingStore struct{ cache.Noop }

func (failingStore) Ping(context.Context) error { return errors.New("redis down") }

func TestAdmin(t *testing.T) {
	reg := prometheus.NewRegistry()
	c := prometheus.NewCounter(prometheus.CounterOpts{Name: "rrgp_requests_total", Help: "x"})
	reg.MustRegister(c)
	c.Inc()

	h := New(cache.Noop{}, reg)
	for path, want := range map[string]int{"/healthz": 200, "/readyz": 200, "/metrics": 200, "/nope": 404} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d", path, rec.Code)
		}
		if path == "/metrics" && !strings.Contains(rec.Body.String(), "rrgp_requests_total 1") {
			t.Errorf("metrics: %s", rec.Body.String())
		}
	}

	rec := httptest.NewRecorder()
	New(failingStore{}, reg).ServeHTTP(rec, httptest.NewRequest("GET", "/readyz", nil))
	if rec.Code != 503 || !strings.Contains(rec.Body.String(), "redis down") {
		t.Errorf("readyz with failing cache: %d %s", rec.Code, rec.Body.String())
	}
}
