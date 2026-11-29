package codec

import (
	"bytes"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"omni-schema/internal/uir"
)

var columnarEncoders = map[string]func(*uir.Node) ([]byte, error){
	"parquet": GenerateParquet,
	"hdf5":    GenerateHDF5,
}

func TestColumnarEncodingFieldLimit(t *testing.T) {
	row := uir.NewNode(uir.TypeMap, "record", nil)
	for i := 0; i < maxColumnarFields; i++ {
		row.AddChild(uir.NewNode(uir.TypeBoolean, "field"+strconv.Itoa(i), true))
	}
	for name, encode := range columnarEncoders {
		t.Run(name, func(t *testing.T) {
			if _, err := encode(row); err != nil {
				t.Fatalf("at field limit: %v", err)
			}
			tooMany := *row
			tooMany.Children = append(append([]*uir.Node(nil), row.Children...), uir.NewNode(uir.TypeBoolean, "extra", true))
			if _, err := encode(&tooMany); err == nil {
				t.Fatal("encoder accepted more than the configured field limit")
			}
		})
	}
}

func TestColumnarEncodingRowAndCellLimits(t *testing.T) {
	emptyRow := uir.NewNode(uir.TypeMap, "", nil)
	rows := make([]*uir.Node, maxColumnarRows+1)
	for i := range rows {
		rows[i] = emptyRow
	}
	wideRow := uir.NewNode(uir.TypeMap, "", nil)
	const fields = 1024
	for i := 0; i < fields; i++ {
		wideRow.AddChild(uir.NewNode(uir.TypeBoolean, "field"+strconv.Itoa(i), true))
	}
	cellRows := make([]*uir.Node, maxColumnarCells/fields+1)
	for i := range cellRows {
		cellRows[i] = wideRow
	}
	for name, encode := range columnarEncoders {
		t.Run(name, func(t *testing.T) {
			root := uir.NewNode(uir.TypeArray, "", nil)
			root.Children = rows[:maxColumnarRows]
			if _, err := encode(root); err != nil {
				t.Fatalf("at row limit: %v", err)
			}
			root.Children = rows
			if _, err := encode(root); err == nil {
				t.Fatal("encoder accepted more than the configured row limit")
			}
			root.Children = cellRows[:len(cellRows)-1]
			if data, err := encode(root); err != nil {
				t.Fatalf("at cell limit: %v", err)
			} else if len(data) > maxColumnarOutputBytes {
				t.Fatalf("encoded %d bytes, exceeding output limit", len(data))
			}
			root.Children = cellRows
			if _, err := encode(root); err == nil {
				t.Fatal("encoder accepted more than the configured cell limit")
			}
		})
	}
}

func TestColumnarEncodingNameAndOutputLimits(t *testing.T) {
	for name, encode := range columnarEncoders {
		t.Run(name, func(t *testing.T) {
			row := uir.NewNode(uir.TypeMap, "", nil)
			field := uir.NewNode(uir.TypeString, strings.Repeat("n", math.MaxUint16), "value")
			row.AddChild(field)
			if _, err := encode(row); err != nil {
				t.Fatalf("at field-name limit: %v", err)
			}
			field.Key += "n"
			if _, err := encode(row); err == nil {
				t.Fatal("encoder accepted a field name too long for its length prefix")
			}
			field.Key = "value"
			for _, value := range []any{strings.Repeat("s", maxColumnarOutputBytes), make([]byte, maxColumnarOutputBytes)} {
				field.Value = value
				field.Type = uir.TypeString
				if _, ok := value.([]byte); ok {
					field.Type = uir.TypeBytes
				}
				if data, err := encode(row); err == nil || data != nil {
					t.Fatalf("over output limit: got %d bytes, error %v", len(data), err)
				}
			}
		})
	}
}

func TestCollectColumnarFieldsOrderAndFirstMatch(t *testing.T) {
	schema := uir.NewNode(uir.TypeMap, "record", nil)
	schema.AddChild(uir.NewNode(uir.TypeString, "schema", nil))
	schema.AddChild(uir.NewNode(uir.TypeInt32, "id", nil))
	// Duplicate schema names retain their positions and the last declared type.
	schema.AddChild(uir.NewNode(uir.TypeInt64, "id", nil))
	first := uir.NewNode(uir.TypeMap, "", nil)
	first.AddChild(uir.NewNode(uir.TypeBoolean, "extra", true))
	first.AddChild(uir.NewNode(uir.TypeInt64, "id", int64(7)))
	first.AddChild(uir.NewNode(uir.TypeInt64, "id", int64(99)))
	second := uir.NewNode(uir.TypeMap, "", nil)
	second.AddChild(uir.NewNode(uir.TypeString, "later", "present"))
	fields, _, err := collectColumnarFields([]*uir.Node{first, second}, schema, parquetTypeOf)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, field := range fields {
		names = append(names, field.name)
	}
	if want := []string{"schema", "id", "id", "extra", "later"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("field order = %v, want %v", names, want)
	}
	for _, index := range []int{1, 2} {
		if fields[index].kind != parquetInt64 || fields[index].values[0] != first.Children[1] || fields[index].values[1] != nil {
			t.Fatalf("duplicate schema field lost its type, first match, or missing value: %+v", fields[index])
		}
	}
	if fields[0].values[0] != nil || fields[0].values[1] != nil {
		t.Fatal("missing schema field should retain empty cells")
	}
}

func TestColumnarOrderedSparseRoundTrip(t *testing.T) {
	root := uir.NewNode(uir.TypeArray, "", nil)
	first := uir.NewNode(uir.TypeMap, "", nil)
	first.AddChild(uir.NewNode(uir.TypeInt64, "id", int64(7)))
	first.AddChild(uir.NewNode(uir.TypeString, "name", "Ada"))
	first.AddChild(uir.NewNode(uir.TypeInt64, "id", int64(99)))
	second := uir.NewNode(uir.TypeMap, "", nil)
	second.AddChild(uir.NewNode(uir.TypeBoolean, "active", true))
	root.AddChild(first)
	root.AddChild(second)
	for name, encode := range columnarEncoders {
		t.Run(name, func(t *testing.T) {
			data, err := encode(root)
			if err != nil {
				t.Fatal(err)
			}
			parse := ParseParquet
			if name == "hdf5" {
				parse = ParseHDF5
			}
			out, err := parse(data)
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Children) != 2 {
				t.Fatalf("got %d rows, want 2", len(out.Children))
			}
			for i, row := range out.Children {
				var names []string
				var values []any
				for _, field := range row.Children {
					names = append(names, field.Key)
					values = append(values, field.Value)
				}
				if want := []string{"id", "name", "active"}; !reflect.DeepEqual(names, want) {
					t.Fatalf("row %d order = %v, want %v", i, names, want)
				}
				want := [][]any{{int64(7), "Ada", false}, {int64(0), "", true}}[i]
				if !reflect.DeepEqual(values, want) {
					t.Fatalf("row %d values = %v, want %v", i, values, want)
				}
			}
		})
	}
}

func TestColumnarVariableValueBudget(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(*bytes.Buffer, any, *int) error
		value any
	}{
		{"parquet string", func(b *bytes.Buffer, v any, n *int) error { return writePlain(b, parquetByteArray, v, n) }, "abc"},
		{"parquet bytes", func(b *bytes.Buffer, v any, n *int) error { return writePlain(b, parquetByteArray, v, n) }, []byte("abc")},
		{"hdf5 string", func(b *bytes.Buffer, v any, n *int) error { return writeHDF5Value(b, 5, v, n) }, "abc"},
		{"hdf5 bytes", func(b *bytes.Buffer, v any, n *int) error { return writeHDF5Value(b, 4, v, n) }, []byte("abc")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			remaining := 3
			if err := tc.write(&buf, tc.value, &remaining); err != nil {
				t.Fatal(err)
			}
			if remaining != 0 || !bytes.Equal(buf.Bytes(), []byte{3, 0, 0, 0, 'a', 'b', 'c'}) {
				t.Fatalf("unexpected boundary output %v, remaining %d", buf.Bytes(), remaining)
			}
			buf.Reset()
			remaining = 2
			if err := tc.write(&buf, tc.value, &remaining); err == nil || buf.Len() != 0 || remaining != 2 {
				t.Fatalf("insufficient budget wrote %d bytes, remaining %d, error %v", buf.Len(), remaining, err)
			}
		})
	}
}

func TestColumnarNilEntries(t *testing.T) {
	for name, encode := range columnarEncoders {
		t.Run(name, func(t *testing.T) {
			for _, node := range []*uir.Node{
				{Type: uir.TypeArray, Children: []*uir.Node{nil}},
				{Type: uir.TypeMap, Key: "Root", Children: []*uir.Node{nil}},
			} {
				if _, err := encode(node); err == nil {
					t.Fatal("encoder accepted a nil row or field")
				}
			}
			if _, err := encode(nil); err != nil {
				t.Fatalf("empty input: %v", err)
			}
		})
	}
}
