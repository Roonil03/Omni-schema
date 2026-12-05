package main

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCheckReady(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusServiceUnavailable, http.StatusFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/readyz" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if status == http.StatusFound {
					w.Header().Set("Location", "/readyz")
				}
				w.WriteHeader(status)
			}))
			defer server.Close()
			_, port, err := net.SplitHostPort(server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			err = checkReady(port)
			if (err == nil) != (status == http.StatusOK) {
				t.Fatalf("HTTP %d: got %v", status, err)
			}
		})
	}
}

func TestCheckReadyInvalidPort(t *testing.T) {
	for _, port := range []string{"", "0", "65536", "abc"} {
		if err := checkReady(port); err == nil {
			t.Errorf("accepted invalid port %q", port)
		}
	}
}
