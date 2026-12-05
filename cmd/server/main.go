package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"omni-schema/internal/ast"
	"omni-schema/internal/codec"
	"omni-schema/internal/lexer"
	"omni-schema/internal/lower"
	"omni-schema/internal/network"
	"omni-schema/internal/registry"
	"omni-schema/internal/stream"
	"omni-schema/internal/telemetry"
	"omni-schema/internal/uir"
)

func main() {
	if _, err := registry.ParseCompatibilityPolicy(os.Getenv("REGISTRY_COMPATIBILITY")); err != nil {
		log.Fatal("invalid REGISTRY_COMPATIBILITY")
	}
	path := os.Getenv("REGISTRY_PATH")
	if path == "" {
		path = "registry_store.json"
	}
	registry.Default.StoragePath = path
	if err := registry.Default.LoadFromFile(path); err != nil {
		telemetry.RegistryErrors.Add(1)
		fmt.Printf("Note: could not load %s: %v\n", path, err)
	}

	handler := newMux()

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	srv := &http.Server{
		Addr:           ":" + port,
		Handler:        handler,
		ReadTimeout:    15 * time.Second,
		WriteTimeout:   30 * time.Second,
		IdleTimeout:    60 * time.Second,
		MaxHeaderBytes: 1 << 20,
	}

	go func() {
		telemetry.Logger.Info("Omni-Schema Gateway starting", "port", port, "registry", path)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			telemetry.Logger.Error("Server failed", "error", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("Shutting down server...")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Fatal("Server forced to shutdown:", err)
	}
	log.Println("Server exiting")
}

func newMux() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/system/schema", withCommon(requireSensitiveAuth(schemaHandler)))
	mux.HandleFunc("/system/schema/activate", withCommon(requireSensitiveAuth(schemaActivateHandler)))
	mux.HandleFunc("/system/schema/deprecate", withCommon(requireSensitiveAuth(schemaDeprecateHandler)))
	mux.HandleFunc("/system/schema/diff", withCommon(requireSensitiveAuth(schemaDiffHandler)))
	morph := limitConcurrent(requireSensitiveAuth(morphHandler), 32)
	mux.HandleFunc("/morph/", morph)
	mux.HandleFunc("/morph", morph)
	mux.HandleFunc("/graphql/subscriptions", limitConcurrent(onlyMethods(subscriptionHandler, http.MethodGet), 64))
	mux.HandleFunc("/dev/events", withCommon(requireSensitiveAuth(devEventHandler)))
	mux.HandleFunc("/healthz", onlyMethods(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"status": "ok", "metrics": telemetry.GetMetricsSnapshot()})
	}, http.MethodGet))
	mux.HandleFunc("/readyz", onlyMethods(readyHandler, http.MethodGet))
	mux.HandleFunc("/metrics", onlyMethods(metricsHandler, http.MethodGet))
	return requestIDMiddleware(observeHTTP(newRateLimiter(120, time.Minute).middleware(mux)))
}

func withCommon(next http.HandlerFunc) http.HandlerFunc { return next }

func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if len(id) > 128 || strings.IndexFunc(id, func(c rune) bool { return c < 33 || c > 126 }) >= 0 {
			id = ""
		}
		if id == "" {
			id = newID()
		}
		w.Header().Set("X-Request-ID", id)
		r.Header.Set("X-Request-ID", id)
		next.ServeHTTP(w, r)
	})
}

type rateLimitEntry struct {
	requests int
	resetAt  time.Time
}

type rateLimiter struct {
	mu      sync.Mutex
	clients map[string]rateLimitEntry
	limit   int
	window  time.Duration
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	return &rateLimiter{clients: make(map[string]rateLimitEntry), limit: limit, window: window}
}

func (l *rateLimiter) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		key := rateLimitKey(r)
		l.mu.Lock()
		// Expire idle keys and bound memory even when client identities vary.
		if len(l.clients) >= 4096 {
			for k, existing := range l.clients {
				if !now.Before(existing.resetAt) {
					delete(l.clients, k)
				}
			}
			if _, exists := l.clients[key]; !exists && len(l.clients) >= 4096 {
				l.mu.Unlock()
				w.Header().Set("Retry-After", "60")
				http.Error(w, "rate limit capacity reached", http.StatusTooManyRequests)
				return
			}
		}
		entry := l.clients[key]
		if entry.resetAt.IsZero() || !now.Before(entry.resetAt) {
			entry = rateLimitEntry{resetAt: now.Add(l.window)}
		}
		entry.requests++
		l.clients[key] = entry
		l.mu.Unlock()
		if entry.requests > l.limit {
			retryAfter := int(math.Ceil(time.Until(entry.resetAt).Seconds()))
			if retryAfter < 1 {
				retryAfter = 1
			}
			w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func rateLimitKey(r *http.Request) string {
	// Invalid token rotation must not grant fresh quotas.
	tenant, admin, ok := authorizedTenant(r)
	identity := "anonymous"
	if ok && admin {
		identity = "admin"
	} else if ok && tenant != "" {
		identity = "tenant:" + tenant
	}
	return clientAddress(r) + "|" + identity
}

func newID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func writeAuthOK(r *http.Request) bool {
	return authorizeRequest(r)
}

func productionLocked() bool {
	return os.Getenv("OMNI_ENV") == "production"
}

func requireSensitiveAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !writeAuthOK(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func tenantKey(r *http.Request, name string) string {
	return scopedName(r, name)
}

// eventTenant uses the authenticated tenant for tenant credentials. Admins and
// legacy unauthenticated development requests can choose an explicit namespace;
// an empty namespace never acts as a wildcard.
func eventTenant(r *http.Request) string {
	tenant, admin, ok := authorizedTenant(r)
	if ok && !admin && tenant != "" {
		return tenant
	}
	if tenant = r.Header.Get("X-Tenant-ID"); tenant != "" {
		return tenant
	}
	return r.URL.Query().Get("tenant")
}

func readyHandler(w http.ResponseWriter, r *http.Request) {
	if !registry.Default.Ready() {
		http.Error(w, "registry not loaded", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"status": "ready", "registry": registry.Default.StoragePath})
}

func metricsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(telemetry.GetMetricsSnapshot())
}

const maxSchemaUploadBytes = 10 << 20

func schemaHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		name := tenantKey(r, r.URL.Query().Get("name"))
		vers := registry.Default.List(name)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(vers)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !writeAuthOK(r) {
		http.Error(w, "unauthorized: set OMNI_API_TOKEN or send X-API-Token", http.StatusUnauthorized)
		return
	}

	defer func() {
		if r.MultipartForm != nil {
			r.MultipartForm.RemoveAll()
		}
	}()
	if r.ContentLength > maxSchemaUploadBytes {
		http.Error(w, "Schema upload too large", http.StatusRequestEntityTooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxSchemaUploadBytes)
	parseErr := r.ParseMultipartForm(maxSchemaUploadBytes)
	// Multipart parsing can stop at the final boundary before EOF. Drain through
	// the same limit so chunked uploads also account for any MIME epilogue.
	_, readErr := io.Copy(io.Discard, r.Body)
	var sizeErr *http.MaxBytesError
	if errors.As(parseErr, &sizeErr) || errors.As(readErr, &sizeErr) {
		http.Error(w, "Schema upload too large", http.StatusRequestEntityTooLarge)
		return
	}
	if parseErr != nil || readErr != nil {
		http.Error(w, "Error parsing form", http.StatusBadRequest)
		return
	}

	schemaName := r.FormValue("name")
	if schemaName == "" {
		schemaName = "default"
	}
	schemaName = tenantKey(r, schemaName)

	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "Missing file", http.StatusBadRequest)
		return
	}
	defer file.Close()
	body, err := io.ReadAll(file)
	if err != nil {
		http.Error(w, "Error reading file", http.StatusInternalServerError)
		return
	}

	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(header.Filename), "."))
	format := codec.NormalizeFormat(ext)
	rootNode, err := parseSchema(format, body)
	if err != nil {
		if err.Error() == "Unsupported schema format" {
			http.Error(w, "Unsupported schema format", 422)
			return
		}
		http.Error(w, "invalid or unsupported schema", 422)
		return
	}

	policy, err := registry.ParseCompatibilityPolicy(os.Getenv("REGISTRY_COMPATIBILITY"))
	if err != nil {
		http.Error(w, "invalid compatibility policy configuration", 500)
		return
	}
	meta, err := registry.Default.RegisterWithPolicy(schemaName, format, body, rootNode, policy)
	if err != nil {
		var incompatibility *registry.CompatibilityError
		if errors.As(err, &incompatibility) {
			writeJSON(w, http.StatusConflict, incompatibility)
			return
		}
		telemetry.RegistryErrors.Add(1)
		http.Error(w, "schema registration storage error", 500)
		return
	}
	telemetry.HttpRequests.Add(1)
	telemetry.SchemasRegistered.Add(1)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status": "registered", "name": meta.Name, "version": meta.Version, "format": meta.Format,
	})
}

func parseSchema(ext string, body []byte) (*uir.Node, error) {
	switch codec.NormalizeFormat(ext) {
	case "graphql":
		l := &lexer.GraphQLLexer{}
		astDoc, err := l.Parse(string(body))
		if err != nil {
			return nil, fmt.Errorf("GraphQL Parse Error: %v", err)
		}
		return lower.LowerGraphQL(astDoc), nil
	case "protobuf":
		l := &lexer.ProtoLexer{}
		astDoc, err := l.Parse(string(body))
		if err != nil {
			return nil, fmt.Errorf("Protobuf Parse Error: %v", err)
		}
		return lower.LowerProtobuf(astDoc), nil
	case "capnproto":
		l := &lexer.CapnProtoLexer{}
		astDoc, err := l.Parse(string(body))
		if err != nil {
			return nil, fmt.Errorf("Cap'n Proto Parse Error: %v", err)
		}
		return lower.LowerCapnProto(astDoc), nil
	case "json", "avro":
		return lexer.ParseJSON(body)
	default:
		return nil, fmt.Errorf("Unsupported schema format")
	}
}

func schemaActivateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", 405)
		return
	}
	name := tenantKey(r, r.URL.Query().Get("name"))
	ver := r.URL.Query().Get("version")
	if err := registry.Default.Activate(name, ver); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, 200, map[string]string{"status": "activated", "name": name, "version": ver})
}

func schemaDeprecateHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", 405)
		return
	}
	name := tenantKey(r, r.URL.Query().Get("name"))
	ver := r.URL.Query().Get("version")
	if err := registry.Default.Deprecate(name, ver); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, 200, map[string]string{"status": "deprecated"})
}

func schemaDiffHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", 405)
		return
	}
	name := tenantKey(r, r.URL.Query().Get("name"))
	from := r.URL.Query().Get("from")
	to := r.URL.Query().Get("to")
	a, ok1 := registry.Default.GetVersion(name, from)
	b, ok2 := registry.Default.GetVersion(name, to)
	if !ok1 || !ok2 {
		http.Error(w, "versions not found", 404)
		return
	}
	d := registry.Diff(a.Root, b.Root)
	writeJSON(w, 200, map[string]any{"diff": d, "compatibility": registry.Compatibility(a.Root, b.Root), "assessment": registry.AssessCompatibility(a.Format, b.Format, a.Root, b.Root)})
}

func morphHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	telemetry.HttpRequests.Add(1)
	strict, err := queryBool(r, "strict")
	if err != nil {
		http.Error(w, "strict must be true or false", 400)
		return
	}
	wantReport, err := queryBool(r, "report")
	if err != nil {
		http.Error(w, "report must be true or false", 400)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 10<<20)
	reqID := r.Header.Get("X-Request-ID")

	schemaParam := r.URL.Query().Get("schema")
	sourceSchemaParam := r.URL.Query().Get("sourceSchema")
	targetSchemaParam := r.URL.Query().Get("targetSchema")
	sourceType := r.URL.Query().Get("sourceType")
	targetType := r.URL.Query().Get("targetType")
	typeParam := r.URL.Query().Get("type")
	if sourceType == "" {
		sourceType = typeParam
	}
	if targetType == "" {
		targetType = typeParam
	}
	if sourceSchemaParam == "" {
		sourceSchemaParam = schemaParam
	}
	if targetSchemaParam == "" {
		targetSchemaParam = schemaParam
	}

	lookup := func(name string) (*registry.SchemaMetadata, bool) {
		if name == "" {
			return nil, false
		}
		return registry.Default.GetActive(tenantKey(r, name))
	}
	srcMeta, srcOK := lookup(sourceSchemaParam)
	tgtMeta, tgtOK := lookup(targetSchemaParam)
	if sourceSchemaParam != "" && !srcOK {
		http.Error(w, "source schema not found", 404)
		return
	}
	if targetSchemaParam != "" && !tgtOK {
		http.Error(w, "target schema not found", 404)
		return
	}

	body, uploadedFilename, err := readMorphBody(w, r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if len(body) == 0 {
		http.Error(w, "Empty payload provided", http.StatusBadRequest)
		return
	}

	source, target := morphFormats(r, uploadedFilename)
	if source == "" || target == "" {
		http.Error(w, "Invalid path or parameters", http.StatusBadRequest)
		return
	}
	if _, err := codec.GetDecoder(source); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if _, err := codec.GetEncoder(target); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if strict {
		if err := codec.ValidateDetectedFormat(source, body); err != nil {
			http.Error(w, "declared source format conflicts with payload", http.StatusBadRequest)
			return
		}
	}

	decOpts := codec.Options{TypeName: sourceType, RequireType: codec.RequiresExternalSchema(source) && srcMeta != nil}
	if srcMeta != nil {
		decOpts.Schema = srcMeta.Root
	}

	t0 := time.Now()
	dataNode, parseErr := codec.DecodePayload(source, body, decOpts)
	telemetry.ObserveParse(time.Since(t0))
	if parseErr != nil {
		http.Error(w, "source data could not be decoded", 400)
		return
	}

	outputNode := dataNode
	report := &uir.ConversionReport{Entries: make([]uir.ConversionEntry, 0)}
	if tgtMeta != nil && tgtMeta.Root != nil {
		schemaTarget, err := uir.ResolvePayloadType(tgtMeta.Root, targetType)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		projOpts := uir.DefaultProjectOptions()
		projOpts.UnknownFields = uir.UnknownFieldIgnore
		projOpts.EmitNullForMissing = true
		if target == "protobuf" || target == "capnproto" {
			projOpts.EmitNullForMissing = false
		}
		projOpts.SchemaRoot = tgtMeta.Root
		projOpts.Report = report
		sourceName, sourceVersion := "", ""
		if srcMeta != nil {
			sourceName, sourceVersion = srcMeta.Name, srcMeta.Version
		}
		planKey := uir.PlanCacheKey(sourceName, sourceType, tgtMeta.Name, targetType, sourceVersion, tgtMeta.Version)
		plan := uir.GetOrCompilePlan(planKey, dataNode, schemaTarget, projOpts)
		t1 := time.Now()
		projected, err := uir.ApplyPlan(dataNode, plan)
		telemetry.ObserveConvert(time.Since(t1))
		if err != nil {
			telemetry.ConversionFailures.Add(1)
			http.Error(w, "schema validation or field mapping failed", 400)
			return
		}
		outputNode = projected
	}
	codec.AnalyzeConversion(source, target, dataNode, outputNode, report)
	w.Header().Set("X-Conversion-Kind", report.Kind.String())
	if strict && report.Lossy {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "detected conversion loss", "report": report})
		return
	}

	encOpts := codec.Options{TypeName: targetType, RequireType: codec.RequiresExternalSchema(target) && tgtMeta != nil}
	if tgtMeta != nil {
		encOpts.Schema = tgtMeta.Root
	}

	t2 := time.Now()
	var out []byte
	if source == "cbor" {
		if err := codec.ValidateCBORTarget(outputNode, target); err != nil {
			telemetry.ConversionFailures.Add(1)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}
	if target == "graphql" {
		out, err = codec.GenerateGraphQLSDL(outputNode)
	} else {
		out, err = codec.EncodePayload(target, outputNode, encOpts)
	}
	telemetry.ObserveEncode(time.Since(t2))
	if err != nil {
		status := http.StatusInternalServerError
		if source == "cbor" || target == "cbor" {
			status = http.StatusBadRequest
		}
		telemetry.ConversionFailures.Add(1)
		http.Error(w, fmt.Sprintf("Error synthesizing %s: %v", target, err), status)
		return
	}
	if len(out) == 0 {
		telemetry.ConversionFailures.Add(1)
		http.Error(w, fmt.Sprintf("Error synthesizing %s: conversion produced an empty payload", target), http.StatusBadRequest)
		return
	}
	if wantReport {
		ext, contentType := targetFileInfo(target)
		writeJSON(w, http.StatusOK, map[string]any{"format": target, "contentType": contentType, "filename": "converted." + ext, "encoding": "base64", "payload": out, "report": report})
		return
	}

	ext, ctype := targetFileInfo(target)
	baseName := "converted"
	if uploadedFilename != "" {
		fname := filepath.Base(uploadedFilename)
		fext := filepath.Ext(fname)
		if fext != "" {
			baseName = strings.TrimSuffix(fname, fext)
		} else if fname != "" {
			baseName = fname
		}
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": baseName + "." + ext}))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(out)))
	w.Header().Set("X-Conversion-Kind", report.Kind.String())
	w.Header().Set("X-Request-ID", reqID)
	w.WriteHeader(http.StatusOK)
	w.Write(out)
}

func resolveMorphType(root *uir.Node, typeName string) *uir.Node {
	if typeName != "" {
		if found := root.FindNamedType(typeName); found != nil {
			return found
		}
		return nil
	}
	var firstData *uir.Node
	for _, c := range root.Children {
		kind := c.Annotation("kind")
		if kind == "schema" || kind == "service" || kind == "fragment" || kind == "scalar" {
			continue
		}
		if c.Key == "Query" || c.Key == "Mutation" || c.Key == "Subscription" {
			continue
		}
		if firstData == nil {
			firstData = c
		}
	}
	return firstData
}

func readMorphBody(w http.ResponseWriter, r *http.Request) ([]byte, string, error) {
	contentType := r.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "multipart/form-data") {
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			return nil, "", fmt.Errorf("invalid multipart payload: %w", err)
		}
		defer r.MultipartForm.RemoveAll()
		file, header, fileErr := r.FormFile("file")
		if fileErr == nil {
			defer file.Close()
			body, err := io.ReadAll(file)
			name := ""
			if header != nil {
				name = header.Filename
			}
			return body, name, err
		}
		bodyStr := r.FormValue("payload")
		if bodyStr == "" {
			bodyStr = r.FormValue("data")
		}
		if bodyStr != "" {
			return []byte(bodyStr), "", nil
		}
		return nil, "", fmt.Errorf("Missing 'file' field")
	}
	body, err := io.ReadAll(r.Body)
	return body, "", err
}

func morphFormats(r *http.Request, uploadedFilename string) (source, target string) {
	path := strings.TrimPrefix(r.URL.Path, "/morph")
	path = strings.TrimPrefix(path, "/")
	if path != "" {
		parts := strings.Split(path, "/")
		if len(parts) >= 2 {
			source, target = parts[0], parts[1]
		} else if len(parts) == 1 {
			target = parts[0]
		}
	}
	if source == "" {
		source = r.URL.Query().Get("source")
	}
	if source == "" {
		source = r.FormValue("source")
	}
	if source == "" && uploadedFilename != "" {
		ext := filepath.Ext(uploadedFilename)
		if ext != "" {
			source = strings.ToLower(strings.TrimPrefix(ext, "."))
		}
	}
	if target == "" {
		target = r.URL.Query().Get("target")
	}
	if target == "" {
		target = r.FormValue("target")
	}
	return codec.NormalizeFormat(source), codec.NormalizeFormat(target)
}

func targetFileInfo(target string) (ext string, contentType string) {
	switch target {
	case "cbor":
		return "cbor", "application/cbor"
	case "graphql":
		return "graphql", "application/graphql"
	case "protobuf":
		return "pb", "application/protobuf"
	case "msgpack":
		return "msgpack", "application/msgpack"
	case "parquet":
		return "parquet", "application/parquet"
	case "capnproto":
		return "capnp", "application/capnproto"
	case "hdf5":
		return "h5", "application/x-hdf5"
	case "json":
		return "json", "application/json"
	case "avro":
		return "avro", "application/avro"
	case "odata":
		return "json", "application/json"
	default:
		return "bin", "application/octet-stream"
	}
}

func subscriptionHandler(w http.ResponseWriter, r *http.Request) {
	if !writeAuthOK(r) {
		http.Error(w, "unauthorized", 401)
		return
	}
	batchSize := 1
	if value := r.URL.Query().Get("batchSize"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 || parsed > 64 {
			http.Error(w, "batchSize must be between 1 and 64", 400)
			return
		}
		batchSize = parsed
	} else if codec.IsContainerFormat(r.URL.Query().Get("target")) {
		batchSize = 16
	}
	if target := r.URL.Query().Get("target"); target != "" {
		if _, err := codec.GetEncoder(target); err != nil {
			http.Error(w, "unsupported subscription target", 400)
			return
		}
	}
	schemaName := r.URL.Query().Get("schema")
	if schemaName == "" {
		schemaName = "default"
	}
	schemaParam := tenantKey(r, schemaName)
	targetParam := r.URL.Query().Get("target")
	if targetParam == "" {
		targetParam = "graphql"
	}
	sourceFmt := r.URL.Query().Get("source")
	sourceType := r.URL.Query().Get("sourceType")
	targetType := r.URL.Query().Get("targetType")

	meta, ok := registry.Default.GetActive(schemaParam)
	schemaVersion := "unknown"
	if ok {
		schemaVersion = meta.Version
	} else if r.URL.Query().Get("schema") != "" {
		http.Error(w, "schema not found", http.StatusNotFound)
		return
	}

	// Resolve all request-level validation before hijacking the HTTP connection.
	// Once this succeeds, every return must close the WebSocket connection.
	telemetry.HttpRequests.Add(1)
	conn, err := network.UpgradeToWebSocket(w, r)
	if err != nil {
		http.Error(w, "WebSocket Upgrade Failed", 400)
		return
	}
	defer conn.Close()
	telemetry.WebSocketConns.Add(1)
	defer telemetry.WebSocketConns.Add(^uint64(0))
	conn.SetDeadlines(60*time.Second, 30*time.Second, 20*time.Second)
	pingStop := make(chan struct{})
	defer close(pingStop)
	conn.StartPinger(pingStop)
	tenant := eventTenant(r)
	broker := stream.DefaultBroker

	activeSubs := make(map[string]*stream.Subscription)
	defer func() {
		for _, sub := range activeSubs {
			broker.RemoveSubscription(sub)
		}
	}()

	for {
		opcode, payload, err := conn.ReadMessage()
		if err != nil {
			var pe *network.ProtocolError
			if errors.As(err, &pe) {
				return // close frame already sent and TCP closed
			}
			_ = conn.Close()
			return
		}
		if opcode == network.OpClose {
			_ = conn.HandleCloseFrame(payload)
			return
		}

		if opcode != network.OpText {
			continue
		}
		var msg map[string]any
		if err := json.Unmarshal(payload, &msg); err != nil {
			_ = conn.WriteMessage(network.OpText, []byte(`{"type":"error","payload":{"message":"invalid protocol frame (not JSON)"}}`))
			_ = conn.CloseWithCode(int(network.CloseInvalidFramePayloadData), "invalid JSON")
			return
		}
		msgType, _ := msg["type"].(string)
		switch msgType {
		case "connection_init":
			conn.WriteMessage(network.OpText, []byte(`{"type":"connection_ack"}`))
		case "subscribe", "start":
			subID, _ := msg["id"].(string)
			if subID == "" {
				subID = "1"
			}
			if len(subID) > 128 || (activeSubs[subID] == nil && len(activeSubs) >= 32) {
				_ = conn.WriteMessage(network.OpText, []byte(`{"type":"error","payload":{"message":"subscription limit reached"}}`))
				continue
			}
			if existing, ok := activeSubs[subID]; ok {
				broker.RemoveSubscription(existing)
				delete(activeSubs, subID)
			}

			payloadObj, _ := msg["payload"].(map[string]any)
			if payloadObj == nil {
				b, _ := json.Marshal(map[string]any{"type": "error", "id": subID, "payload": map[string]string{"message": "missing payload"}})
				conn.WriteMessage(network.OpText, b)
				continue
			}
			query, _ := payloadObj["query"].(string)
			if query == "" {
				b, _ := json.Marshal(map[string]any{"type": "error", "id": subID, "payload": map[string]string{"message": "missing query"}})
				conn.WriteMessage(network.OpText, b)
				continue
			}
			opName, _ := payloadObj["operationName"].(string)
			l := &lexer.GraphQLLexer{}
			doc, err := l.Parse(query)
			if err != nil {
				b, _ := json.Marshal(map[string]any{"type": "error", "id": subID, "payload": map[string]string{"message": err.Error()}})
				conn.WriteMessage(network.OpText, b)
				continue
			}
			fragments := map[string]*ast.GraphQLFragmentDefinition{}
			for _, d := range doc.Definitions {
				if f, ok := d.(*ast.GraphQLFragmentDefinition); ok {
					fragments[f.Name] = f
				}
			}
			op, err := stream.SelectSubscription(doc, opName)
			if err != nil {
				b, _ := json.Marshal(map[string]any{"type": "error", "id": subID, "payload": map[string]string{"message": err.Error()}})
				conn.WriteMessage(network.OpText, b)
				continue
			}
			var schemaRoot *uir.Node
			if meta != nil {
				schemaRoot = meta.Root
			}
			rootFields, err := stream.RootFieldsFromOp(op, schemaRoot)
			if err != nil {
				b, _ := json.Marshal(map[string]any{"type": "error", "id": subID, "payload": map[string]string{"message": err.Error()}})
				conn.WriteMessage(network.OpText, b)
				continue
			}
			if schemaRoot != nil {
				valid := true
				for _, rf := range rootFields {
					ret, err := stream.ReturnTypeForEvent(schemaRoot, rf.Name)
					if err != nil {
						b, _ := json.Marshal(map[string]any{"type": "error", "id": subID, "payload": map[string]string{"message": err.Error()}})
						conn.WriteMessage(network.OpText, b)
						valid = false
						break
					}
					if err := stream.ValidateSelections(ret, rf.Selections, fragments); err != nil {
						b, _ := json.Marshal(map[string]any{"type": "error", "id": subID, "payload": map[string]string{"message": err.Error()}})
						conn.WriteMessage(network.OpText, b)
						valid = false
						break
					}
				}
				if !valid {
					continue
				}
			}

			sub := stream.NewSubscription()
			sub.ID = subID
			sub.Conn = conn
			sub.Tenant = tenant
			sub.SchemaName = schemaParam
			sub.SchemaVersion = schemaVersion
			sub.RequestedFields = op.Selections
			sub.Fragments = fragments
			sub.RootFields = rootFields
			sub.TargetFormat = targetParam
			sub.SourceFormat = sourceFmt
			sub.SourceType = sourceType
			sub.TargetType = targetType
			if meta != nil {
				sub.SourceSchema = meta.Root
				sub.TargetSchema = meta.Root
			}
			if len(rootFields) == 1 {
				sub.EventType = rootFields[0].Name
				sub.ResponseKey = rootFields[0].Alias
			}
			sub.OpName = opName
			sub.CorrelationID = r.Header.Get("X-Request-ID")
			if sub.CorrelationID == "" {
				sub.CorrelationID = newID()
			}
			sub.BatchSize = batchSize

			broker.AddSubscription(sub)
			go func(s *stream.Subscription) {
				for {
					select {
					case p := <-s.Queue:
						if err := s.Conn.WriteMessage(p.Opcode, p.Payload); err != nil {
							return
						}
					case <-s.Closed:
						return
					}
				}
			}(sub)
			activeSubs[subID] = sub
		case "complete", "stop":
			subID, _ := msg["id"].(string)
			if existing, ok := activeSubs[subID]; ok {
				broker.RemoveSubscription(existing)
				delete(activeSubs, subID)
				conn.WriteMessage(network.OpText, []byte(fmt.Sprintf(`{"type":"complete","id":%q}`, subID)))
			}
		case "":
			b, _ := json.Marshal(map[string]any{"type": "error", "payload": map[string]string{"message": "missing message type"}})
			conn.WriteMessage(network.OpText, b)
		default:
			b, _ := json.Marshal(map[string]any{"type": "error", "payload": map[string]string{"message": "unknown message type: " + msgType}})
			conn.WriteMessage(network.OpText, b)
		}
	}
}

func devEventHandler(w http.ResponseWriter, r *http.Request) {
	if os.Getenv("OMNI_TENANT_TOKENS") != "" {
		_, admin, ok := authorizedTenant(r)
		if !ok || !admin {
			http.Error(w, "event injection requires administrator token", 403)
			return
		}
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if os.Getenv("OMNI_ENV") == "production" && os.Getenv("OMNI_DEV_EVENTS") != "1" {
		http.Error(w, "disabled in production", http.StatusForbidden)
		return
	}
	if os.Getenv("OMNI_DEV_EVENTS") == "0" {
		http.Error(w, "disabled", http.StatusForbidden)
		return
	}
	if !writeAuthOK(r) && os.Getenv("OMNI_API_TOKEN") != "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	telemetry.HttpRequests.Add(1)
	r.Body = http.MaxBytesReader(w, r.Body, 5<<20)

	sourceFormat := r.URL.Query().Get("source")
	if sourceFormat == "" {
		sourceFormat = r.Header.Get("X-Event-Format")
	}

	ct := r.Header.Get("Content-Type")
	if sourceFormat == "" && strings.Contains(ct, "octet-stream") {
		http.Error(w, "binary events require ?source=format", 400)
		return
	}

	if sourceFormat != "" && sourceFormat != "json" {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "invalid or oversized event body", 400)
			return
		}
		eventType := r.URL.Query().Get("type")
		if eventType == "" {
			eventType = "event"
		}
		stream.DefaultBroker.PublishEvent(stream.Event{Tenant: eventTenant(r), Type: eventType, SourceFormat: sourceFormat, Payload: body, Time: time.Now()})
		telemetry.EventsPublished.Add(1)
		writeJSON(w, 200, map[string]string{"status": "published"})
		return
	}

	var evt struct {
		Type   string          `json:"type"`
		Data   json.RawMessage `json:"data"`
		Format string          `json:"format"`
		ID     string          `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&evt); err != nil {
		http.Error(w, "Invalid JSON", 400)
		return
	}
	fmtSrc := evt.Format
	if fmtSrc == "" {
		fmtSrc = "json"
	}
	raw := evt.Data
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	stream.DefaultBroker.PublishEvent(stream.Event{Tenant: eventTenant(r), ID: evt.ID, Type: evt.Type, SourceFormat: fmtSrc, Payload: raw, Time: time.Now()})
	telemetry.EventsPublished.Add(1)
	writeJSON(w, 200, map[string]string{"status": "published"})
}
