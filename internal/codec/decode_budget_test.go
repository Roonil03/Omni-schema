package codec

import (
	"encoding/binary"
	"errors"
	"testing"

	"omni-schema/internal/uir"
)

func TestBinaryDecodeBudget(t *testing.T) {
	budget := &binaryDecodeBudget{nodes: 2, bytes: 3, maxDepth: 1}
	if err := budget.visit(1, 2); err != nil {
		t.Fatal(err)
	}
	if err := budget.visit(0, 1); !errors.Is(err, errBinaryDecodeLimit) {
		t.Fatalf("expected node budget error, got %v", err)
	}
	if err := budget.visit(2, 0); !errors.Is(err, errBinaryDecodeLimit) {
		t.Fatalf("expected depth budget error, got %v", err)
	}
	if err := budget.copyBytes(3); err != nil {
		t.Fatal(err)
	}
	if err := budget.copyBytes(1); !errors.Is(err, errBinaryDecodeLimit) {
		t.Fatalf("expected copy budget error, got %v", err)
	}
}

func TestMessagePackDecodeBudgets(t *testing.T) {
	array := uir.NewNode(uir.TypeArray, "", nil)
	array.AddChild(uir.NewNode(uir.TypeInt64, "", int64(1)))
	array.AddChild(uir.NewNode(uir.TypeInt64, "", int64(2)))
	data, err := GenerateMessagePack(array)
	if err != nil {
		t.Fatal(err)
	}
	for _, nodes := range []int{2, 3} {
		_, _, err := parseMessagePackValue("", data, 0, &binaryDecodeBudget{nodes: nodes, maxDepth: 1})
		if nodes == 3 && err != nil {
			t.Fatalf("exact work budget: %v", err)
		}
		if nodes == 2 && !errors.Is(err, errBinaryDecodeLimit) {
			t.Fatalf("expected work limit, got %v", err)
		}
	}
	outer := uir.NewNode(uir.TypeArray, "", nil)
	outer.AddChild(array)
	data, err = GenerateMessagePack(outer)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseMessagePackValue("", data, 0, &binaryDecodeBudget{nodes: 10, maxDepth: 1}); !errors.Is(err, errBinaryDecodeLimit) {
		t.Fatalf("expected nesting limit, got %v", err)
	}
}

func TestMessagePackBoundedContainerLengths(t *testing.T) {
	// Ordinary two-element containers using each supported length width.
	for _, data := range [][]byte{
		{0x92, 1, 2}, {0xdc, 0, 2, 1, 2}, {0xdd, 0, 0, 0, 2, 1, 2},
		{0x81, 0xa1, 'a', 1}, {0xde, 0, 1, 0xa1, 'a', 1}, {0xdf, 0, 0, 0, 1, 0xa1, 'a', 1},
	} {
		if _, err := ParseMessagePack(data); err != nil {
			t.Fatalf("valid container %x: %v", data, err)
		}
		if _, err := ParseMessagePack(data[:len(data)-1]); err == nil {
			t.Fatalf("accepted truncated container %x", data)
		}
	}
}

func TestProtobufDecodeBudgets(t *testing.T) {
	// A message with a nested message containing one integer.
	data := appendLen(1, []byte{0x08, 1})
	for _, tc := range []struct {
		name   string
		budget binaryDecodeBudget
		limit  bool
	}{
		{"exact", binaryDecodeBudget{nodes: 4, maxDepth: 1}, false},
		{"work", binaryDecodeBudget{nodes: 3, maxDepth: 1}, true},
		{"nesting", binaryDecodeBudget{nodes: 4, maxDepth: 0}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := uir.NewNode(uir.TypeMap, "Root", nil)
			err := parseProtobufMessage(data, root, nil, 0, &tc.budget)
			if tc.limit && !errors.Is(err, errBinaryDecodeLimit) {
				t.Fatalf("expected shared budget limit, got %v", err)
			}
			if !tc.limit && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProtobufCopyBudget(t *testing.T) {
	for _, protoType := range []string{"string", "bytes", ""} {
		t.Run(protoType, func(t *testing.T) {
			var schema *uir.Node
			if protoType != "" {
				schema = uir.NewNode(uir.TypeString, "value", nil)
				schema.SetAnnotation("proto_type", protoType)
			}
			for _, available := range []int{4, 5} {
				budget := &binaryDecodeBudget{nodes: 10, bytes: available, maxDepth: 2}
				_, err := decodeLenField("value", []byte("hello"), schema, 0, budget)
				if available == 4 && !errors.Is(err, errBinaryDecodeLimit) {
					t.Fatalf("expected copy limit, got %v", err)
				}
				if available == 5 && err != nil {
					t.Fatalf("exact copy budget: %v", err)
				}
			}
		})
	}
}

func TestProtobufBoundedLength(t *testing.T) {
	data := appendLen(1, []byte("hello"))
	if _, err := ParseProtobuf(data); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseProtobuf(data[:len(data)-1]); err == nil {
		t.Fatal("accepted truncated length-delimited field")
	}
	for _, value := range []uint64{0, 127, 128, ^uint64(0)} {
		data := encodeVarint(value)
		got, n, err := decodeVarint(data)
		if err != nil || got != value || n != len(data) {
			t.Fatalf("varint %d: got %d, %d, %v", value, got, n, err)
		}
	}
}

func TestProtobufSchemaWorkBudget(t *testing.T) {
	field := uir.NewNode(uir.TypeEnum, "status", nil)
	field.SetAnnotation("proto_type", "enum")
	field.AddChild(uir.NewNode(uir.TypeEnum, "Ready", int64(0)))
	field.AddChild(uir.NewNode(uir.TypeEnum, "Done", int64(1)))
	schema := uir.NewNode(uir.TypeMap, "Root", nil)
	schema.AddChild(field)
	root := uir.NewNode(uir.TypeMap, "Root", nil)
	// Root, field lookup, wire field, and two enum candidates need five visits.
	err := parseProtobufMessage([]byte{8, 1}, root, schema, 0, &binaryDecodeBudget{nodes: 4})
	if !errors.Is(err, errBinaryDecodeLimit) {
		t.Fatalf("expected schema work limit, got %v", err)
	}
}

func TestBinaryDecodeCumulativeCopyBudget(t *testing.T) {
	t.Run("protobuf", func(t *testing.T) {
		data := append(appendLen(1, []byte("hello")), appendLen(2, []byte("world"))...)
		root := uir.NewNode(uir.TypeMap, "Root", nil)
		err := parseProtobufMessage(data, root, nil, 0, &binaryDecodeBudget{nodes: 20, bytes: 9, maxDepth: 2})
		if !errors.Is(err, errBinaryDecodeLimit) {
			t.Fatalf("expected cumulative copy limit, got %v", err)
		}
	})
	t.Run("capnproto", func(t *testing.T) {
		root := uir.NewNode(uir.TypeMap, "Root", nil)
		root.AddChild(uir.NewNode(uir.TypeString, "first", "hello"))
		root.AddChild(uir.NewNode(uir.TypeString, "second", "world"))
		data, err := GenerateCapnProto(root)
		if err != nil {
			t.Fatal(err)
		}
		_, err = decodeCapnpStruct(data[8:], 0, nil, 0, &binaryDecodeBudget{nodes: 10, bytes: 11, maxDepth: 2})
		if !errors.Is(err, errBinaryDecodeLimit) {
			t.Fatalf("expected cumulative copy limit, got %v", err)
		}
	})
}

func TestCapnpCopyAndWorkBudgets(t *testing.T) {
	root := uir.NewNode(uir.TypeMap, "Root", nil)
	root.AddChild(uir.NewNode(uir.TypeString, "value", "hello"))
	data, err := GenerateCapnProto(root)
	if err != nil {
		t.Fatal(err)
	}
	segment := data[8:]
	for _, tc := range []struct {
		name   string
		budget binaryDecodeBudget
		limit  bool
	}{
		{"exact", binaryDecodeBudget{nodes: 2, bytes: 6, maxDepth: 1}, false},
		{"work", binaryDecodeBudget{nodes: 1, bytes: 6, maxDepth: 1}, true},
		{"copy", binaryDecodeBudget{nodes: 2, bytes: 5, maxDepth: 1}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeCapnpStruct(segment, 0, nil, 0, &tc.budget)
			if tc.limit && !errors.Is(err, errBinaryDecodeLimit) {
				t.Fatalf("expected budget limit, got %v", err)
			}
			if !tc.limit && err != nil {
				t.Fatal(err)
			}
		})
	}
	if _, err := ParseCapnProto(data[:len(data)-1]); err == nil {
		t.Fatal("accepted truncated segment")
	}
}

func TestCapnpNestedStructBudgetAndOffsets(t *testing.T) {
	// Root has one struct pointer. The nested struct has one integer data word,
	// separated from its pointer by one padding word.
	segment := make([]byte, 32)
	binary.LittleEndian.PutUint64(segment[0:], uint64(1)<<48)
	binary.LittleEndian.PutUint64(segment[8:], uint64(1)<<2|uint64(1)<<32)
	binary.LittleEndian.PutUint64(segment[24:], 42)
	for _, depth := range []int{0, 1} {
		root, err := decodeCapnpStruct(segment, 0, nil, 0, &binaryDecodeBudget{nodes: 4, maxDepth: depth})
		if depth == 0 {
			if !errors.Is(err, errBinaryDecodeLimit) {
				t.Fatalf("expected nesting limit, got %v", err)
			}
		} else if err != nil || len(root.Children) != 1 || len(root.Children[0].Children) != 1 || root.Children[0].Children[0].Value != int64(42) {
			t.Fatalf("nested struct: root=%+v, err=%v", root, err)
		}
	}
}
