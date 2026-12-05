package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"omni-schema/internal/registry"
)

func reportTestServer(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("OMNI_ENV", "")
	t.Setenv("OMNI_API_TOKEN", "")
	t.Setenv("OMNI_TENANT_TOKENS", "")
	t.Setenv("REGISTRY_COMPATIBILITY", "")
	registry.Default = registry.NewRegistry()
	return newMux()
}

func TestConversionReportAndDefaultBinary(t *testing.T) {
	handler := reportTestServer(t)
	input := `{"id":42,"name":"Ada"}`
	raw := httptest.NewRecorder()
	handler.ServeHTTP(raw, httptest.NewRequest("POST", "/morph/json/cbor", strings.NewReader(input)))
	if raw.Code != 200 || raw.Header().Get("Content-Type") != "application/cbor" {
		t.Fatal(raw.Code, raw.Body.String())
	}
	wrapped := httptest.NewRecorder()
	handler.ServeHTTP(wrapped, httptest.NewRequest("POST", "/morph/json/cbor?report=true&strict=true", strings.NewReader(input)))
	var body struct {
		Payload  string `json:"payload"`
		Encoding string `json:"encoding"`
		Report   struct {
			Kind    string `json:"kind"`
			Lossy   bool   `json:"lossy"`
			Entries []any  `json:"entries"`
		} `json:"report"`
	}
	if err := json.Unmarshal(wrapped.Body.Bytes(), &body); err != nil {
		t.Fatal(err, wrapped.Body.String())
	}
	payload, err := base64.StdEncoding.DecodeString(body.Payload)
	if err != nil || wrapped.Code != 200 || body.Encoding != "base64" || !bytes.Equal(payload, raw.Body.Bytes()) || body.Report.Lossy || body.Report.Entries == nil {
		t.Fatalf("invalid report envelope: %s", wrapped.Body.String())
	}
}

func TestStrictReportsLossAndRetainsDefault(t *testing.T) {
	handler := reportTestServer(t)
	for _, test := range []struct {
		query string
		want  int
	}{{"", 200}, {"?report=true", 200}, {"?strict=true", 422}, {"?strict=wat", 400}, {"?report=wat", 400}} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", "/morph/json/graphql"+test.query, strings.NewReader(`{"name":"Ada"}`)))
		if w.Code != test.want {
			t.Fatalf("%s got %d: %s", test.query, w.Code, w.Body.String())
		}
		if test.want == 422 && (!strings.Contains(w.Body.String(), `"lossy":true`) || !strings.Contains(w.Body.String(), `"path":"$"`)) {
			t.Fatal("strict failure lacks report")
		}
	}
}

func TestDroppedFieldReport(t *testing.T) {
	handler := reportTestServer(t)
	schema, err := parseSchema("proto", []byte(`syntax="proto3";message User {int32 id=1;}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Default.Register("user", "protobuf", []byte(`syntax="proto3";message User {int32 id=1;}`), schema); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"report=true", "strict=true"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", "/morph/json/protobuf?targetSchema=user&targetType=User&"+query, strings.NewReader(`{"id":1,"private":"value"}`)))
		if query == "strict=true" && w.Code != 422 {
			t.Fatal(w.Code, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), `"value"`) {
			t.Fatalf("report should identify field but not disclose its value: %s", w.Body.String())
		}
	}
}

func TestRegistrationPolicyHTTP(t *testing.T) {
	handler := reportTestServer(t)
	t.Setenv("REGISTRY_COMPATIBILITY", "full")
	for index, proto := range []string{`syntax="proto3";message User {int32 id=1;}`, `syntax="proto3";message User {string id=1;}`} {
		var body bytes.Buffer
		upload := multipart.NewWriter(&body)
		_ = upload.WriteField("name", "user")
		file, err := upload.CreateFormFile("file", "user.proto")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.Write([]byte(proto))
		_ = upload.Close()
		r := httptest.NewRequest("POST", "/system/schema", &body)
		r.Header.Set("Content-Type", upload.FormDataContentType())
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		want := 200
		if index == 1 {
			want = 409
		}
		if w.Code != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
}

func TestOpenAPIContainsEveryRoute(t *testing.T) {
	data, err := os.ReadFile("../../openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		OpenAPI string                                `json:"openapi"`
		Paths   map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	if document.OpenAPI != "3.1.0" {
		t.Fatal("unexpected OpenAPI version")
	}
	for _, path := range []string{"/morph", "/morph/{target}", "/morph/{source}/{target}", "/system/schema", "/system/schema/activate", "/system/schema/deprecate", "/system/schema/diff", "/graphql/subscriptions", "/dev/events", "/healthz", "/readyz", "/metrics"} {
		if len(document.Paths[path]) == 0 {
			t.Fatalf("missing contract for %s", path)
		}
	}
}
