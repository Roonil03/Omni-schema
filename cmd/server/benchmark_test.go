package main

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"omni-schema/internal/registry"
)

// The handler benchmark excludes network latency and the process rate limiter.
func BenchmarkMorphPayloads(b *testing.B) {
	registry.Default = registry.NewRegistry()
	for _, format := range []string{"json", "cbor", "msgpack", "avro"} {
		for _, size := range []int{32, 4096, 65536} {
			b.Run(fmt.Sprintf("%s/%d", format, size), func(b *testing.B) {
				input := []byte(`{"id":42,"name":"` + strings.Repeat("x", size) + `"}`)
				b.SetBytes(int64(len(input)))
				b.ReportAllocs()
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						request := httptest.NewRequest("POST", "/morph/json/"+format, bytes.NewReader(input))
						response := httptest.NewRecorder()
						morphHandler(response, request)
						if response.Code != 200 {
							b.Errorf("conversion failed: %d", response.Code)
							return
						}
					}
				})
			})
		}
	}
}
