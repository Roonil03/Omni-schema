package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"omni-schema/internal/registry"
	"omni-schema/internal/telemetry"
)

func TestTrustedProxyChain(t *testing.T) {
	t.Setenv("OMNI_TRUSTED_PROXIES", "10.0.0.0/8")
	for _, tc := range []struct{ peer, header, want string }{
		{"192.0.2.1:1234", "198.51.100.1", "192.0.2.1"},
		{"10.0.0.1:1234", "1.2.3.4, 198.51.100.1, 10.0.0.2", "198.51.100.1"},
		{"10.0.0.1:1234", "broken", "10.0.0.1"},
	} {
		r := httptest.NewRequest("GET", "/healthz", nil)
		r.RemoteAddr = tc.peer
		r.Header.Set("X-Forwarded-For", tc.header)
		if got := clientAddress(r); got != tc.want {
			t.Fatalf("got %s want %s", got, tc.want)
		}
	}
}

func TestInvalidTokensCannotRotateQuota(t *testing.T) {
	t.Setenv("OMNI_API_TOKEN", "valid")
	t.Setenv("OMNI_TENANT_TOKENS", "")
	limiter := newRateLimiter(1, time.Minute)
	handler := limiter.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for i, want := range []int{204, 429} {
		r := httptest.NewRequest("GET", "/healthz", nil)
		r.Header.Set("X-API-Token", fmt.Sprint(i))
		r.Header.Set("X-Forwarded-For", fmt.Sprint(i))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
	}
}

func TestRateLimiterBoundsIdentities(t *testing.T) {
	limiter := newRateLimiter(1, time.Minute)
	handler := limiter.middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for i := 0; i < 4100; i++ {
		r := httptest.NewRequest("GET", "/healthz", nil)
		r.RemoteAddr = fmt.Sprintf("192.0.%d.%d:1234", i/256, i%256)
		handler.ServeHTTP(httptest.NewRecorder(), r)
	}
	if len(limiter.clients) > 4096 {
		t.Fatal("unbounded limiter map")
	}
}

func TestTenantAuthorizationEverySchemaRoute(t *testing.T) {
	t.Setenv("OMNI_ENV", "production")
	t.Setenv("OMNI_API_TOKEN", "admin")
	t.Setenv("OMNI_TENANT_TOKENS", `{"acme":"acme-secret","other":"other-secret"}`)
	registry.Default = registry.NewRegistry()
	handler := newMux()
	for _, path := range []string{
		"/system/schema?name=other/user", "/system/schema/activate?name=other/user", "/system/schema/deprecate?name=other/user", "/system/schema/diff?name=other/user", "/morph/json/json?sourceSchema=other/user", "/morph/json/json?targetSchema=other/user", "/graphql/subscriptions?schema=other/user", "/system/schema?tenant=other",
	} {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
		r.Header.Set("X-API-Token", "acme-secret")
		if strings.HasPrefix(path, "/graphql") {
			r.Method = "GET"
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Fatalf("%s status %d body %s", path, w.Code, w.Body.String())
		}
	}
	r := httptest.NewRequest("GET", "/system/schema?name=user", nil)
	r.Header.Set("X-API-Token", "acme-secret")
	if tenantKey(r, "user") != "acme/user" {
		t.Fatal("tenant not scoped from authenticated credential")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
}

func TestMalformedTenantConfigurationFailsClosed(t *testing.T) {
	t.Setenv("OMNI_ENV", "development")
	t.Setenv("OMNI_API_TOKEN", "")
	for _, configuration := range []string{`{`, `{"a":""}`, `{"a/b":"x"}`, `{"a":"x","b":"x"}`} {
		t.Setenv("OMNI_TENANT_TOKENS", configuration)
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-API-Token", "x")
		if writeAuthOK(r) {
			t.Fatal("invalid tenant config accepted")
		}
	}
}

func TestMethodsAndMetricsObserveFailures(t *testing.T) {
	t.Setenv("OMNI_ENV", "")
	t.Setenv("OMNI_API_TOKEN", "")
	t.Setenv("OMNI_TENANT_TOKENS", "")
	handler := newMux()
	before := telemetry.ClientErrors.Load()
	for _, tc := range []struct{ method, path string }{{"GET", "/system/schema/activate"}, {"GET", "/system/schema/deprecate"}, {"POST", "/system/schema/diff"}, {"POST", "/healthz"}, {"POST", "/readyz"}, {"POST", "/metrics"}} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
		if w.Code != 405 || w.Header().Get("Allow") == "" {
			t.Fatalf("%s %s: %d", tc.method, tc.path, w.Code)
		}
	}
	if telemetry.ClientErrors.Load() < before+6 {
		t.Fatal("missing failure instrumentation")
	}
}

func TestConcurrencyLimit(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	handler := limitConcurrent(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); close(entered); <-release }, 1)
	done := make(chan struct{})
	go func() { defer close(done); handler(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil)) }()
	<-entered
	w := httptest.NewRecorder()
	handler(w, httptest.NewRequest("POST", "/", nil))
	close(release)
	<-done
	if w.Code != 503 || calls.Load() != 1 {
		t.Fatal("concurrency cap failed")
	}
}

func TestSubscriptionBatchLimitsBeforeUpgrade(t *testing.T) {
	t.Setenv("OMNI_ENV", "")
	t.Setenv("OMNI_API_TOKEN", "")
	t.Setenv("OMNI_TENANT_TOKENS", "")
	for _, n := range []string{"0", "-1", "65", "wat"} {
		w := httptest.NewRecorder()
		subscriptionHandler(w, httptest.NewRequest("GET", "/graphql/subscriptions?batchSize="+n, nil))
		if w.Code != 400 {
			t.Fatal(w.Code)
		}
	}
}
