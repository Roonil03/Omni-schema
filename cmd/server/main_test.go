package main

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"omni-schema/internal/registry"
)

func TestSystemSchemaHandler(t *testing.T) {
	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)

	writer.WriteField("name", "test_schema")
	part, _ := writer.CreateFormFile("file", "test.graphql")
	part.Write([]byte(`type User { id: Int! name: String! }`))
	writer.Close()

	req := httptest.NewRequest("POST", "/system/schema", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	rr := httptest.NewRecorder()
	schemaHandler(rr, req)

	if status := rr.Code; status != http.StatusOK {
		t.Errorf("handler returned wrong status code: got %v want %v", status, http.StatusOK)
	}

	if !bytes.Contains(rr.Body.Bytes(), []byte("registered")) {
		t.Errorf("handler returned unexpected body: got %v", rr.Body.String())
	}
}

func TestSystemSchemaUploadLengthLimit(t *testing.T) {
	t.Setenv("OMNI_API_TOKEN", "")
	req := httptest.NewRequest(http.MethodPost, "/system/schema", nil)
	req.ContentLength = maxSchemaUploadBytes + 1
	rr := httptest.NewRecorder()

	schemaHandler(rr, req)

	if rr.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got status %d, want %d", rr.Code, http.StatusRequestEntityTooLarge)
	}
}

func schemaUploadFixture(t *testing.T, name, filename, content string) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if name != "" {
		if err := writer.WriteField("name", name); err != nil {
			t.Fatal(err)
		}
	}
	if filename != "" {
		part, err := writer.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(part, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes(), writer.FormDataContentType()
}

func TestSystemSchemaUploadOversizedFile(t *testing.T) {
	t.Setenv("OMNI_API_TOKEN", "")
	body, contentType := schemaUploadFixture(t, "oversized", "large.graphql", strings.Repeat("x", maxSchemaUploadBytes))
	for _, unknownLength := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodPost, "/system/schema", bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		if unknownLength {
			req.ContentLength = -1
		}
		rr := httptest.NewRecorder()
		schemaHandler(rr, req)
		if rr.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("unknown length %t: got %d, want 413: %s", unknownLength, rr.Code, rr.Body.String())
		}
	}
}

func TestSystemSchemaUploadWholeBodyLimit(t *testing.T) {
	t.Setenv("OMNI_API_TOKEN", "")
	previous := registry.Default
	registry.Default = registry.NewRegistry()
	t.Cleanup(func() { registry.Default = previous })
	body, contentType := schemaUploadFixture(t, "boundary", "user.graphql", "type User { id: Int! }")
	// A valid MIME epilogue is ignored by multipart parsing, but still counts
	// toward the request limit, including when Content-Length is unavailable.
	padding := strings.Repeat("x", maxSchemaUploadBytes-len(body)+1)
	for _, unknownLength := range []bool{false, true} {
		for _, extra := range []int{0, 1} {
			req := httptest.NewRequest(http.MethodPost, "/system/schema", io.MultiReader(
				bytes.NewReader(body), strings.NewReader(padding[:len(padding)-1+extra]),
			))
			req.Header.Set("Content-Type", contentType)
			if !unknownLength {
				req.ContentLength = int64(maxSchemaUploadBytes + extra)
			}
			rr := httptest.NewRecorder()
			schemaHandler(rr, req)
			want := http.StatusOK
			if extra != 0 {
				want = http.StatusRequestEntityTooLarge
			}
			if rr.Code != want {
				t.Fatalf("unknown length %t, extra %d: got %d, want %d: %s", unknownLength, extra, rr.Code, want, rr.Body.String())
			}
		}
	}
}

func TestSystemSchemaUploadStatuses(t *testing.T) {
	t.Setenv("OMNI_API_TOKEN", "")
	previous := registry.Default
	registry.Default = registry.NewRegistry()
	t.Cleanup(func() { registry.Default = previous })
	for _, tc := range []struct {
		name        string
		filename    string
		content     string
		wantStatus  int
		wantMessage string
	}{
		{"missing file", "", "", http.StatusBadRequest, "Missing file"},
		{"unsupported format", "user.unsupported", "anything", http.StatusUnprocessableEntity, "Unsupported schema format"},
		{"successful registration", "user.graphql", "type User { id: Int! }", http.StatusOK, "registered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body, contentType := schemaUploadFixture(t, "", tc.filename, tc.content)
			req := httptest.NewRequest(http.MethodPost, "/system/schema", bytes.NewReader(body))
			req.Header.Set("Content-Type", contentType)
			rr := httptest.NewRecorder()
			schemaHandler(rr, req)
			if rr.Code != tc.wantStatus || !strings.Contains(rr.Body.String(), tc.wantMessage) {
				t.Fatalf("got %d: %s", rr.Code, rr.Body.String())
			}
			if tc.wantStatus == http.StatusOK {
				var response struct{ Name string }
				if err := json.Unmarshal(rr.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				if response.Name != "default" || len(registry.Default.List("default")) != 1 {
					t.Fatalf("default schema was not registered: %+v", response)
				}
			}
		})
	}
	malformed := httptest.NewRequest(http.MethodPost, "/system/schema", strings.NewReader("invalid"))
	malformed.Header.Set("Content-Type", "multipart/form-data; boundary=missing")
	rr := httptest.NewRecorder()
	schemaHandler(rr, malformed)
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("malformed upload: got %d, want 400", rr.Code)
	}
}

func TestSystemSchemaUploadCleansMultipartFiles(t *testing.T) {
	t.Setenv("OMNI_API_TOKEN", "")
	previous := registry.Default
	registry.Default = registry.NewRegistry()
	t.Cleanup(func() { registry.Default = previous })
	for _, filename := range []string{"user.graphql", "user.unsupported"} {
		body, contentType := schemaUploadFixture(t, "cleanup", filename, "type User { id: Int! }")
		req := httptest.NewRequest(http.MethodPost, "/system/schema", bytes.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		// Simulate a form that middleware already parsed with a small memory
		// threshold so cleanup can be verified without a huge fixture.
		if err := req.ParseMultipartForm(1); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { req.MultipartForm.RemoveAll() })
		file, err := req.MultipartForm.File["file"][0].Open()
		if err != nil {
			t.Fatal(err)
		}
		diskFile, ok := file.(*os.File)
		if !ok {
			file.Close()
			t.Fatal("fixture did not spill to disk")
		}
		path := diskFile.Name()
		file.Close()
		rr := httptest.NewRecorder()
		schemaHandler(rr, req)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("temporary multipart file remains after status %d: %v", rr.Code, err)
		}
	}
}

func TestMorphHandler(t *testing.T) {
	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)

	part, _ := writer.CreateFormFile("file", "data.json")
	part.Write([]byte(`{"user": {"id": 1, "name": "Alice"}}`))
	writer.Close()

	req := httptest.NewRequest("POST", "/morph/json/graphql", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	rr := httptest.NewRecorder()
	morphHandler(rr, req)

	if status := rr.Code; status != http.StatusOK {
		t.Errorf("handler returned wrong status code: got %v want %v", status, http.StatusOK)
	}

	if !bytes.Contains(rr.Body.Bytes(), []byte("type Root")) {
		t.Errorf("expected generated GraphQL to contain 'type Root', got %v", rr.Body.String())
	}
}

// TestSchemaAwareMorph verifies that when a schema is registered and referenced via
// ?schema=name, only the fields declared in the schema appear in the output and
// extra data fields are dropped (projection semantics).
func TestSchemaAwareMorph(t *testing.T) {
	// Reset registry to avoid cross-test pollution.
	registry.Default = registry.NewRegistry()

	// Step 1: Register a schema that only declares "id" and "name".
	schemaBody := new(bytes.Buffer)
	schemaWriter := multipart.NewWriter(schemaBody)
	schemaWriter.WriteField("name", "user_schema")
	schemaPart, _ := schemaWriter.CreateFormFile("file", "user.graphql")
	schemaPart.Write([]byte(`type User { id: Int! name: String! }`))
	schemaWriter.Close()

	schemaReq := httptest.NewRequest("POST", "/system/schema", schemaBody)
	schemaReq.Header.Set("Content-Type", schemaWriter.FormDataContentType())
	schemaRR := httptest.NewRecorder()
	schemaHandler(schemaRR, schemaReq)

	if schemaRR.Code != http.StatusOK {
		t.Fatalf("schema registration failed: %s", schemaRR.Body.String())
	}

	// Extract the version from the response.
	var regResp map[string]any
	json.Unmarshal(schemaRR.Body.Bytes(), &regResp)
	t.Logf("Registered schema: %v", regResp)

	// Step 2: Morph a JSON payload that has EXTRA fields ("email", "role")
	// with ?schema=user_schema. The extra fields should be dropped.
	morphBody := new(bytes.Buffer)
	morphWriter := multipart.NewWriter(morphBody)
	morphPart, _ := morphWriter.CreateFormFile("file", "data.json")
	morphPart.Write([]byte(`{"id": 42, "name": "Bob", "email": "bob@test.com", "role": "admin"}`))
	morphWriter.Close()

	morphReq := httptest.NewRequest("POST", "/morph/json/graphql?schema=user_schema", morphBody)
	morphReq.Header.Set("Content-Type", morphWriter.FormDataContentType())
	morphRR := httptest.NewRecorder()
	morphHandler(morphRR, morphReq)

	if morphRR.Code != http.StatusOK {
		t.Fatalf("morph handler returned %d: %s", morphRR.Code, morphRR.Body.String())
	}

	output := morphRR.Body.String()
	t.Logf("Schema-aware morph output:\n%s", output)

	// The output should contain "id" and "name" (from the schema).
	if !strings.Contains(output, "id:") {
		t.Errorf("expected output to contain 'id' field from schema, got:\n%s", output)
	}
	if !strings.Contains(output, "name:") {
		t.Errorf("expected output to contain 'name' field from schema, got:\n%s", output)
	}

	// The output should NOT contain "email" or "role" (not in schema).
	if strings.Contains(output, "email") {
		t.Errorf("expected output to NOT contain 'email' (not in schema), got:\n%s", output)
	}
	if strings.Contains(output, "role") {
		t.Errorf("expected output to NOT contain 'role' (not in schema), got:\n%s", output)
	}
}

// TestNestedJSONGraphQLGeneration verifies that deeply nested JSON produces valid
// flat GraphQL SDL with separate named type definitions rather than inline braces.
func TestNestedJSONGraphQLGeneration(t *testing.T) {
	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)

	part, _ := writer.CreateFormFile("file", "nested.json")
	part.Write([]byte(`{
		"user": {
			"name": "Alice",
			"address": {
				"city": "London",
				"country": "UK"
			}
		},
		"active": true
	}`))
	writer.Close()

	req := httptest.NewRequest("POST", "/morph/json/graphql", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	rr := httptest.NewRecorder()
	morphHandler(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("handler returned %d: %s", rr.Code, rr.Body.String())
	}

	output := rr.Body.String()
	t.Logf("Nested JSON output:\n%s", output)

	// Must contain "type Root" as the top-level type.
	if !strings.Contains(output, "type Root") {
		t.Errorf("expected 'type Root' in output:\n%s", output)
	}

	// Must NOT contain inline braces like "user: {" — that would be invalid SDL.
	if strings.Contains(output, ": {") {
		t.Errorf("output contains inline braces '{ }' which is invalid GraphQL SDL:\n%s", output)
	}

	// Each "type" keyword should be at the start of a type definition block.
	typeCount := strings.Count(output, "type ")
	if typeCount < 3 {
		t.Errorf("expected at least 3 type definitions (Root, Root_User, Root_User_Address), got %d in:\n%s", typeCount, output)
	}

	// Verify the nested types are named deterministically.
	if !strings.Contains(output, "Root_User") {
		t.Errorf("expected named type 'Root_User' for nested user object:\n%s", output)
	}
}

// TestSchemaAwareMorphMissingSchema verifies that requesting a non-existent schema
// returns a 404.
func TestSchemaAwareMorphMissingSchema(t *testing.T) {
	registry.Default = registry.NewRegistry()

	body := new(bytes.Buffer)
	writer := multipart.NewWriter(body)
	part, _ := writer.CreateFormFile("file", "data.json")
	part.Write([]byte(`{"id": 1}`))
	writer.Close()

	req := httptest.NewRequest("POST", "/morph/json/graphql?schema=nonexistent", body)
	req.Header.Set("Content-Type", writer.FormDataContentType())

	rr := httptest.NewRecorder()
	morphHandler(rr, req)

	if rr.Code != http.StatusNotFound {
		t.Errorf("expected 404 for missing schema, got %d: %s", rr.Code, rr.Body.String())
	}
}
