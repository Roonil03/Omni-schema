package codec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"unicode/utf8"
)

// DetectFormat identifies signed containers and complete JSON documents. Bare
// binary encodings do not have unique signatures; they require an explicit hint.
// Detection identifies a family, not conformance with its file specification.
func DetectFormat(data []byte) (string, error) {
	switch {
	case bytes.HasPrefix(data, []byte("Obj\x01")):
		return "avro", nil
	case bytes.HasPrefix(data, []byte(parquetMagic)):
		return "parquet", nil
	case bytes.HasPrefix(data, hdf5Signature):
		return "hdf5", nil
	case utf8.Valid(data) && json.Valid(data):
		trimmed := bytes.TrimSpace(data)
		// Single scalar bytes can also be complete CBOR or MessagePack documents.
		if len(trimmed) > 1 || trimmed[0] == '"' {
			return "json", nil
		}
	}
	return "", fmt.Errorf("cannot detect format unambiguously; specify source explicitly")
}

// ValidateDetectedFormat detects conflicting signatures but leaves ambiguous
// data to the declared decoder. JSON envelopes overlap with GraphQL and OData.
func ValidateDetectedFormat(declared string, data []byte) error {
	declared = NormalizeFormat(declared)
	detected, err := DetectFormat(data)
	if err != nil || detected == declared {
		return nil
	}
	if detected == "json" && (declared == "graphql" || declared == "odata") {
		return nil
	}
	return fmt.Errorf("declared source %q conflicts with detected %q payload", declared, detected)
}
