package interop

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"omni-schema/internal/codec"
	"omni-schema/internal/lexer"
	"omni-schema/internal/lower"
	"omni-schema/internal/uir"
)

func record(id, delta int64, label string, active bool, value float64, blob []byte) *uir.Node {
	n := uir.NewNode(uir.TypeMap, "Record", nil)
	blobNode := uir.NewNode(uir.TypeBytes, "blob", blob)
	if blob == nil {
		blobNode = uir.NewNode(uir.TypeNull, "blob", nil)
	}
	for _, c := range []*uir.Node{
		uir.NewNode(uir.TypeInt64, "id", id), uir.NewNode(uir.TypeInt64, "delta", delta),
		uir.NewNode(uir.TypeString, "label", label), uir.NewNode(uir.TypeBoolean, "active", active),
		uir.NewNode(uir.TypeFloat64, "value", value), blobNode,
	} {
		n.AddChild(c)
	}
	return n
}

func assertRecord(t *testing.T, got, want *uir.Node) {
	t.Helper()
	if got == nil || len(got.Children) != len(want.Children) {
		t.Fatalf("unexpected record shape: %v", got)
	}
	for _, c := range want.Children {
		g := got.ChildByKey(c.Key)
		if c.Type == uir.TypeBytes && g != nil && g.Type == uir.TypeBytes && bytes.Equal(g.Value.([]byte), c.Value.([]byte)) {
			continue
		}
		if g == nil || !reflect.DeepEqual(g.Value, c.Value) {
			t.Fatalf("field %s: got %v, want %v", c.Key, g, c.Value)
		}
	}
}

func TestExternalInterop(t *testing.T) {
	dir := os.Getenv("OMNI_INTEROP_DIR")
	if dir == "" {
		t.Skip("run tests/interop/run.py to generate independent fixtures")
	}
	read := func(name string) []byte {
		t.Helper()
		b, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	write := func(name string, b []byte) {
		t.Helper()
		if e := os.WriteFile(filepath.Join(dir, name), b, 0600); e != nil {
			t.Fatal(e)
		}
	}
	first := record(math.MaxInt64, math.MinInt64, "नमस्ते 世界", true, 1.25, []byte{0, 255})
	second := record(math.MinInt64, math.MaxInt64, "", false, -3.5, []byte{})
	third := record(0, 0, "null blob", false, 0, nil)
	schemaFile, err := os.ReadFile("record.proto")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := (&lexer.ProtoLexer{}).Parse(string(schemaFile))
	if err != nil {
		t.Fatal(err)
	}
	schema := lower.LowerProtobuf(doc)
	opts := codec.Options{Schema: schema, TypeName: "Record", RequireType: true}
	t.Run("protobuf external to Omni", func(t *testing.T) {
		got, err := codec.DecodePayload("protobuf", read("external.pb"), opts)
		if err != nil {
			t.Fatal(err)
		}
		assertRecord(t, got, first)
	})
	t.Run("protobuf Omni to external", func(t *testing.T) {
		projected, err := uir.Project(first, schema.FindNamedType("Record"))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := codec.EncodePayload("protobuf", projected, opts)
		if err != nil {
			t.Fatal(err)
		}
		write("omni.pb", raw)
		if !bytes.Equal(raw, read("external.pb")) {
			t.Log("wire ordering differs; external reader validates semantics")
		}
	})
	t.Run("protobuf external default values omitted", func(t *testing.T) {
		got, err := codec.DecodePayload("protobuf", read("external_defaults.pb"), opts)
		if err != nil {
			t.Fatal(err)
		}
		want := uir.NewNode(uir.TypeMap, "Record", nil)
		for _, k := range []string{"id", "delta", "value"} {
			want.AddChild(second.ChildByKey(k).CloneShallow())
		}
		assertRecord(t, got, want)
	})
	t.Run("protobuf Omni default values to external", func(t *testing.T) {
		projected, err := uir.Project(second, schema.FindNamedType("Record"))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := codec.EncodePayload("protobuf", projected, opts)
		if err != nil {
			t.Fatal(err)
		}
		write("omni_defaults.pb", raw)
	})
	t.Run("avro external to Omni", func(t *testing.T) {
		got, err := codec.ParseAvro(read("external.avro"))
		if err != nil {
			t.Fatal(err)
		}
		if got.Type != uir.TypeArray || len(got.Children) != 3 {
			t.Fatal("expected three records")
		}
		assertRecord(t, got.Children[0], first)
		assertRecord(t, got.Children[1], second)
		assertRecord(t, got.Children[2], third)
	})
	rows := uir.NewNode(uir.TypeArray, "Root", nil)
	rows.AddChild(first)
	rows.AddChild(second)
	rows.AddChild(third)
	t.Run("avro Omni to external", func(t *testing.T) {
		b, err := codec.GenerateAvro(rows)
		if err != nil {
			t.Fatal(err)
		}
		write("omni.avro", b)
	})
	for _, c := range []struct{ format, ext string }{{"parquet", "parquet"}, {"hdf5", "h5"}} {
		t.Run(c.format+" expected external rejection", func(t *testing.T) {
			if _, err := codec.DecodePayload(c.format, read("external."+c.ext), codec.Options{}); err == nil {
				t.Fatalf("standard %s unexpectedly accepted; update conformance expectations", c.format)
			}
			b, err := codec.EncodePayload(c.format, rows, codec.Options{})
			if err != nil {
				t.Fatal(err)
			}
			write("omni."+c.ext, b)
		})
	}
}
