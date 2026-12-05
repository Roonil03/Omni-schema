package main

import (
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"strings"
)

func suppliedToken(r *http.Request) string {
	if token := r.Header.Get("X-API-Token"); token != "" {
		return token
	}
	fields := strings.Fields(r.Header.Get("Authorization"))
	if len(fields) == 2 && strings.EqualFold(fields[0], "Bearer") {
		return fields[1]
	}
	return ""
}

func equalToken(a, b string) bool {
	return a != "" && b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// Token configuration is deliberately fail-closed, including malformed JSON.
func authorizedTenant(r *http.Request) (tenant string, admin, ok bool) {
	token := suppliedToken(r)
	if equalToken(token, os.Getenv("OMNI_API_TOKEN")) {
		return "", true, true
	}
	raw := os.Getenv("OMNI_TENANT_TOKENS")
	if raw == "" {
		return "", false, !productionLocked() && os.Getenv("OMNI_API_TOKEN") == ""
	}
	tokens := map[string]string{}
	if json.Unmarshal([]byte(raw), &tokens) != nil {
		return "", false, false
	}
	matches := 0
	seenTokens := make(map[string]struct{}, len(tokens))
	for name, candidate := range tokens {
		if name == "" || strings.ContainsAny(name, "/\\") || candidate == "" {
			return "", false, false
		}
		if _, duplicate := seenTokens[candidate]; duplicate {
			return "", false, false
		}
		seenTokens[candidate] = struct{}{}
		if equalToken(token, candidate) {
			tenant = name
			matches++
		}
	}
	return tenant, false, matches == 1
}

func authorizeRequest(r *http.Request) bool {
	tenant, admin, ok := authorizedTenant(r)
	if !ok {
		return false
	}
	if admin || tenant == "" {
		return true
	}
	requested := r.Header.Get("X-Tenant-ID")
	if requested == "" {
		requested = r.URL.Query().Get("tenant")
	}
	if requested != "" && requested != tenant {
		return false
	}
	// Every explicit schema name is checked. Unprefixed names are scoped below.
	for _, key := range []string{"name", "schema", "sourceSchema", "targetSchema"} {
		name := r.URL.Query().Get(key)
		if strings.Contains(name, "/") && !strings.HasPrefix(name, tenant+"/") {
			return false
		}
	}
	return true
}

func scopedName(r *http.Request, name string) string {
	tenant, admin, ok := authorizedTenant(r)
	if ok && !admin && tenant != "" {
		if strings.HasPrefix(name, tenant+"/") {
			return name
		}
		return tenant + "/" + name
	}
	t := r.Header.Get("X-Tenant-ID")
	if t == "" {
		t = r.URL.Query().Get("tenant")
	}
	if t == "" || strings.HasPrefix(name, t+"/") {
		return name
	}
	return t + "/" + name
}

func trustedProxy(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, cidr := range strings.Split(os.Getenv("OMNI_TRUSTED_PROXIES"), ",") {
		_, block, err := net.ParseCIDR(strings.TrimSpace(cidr))
		if err == nil && block.Contains(ip) {
			return true
		}
	}
	return false
}

func clientAddress(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil || !trustedProxy(peer) {
		return host
	}
	forwarded := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	if len(forwarded) > 32 {
		return host
	}
	for i := len(forwarded) - 1; i >= 0; i-- {
		ip := net.ParseIP(strings.TrimSpace(forwarded[i]))
		if ip == nil {
			return host
		}
		peer = ip
		if !trustedProxy(ip) {
			return ip.String()
		}
	}
	return peer.String()
}

func onlyMethods(next http.HandlerFunc, methods ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		for _, method := range methods {
			if r.Method == method {
				next(w, r)
				return
			}
		}
		w.Header().Set("Allow", strings.Join(methods, ", "))
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func limitConcurrent(next http.HandlerFunc, limit int) http.HandlerFunc {
	slots := make(chan struct{}, limit)
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "server concurrency limit reached", http.StatusServiceUnavailable)
			return
		}
		next(w, r)
	}
}
