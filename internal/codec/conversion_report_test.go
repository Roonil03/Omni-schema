package codec

import (
	"encoding/json"
	"strings"
	"testing"

	"omni-schema/internal/lexer"
	"omni-schema/internal/uir"
)

func TestDetectionFamilies(t *testing.T) {
	for _, c := range []struct {
		data   string
		format string
	}{{`{"x":1}`, "json"}, {"Obj\x01", "avro"}, {"PAR1", "parquet"}, {"\x89HDF\r\n\x1a\n", "hdf5"}, {"", ""}, {`{"x":1} trailing`, ""}, {"1", ""}} {
		got, err := DetectFormat([]byte(c.data))
		if got != c.format || (err == nil) != (c.format != "") {
			t.Errorf("detect %q: got %q, %v", c.data, got, err)
		}
	}
	if ValidateDetectedFormat("json", []byte("PAR1")) == nil {
		t.Fatal("declared JSON accepted incompatible signature")
	}
	if err := ValidateDetectedFormat("odata", []byte(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := ValidateDetectedFormat("protobuf", []byte{8, 2}); err != nil {
		t.Fatal(err)
	}
}

func TestAnalyzeConversionReportsKnownLoss(t *testing.T) {
	n, err := lexer.ParseJSON([]byte(`[{"id":9223372036854775808,"details":{"x":1},"missing":null}]`))
	if err != nil {
		t.Fatal(err)
	}
	report := &uir.ConversionReport{}
	AnalyzeConversion("json", "parquet", n, n, report)
	if !report.Lossy || report.Kind != uir.ConversionLossy {
		t.Fatal("known columnar limitations not classified as loss")
	}
	expected := map[string]string{"$": "format_limitation", `$[0]["id"]`: "precision", `$[0]["details"]`: "shape", `$[0]["missing"]`: "presence"}
	for _, entry := range report.Entries {
		if expected[entry.Path] == entry.Category {
			delete(expected, entry.Path)
		}
	}
	if len(expected) != 0 {
		t.Fatalf("missing report entries: %v", expected)
	}
	jsonReport, err := json.Marshal(report)
	if err != nil || !strings.Contains(string(jsonReport), `"kind":"lossy"`) {
		t.Fatalf("unexpected JSON serialization: %s, %v", jsonReport, err)
	}
}

func TestAvroEscapedFieldsAndStableSchema(t *testing.T) {
	n, err := lexer.ParseJSON([]byte(`[{"1":1,"_omni_31":"first"},{"_omni_31":"second","1":2}]`))
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateAvro(n)
	if err != nil {
		t.Fatal(err)
	}
	out, err := ParseAvro(b)
	if err != nil {
		t.Fatal(err)
	}
	if out.Children[1].ChildByKey("1").Value != int64(2) || out.Children[1].ChildByKey("_omni_31").Value != "second" {
		t.Fatalf("escaped Avro names failed round trip: %v", out)
	}
}

func FuzzBinaryContainerDecode(f *testing.F) {
	n, _ := lexer.ParseJSON([]byte(`{"id":23,"name":"hello","active":true}`))
	for _, format := range []string{"msgpack", "protobuf", "capnproto", "avro", "parquet", "hdf5"} {
		data, err := EncodePayload(format, n, Options{})
		if err != nil {
			f.Fatal(err)
		}
		f.Add(format, data)
	}
	f.Fuzz(func(t *testing.T, format string, data []byte) {
		if len(data) > 64<<10 {
			t.Skip()
		}
		switch format {
		case "msgpack", "protobuf", "capnproto", "avro", "parquet", "hdf5":
			_, _ = DecodePayload(format, data, Options{})
		}
	})
}
