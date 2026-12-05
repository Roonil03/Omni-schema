package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"omni-schema/internal/registry"
	"omni-schema/internal/stream"
)

func dialReviewWebSocket(t *testing.T, serverURL, path, token string) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	addr := strings.TrimPrefix(serverURL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nX-API-Token: %s\r\n\r\n", path, addr, token); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	return conn, reader, response
}

func writeClientReviewFrame(t *testing.T, w io.Writer, opcode byte, payload []byte) {
	t.Helper()
	if len(payload) >= 126 {
		t.Fatal("test helper only supports short client frames")
	}
	mask := [4]byte{1, 2, 3, 4}
	frame := append([]byte{0x80 | opcode, 0x80 | byte(len(payload))}, mask[:]...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	if _, err := w.Write(frame); err != nil {
		t.Fatal(err)
	}
}

func readServerReviewFrame(t *testing.T, r io.Reader) (byte, []byte) {
	t.Helper()
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		t.Fatal(err)
	}
	if head[1]&0x80 != 0 {
		t.Fatal("unexpected masked server frame")
	}
	n := int(head[1] & 0x7f)
	if n == 126 {
		var extended [2]byte
		if _, err := io.ReadFull(r, extended[:]); err != nil {
			t.Fatal(err)
		}
		n = int(binary.BigEndian.Uint16(extended[:]))
	} else if n == 127 {
		t.Fatal("unexpected large server frame")
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		t.Fatal(err)
	}
	return head[0] & 0xf, payload
}

func closeReviewWebSocket(t *testing.T, conn net.Conn, reader *bufio.Reader) {
	t.Helper()
	writeClientReviewFrame(t, conn, 8, []byte{0x03, 0xe8})
	opcode, payload := readServerReviewFrame(t, reader)
	if opcode != 8 || !bytes.Equal(payload, []byte{0x03, 0xe8}) {
		t.Fatalf("expected normal close response, got %d %x", opcode, payload)
	}
	if _, err := reader.ReadByte(); err != io.EOF {
		t.Fatalf("WebSocket TCP connection not closed: %v", err)
	}
}

func TestMissingSubscriptionSchemaReturns404BeforeUpgrade(t *testing.T) {
	handler := reportTestServer(t)
	server := httptest.NewServer(handler)
	defer server.Close()
	_, _, response := dialReviewWebSocket(t, server.URL, "/graphql/subscriptions?schema=missing", "")
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 404 || !bytes.Contains(body, []byte("schema not found")) {
		t.Fatalf("expected HTTP 404 before upgrade, got %d %s %v", response.StatusCode, body, err)
	}
	conn, reader, response := dialReviewWebSocket(t, server.URL, "/graphql/subscriptions", "")
	defer response.Body.Close()
	if response.StatusCode != 101 {
		t.Fatal(response.StatusCode)
	}
	closeReviewWebSocket(t, conn, reader)
}

func TestAuthenticatedSubscriptionScopesEventsWithoutTenantHeader(t *testing.T) {
	handler := reportTestServer(t)
	t.Setenv("OMNI_API_TOKEN", "admin-secret")
	t.Setenv("OMNI_TENANT_TOKENS", `{"tenant-a":"token-a","tenant-b":"token-b"}`)
	t.Setenv("OMNI_DEV_EVENTS", "1")
	previous := stream.DefaultBroker
	stream.DefaultBroker = stream.NewBroker()
	t.Cleanup(func() { stream.DefaultBroker = previous })
	server := httptest.NewServer(handler)
	defer server.Close()
	conn, reader, response := dialReviewWebSocket(t, server.URL, "/graphql/subscriptions?target=json", "token-a")
	defer response.Body.Close()
	if response.StatusCode != 101 {
		t.Fatal(response.StatusCode)
	}
	writeClientReviewFrame(t, conn, 1, []byte(`{"type":"subscribe","id":"1","payload":{"query":"subscription { event { value } }"}}`))
	// The ack is generated after subscription registration on the same socket.
	writeClientReviewFrame(t, conn, 1, []byte(`{"type":"connection_init"}`))
	if opcode, payload := readServerReviewFrame(t, reader); opcode != 1 || !bytes.Contains(payload, []byte("connection_ack")) {
		t.Fatalf("did not register subscription: %d %s", opcode, payload)
	}
	post := func(path, token, tenant string, body io.Reader, want int) {
		t.Helper()
		r := httptest.NewRequest("POST", path, body)
		r.Header.Set("X-API-Token", token)
		if tenant != "" {
			r.Header.Set("X-Tenant-ID", tenant)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("event injection status %d want %d: %s", w.Code, want, w.Body.String())
		}
	}
	post("/dev/events", "token-a", "", strings.NewReader(`{"type":"event","data":{"value":"tenant-cannot-inject"}}`), 403)
	post("/dev/events?tenant=tenant-b", "admin-secret", "", strings.NewReader(`{"id":"repeated","type":"event","data":{"value":"tenant-b"}}`), 200)
	post("/dev/events", "admin-secret", "", strings.NewReader(`{"id":"repeated","type":"event","data":{"value":"unscoped"}}`), 200)
	post("/dev/events?source=cbor&type=event&tenant=tenant-b", "admin-secret", "", bytes.NewReader([]byte{0xa1, 0x65, 'v', 'a', 'l', 'u', 'e', 0x01}), 200)
	post("/dev/events", "admin-secret", "tenant-a", strings.NewReader(`{"id":"repeated","type":"event","data":{"value":"tenant-a"}}`), 200)
	opcode, payload := readServerReviewFrame(t, reader)
	if opcode != 1 || !bytes.Contains(payload, []byte(`"value":"tenant-a"`)) {
		t.Fatalf("wrong tenant delivered: %d %s", opcode, payload)
	}
	closeReviewWebSocket(t, conn, reader)
}

func TestStrictProjectionGraphQLNullabilityAndBoolean(t *testing.T) {
	handler := reportTestServer(t)
	for name, gql := range map[string]string{
		"nullable":    `type Sample { values: [Int] }`,
		"nonnullable": `type Sample { values: [Int!] }`,
		"boolean":     `type Sample { flag: Boolean }`,
	} {
		schema, err := parseSchema("graphql", []byte(gql))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = registry.Default.Register(name, "graphql", []byte(gql), schema); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, query, body string
		status            int
		want              string
	}{
		{"nullable", "&strict=true", `{"values":[7,null,0]}`, 200, `{"values":[7,null,0]}`},
		{"nonnullable", "&strict=true", `{"values":[7,null,0]}`, 400, "schema validation"},
		{"boolean", "&strict=true", `{"flag":0}`, 200, `{"flag":false}`},
		{"boolean", "&strict=true", `{"flag":1}`, 200, `{"flag":true}`},
		{"boolean", "&strict=true", `{"flag":2}`, 422, `\"flag\"`},
		{"boolean", "", `{"flag":2}`, 200, `{"flag":true}`},
	} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("POST", "/morph/json/json?targetSchema="+tc.name+"&targetType=Sample"+tc.query, strings.NewReader(tc.body)))
		if w.Code != tc.status {
			t.Fatalf("%s: got %d (%s), want %d", tc.body, w.Code, w.Body.String(), tc.status)
		}
		body := w.Body.Bytes()
		if tc.status == 200 {
			var compact bytes.Buffer
			if err := json.Compact(&compact, body); err != nil {
				t.Fatal(err)
			}
			body = compact.Bytes()
		}
		if !bytes.Contains(body, []byte(tc.want)) {
			t.Fatalf("expected %q in %s", tc.want, body)
		}
	}
}

func TestStrictRejectsConfidentSourceMismatch(t *testing.T) {
	handler := reportTestServer(t)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest("POST", "/morph/msgpack/json?strict=true", strings.NewReader(`{"a":1}`)))
	if w.Code != 400 || !strings.Contains(w.Body.String(), "declared source format conflicts") {
		t.Fatal(w.Code, w.Body.String())
	}
}
