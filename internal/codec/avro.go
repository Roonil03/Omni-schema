package codec

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"omni-schema/internal/uir"
)

// Avro Object Container File (null codec) subset.
// Magic Obj\x01, metadata map containing avro.schema + avro.codec=null,
// 16-byte sync, then one or more data blocks of binary-encoded records.

func GenerateAvro(n *uir.Node) ([]byte, error) {
	return GenerateAvroWithOptions(n, Options{})
}

func GenerateAvroWithOptions(n *uir.Node, opts Options) ([]byte, error) {
	records := parquetRows(n)
	typeSchema := requireType(opts, nil)
	schemaJSON := avroSchemaJSON(typeSchema, records)
	var rawSchema any
	if err := json.Unmarshal([]byte(schemaJSON), &rawSchema); err != nil {
		return nil, err
	}
	fields, err := parseAvroFields(rawSchema)
	if err != nil {
		return nil, err
	}
	if len(records) > maxBinaryDecodeNodes || (len(fields)+1)*len(records) > maxBinaryDecodeNodes {
		return nil, errBinaryDecodeLimit
	}
	syncMarker := []byte("omni-schema-sync") // 16 bytes

	var buf bytes.Buffer
	buf.WriteString("Obj\x01")
	writeAvroMap(&buf, map[string][]byte{
		"avro.schema": []byte(schemaJSON),
		"avro.codec":  []byte("null"),
	})
	buf.Write(syncMarker)

	var block bytes.Buffer
	for _, rec := range records {
		if err := encodeAvroRecord(&block, rec, fields); err != nil {
			return nil, err
		}
		if block.Len() > maxBinaryDecodeBytes {
			return nil, errBinaryDecodeLimit
		}
	}
	if len(records) == 0 {
		return buf.Bytes(), nil
	}
	writeAvroLong(&buf, int64(len(records)))
	writeAvroLong(&buf, int64(block.Len()))
	buf.Write(block.Bytes())
	buf.Write(syncMarker)
	return buf.Bytes(), nil
}

func ParseAvro(data []byte) (*uir.Node, error) {
	return ParseAvroWithOptions(data, Options{})
}

func ParseAvroWithOptions(data []byte, opts Options) (*uir.Node, error) {
	if len(data) > maxBinaryDecodeBytes {
		return nil, errBinaryDecodeLimit
	}
	if len(data) < 4 || string(data[:4]) != "Obj\x01" {
		return nil, fmt.Errorf("invalid Avro magic bytes")
	}
	rest := data[4:]
	meta, rest, err := readAvroMap(rest)
	if err != nil {
		return nil, err
	}
	if len(rest) < 16 {
		return nil, fmt.Errorf("truncated avro sync marker")
	}
	sync := rest[:16]
	rest = rest[16:]

	if c := string(meta["avro.codec"]); c != "" && c != "null" {
		return nil, fmt.Errorf("unsupported Avro codec %q", c)
	}
	var schema any
	if err := json.Unmarshal(meta["avro.schema"], &schema); err != nil {
		return nil, fmt.Errorf("invalid avro.schema: %w", err)
	}
	fields, err := parseAvroFields(schema)
	if err != nil {
		return nil, err
	}
	budget := newBinaryDecodeBudget()

	root := uir.NewNode(uir.TypeArray, "Root", nil)
	for len(rest) > 0 {
		count, n, err := readAvroLong(rest)
		if err != nil {
			return nil, err
		}
		rest = rest[n:]
		size, n, err := readAvroLong(rest)
		if err != nil {
			return nil, err
		}
		rest = rest[n:]
		if count <= 0 || count > int64(maxBinaryDecodeNodes) || count > int64(budget.nodes)/(int64(len(fields))+1) {
			return nil, fmt.Errorf("invalid or excessive avro block count")
		}
		if err := budget.visit(0, int(count)*(len(fields)+1)); err != nil {
			return nil, err
		}
		if size < 0 || size > int64(len(rest)) {
			return nil, fmt.Errorf("truncated avro block")
		}
		block := rest[:size]
		rest = rest[size:]
		for i := int64(0); i < count; i++ {
			rec, rem, err := decodeAvroValue(block, fields)
			if err != nil {
				return nil, err
			}
			block = rem
			if rec != nil {
				root.AddChild(rec)
			}
		}
		if len(block) != 0 {
			return nil, fmt.Errorf("avro block contains trailing record bytes")
		}
		if len(rest) < 16 || !bytes.Equal(rest[:16], sync) {
			return nil, fmt.Errorf("missing avro sync marker")
		}
		rest = rest[16:]
	}
	if len(root.Children) == 1 {
		root = root.Children[0]
	}
	if len(meta) > 2 || len(meta) > 1 && meta["avro.codec"] == nil {
		root.SetAnnotation("avro_custom_metadata", "true")
	}
	return root, nil
}

func avroSchemaJSON(schema *uir.Node, records []*uir.Node) string {
	if schema != nil && schema.Type == uir.TypeMap && len(schema.Children) > 0 {
		return string(mustJSON(avroSchemaFromUIR(schema)))
	}
	if len(records) > 0 {
		return string(mustJSON(avroSchemaFromUIR(records[0])))
	}
	return `{"type":"record","name":"Root","fields":[]}`
}

func avroSchemaFromUIR(n *uir.Node) map[string]any {
	fields := []any{}
	src := n
	if n.Type != uir.TypeMap && n.Type == uir.TypeArray && len(n.Children) > 0 {
		src = n.Children[0]
	}
	for _, c := range src.Children {
		wireName := avroWireName(c.Key)
		field := map[string]any{
			"name": wireName,
			"type": []any{"null", avroTypeName(c)},
		}
		if wireName != c.Key {
			field["omni.original_name"] = c.Key
		}
		fields = append(fields, field)
	}
	name := n.Key
	if !validAvroName(name) {
		name = "Root"
	}
	return map[string]any{"type": "record", "name": name, "fields": fields}
}

func avroTypeName(n *uir.Node) string {
	switch n.Type {
	case uir.TypeBoolean:
		return "boolean"
	case uir.TypeInt32, uir.TypeSInt32, uir.TypeSFixed32:
		return "int"
	case uir.TypeInt64, uir.TypeUInt64, uir.TypeSInt64, uir.TypeSFixed64, uir.TypeUInt32, uir.TypeFixed32, uir.TypeFixed64:
		return "long"
	case uir.TypeFloat32:
		return "float"
	case uir.TypeFloat64:
		return "double"
	case uir.TypeBytes:
		return "bytes"
	default:
		return "string"
	}
}

type avroField struct {
	name    string
	key     string
	types   []string
	union   bool
	logical string
}

func parseAvroFields(schema any) ([]avroField, error) {
	m, ok := schema.(map[string]any)
	if !ok || m["type"] != "record" {
		return nil, fmt.Errorf("avro: only flat record schemas are supported")
	}
	fields, ok := m["fields"].([]any)
	if !ok || len(fields) > maxBinaryDecodeNodes {
		return nil, fmt.Errorf("invalid avro fields")
	}
	out := make([]avroField, 0, len(fields))
	seen := map[string]bool{}
	for _, raw := range fields {
		f, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("invalid avro field")
		}
		name, ok := f["name"].(string)
		if !ok || !validAvroName(name) || seen[name] {
			return nil, fmt.Errorf("invalid or duplicate avro field name %q", name)
		}
		seen[name] = true
		entry := avroField{name: name, key: name}
		if key, ok := f["omni.original_name"].(string); ok && avroWireName(key) == name {
			entry.key = key
		}
		branches, union := f["type"].([]any)
		entry.union = union
		if !union {
			branches = []any{f["type"]}
		}
		if len(branches) == 0 || len(branches) > 8 {
			return nil, fmt.Errorf("invalid avro union")
		}
		kinds := map[string]bool{}
		for _, b := range branches {
			if obj, ok := b.(map[string]any); ok {
				entry.logical, _ = obj["logicalType"].(string)
				b = obj["type"]
			}
			t, ok := b.(string)
			if !ok {
				return nil, fmt.Errorf("unsupported avro field %q", name)
			}
			switch t {
			case "null", "boolean", "int", "long", "float", "double", "string", "bytes":
			default:
				return nil, fmt.Errorf("unsupported avro type %q", t)
			}
			if kinds[t] {
				return nil, fmt.Errorf("duplicate avro union branch")
			}
			kinds[t] = true
			entry.types = append(entry.types, t)
		}
		out = append(out, entry)
	}
	return out, nil
}

func validAvroName(s string) bool {
	for i, b := range []byte(s) {
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' || i > 0 && b >= '0' && b <= '9') {
			return false
		}
	}
	return len(s) > 0
}

func avroWireName(s string) string {
	const prefix = "_omni_"
	if validAvroName(s) && !strings.HasPrefix(s, prefix) {
		return s
	}
	return prefix + hex.EncodeToString([]byte(s))
}

func encodeAvroRecord(buf *bytes.Buffer, rec *uir.Node, fields []avroField) error {
	if rec.Type != uir.TypeMap {
		return fmt.Errorf("avro requires flat object records")
	}
	index := map[string]*uir.Node{}
	for _, c := range rec.Children {
		index[c.Key] = c
	}
	for _, f := range fields {
		child := index[f.key]
		if child == nil || child.Type == uir.TypeNull || child.Presence == uir.PresenceMissing {
			if f.types[0] != "null" {
				return fmt.Errorf("avro field %q does not accept null", f.name)
			}
			if f.union {
				writeAvroLong(buf, 0)
			}
			continue
		}
		if len(f.types) != 2 || avroTypeName(child) != f.types[1] || child.Type == uir.TypeMap || child.Type == uir.TypeArray {
			return fmt.Errorf("avro field %q has unsupported or inconsistent type", f.name)
		}
		writeAvroLong(buf, 1)
		if err := encodeAvroScalar(buf, child); err != nil {
			return err
		}
	}
	return nil
}

func encodeAvroScalar(buf *bytes.Buffer, n *uir.Node) error {
	switch n.Type {
	case uir.TypeBoolean:
		b, _ := n.Value.(bool)
		if b {
			buf.WriteByte(1)
		} else {
			buf.WriteByte(0)
		}
	case uir.TypeInt32, uir.TypeInt64, uir.TypeSInt32, uir.TypeSInt64, uir.TypeUInt32, uir.TypeUInt64, uir.TypeFixed32, uir.TypeFixed64, uir.TypeSFixed32, uir.TypeSFixed64:
		if v, ok := n.Value.(uint64); ok && v > math.MaxInt64 {
			return fmt.Errorf("avro unsigned value exceeds signed long range")
		}
		writeAvroLong(buf, asInt64(n.Value))
	case uir.TypeFloat64:
		f, _ := n.Value.(float64)
		writeAvroDouble(buf, f)
	case uir.TypeFloat32:
		var f float64
		switch v := n.Value.(type) {
		case float32:
			f = float64(v)
		case float64:
			f = v
		}
		buf.Write(binary.LittleEndian.AppendUint32(nil, math.Float32bits(float32(f))))
	case uir.TypeBytes:
		b, _ := n.Value.([]byte)
		writeAvroBytes(buf, b)
	default:
		s, _ := n.Value.(string)
		writeAvroBytes(buf, []byte(s))
	}
	return nil
}

func decodeAvroValue(data []byte, fields []avroField) (*uir.Node, []byte, error) {
	rec := uir.NewNode(uir.TypeMap, "Root", nil)
	if len(fields) == 0 {
		return rec, data, nil
	}
	for _, f := range fields {
		idx := int64(0)
		if f.union {
			var n int
			var err error
			idx, n, err = readAvroLong(data)
			if err != nil {
				return nil, data, err
			}
			data = data[n:]
		}
		if idx < 0 || idx >= int64(len(f.types)) {
			return nil, data, fmt.Errorf("invalid avro union branch")
		}
		node, rest, err := decodeAvroScalar(f.key, f.types[idx], data)
		if err != nil {
			return nil, data, err
		}
		data = rest
		if f.logical != "" {
			node.SetAnnotation("avro_logical_type", f.logical)
		}
		rec.AddChild(node)
	}
	return rec, data, nil
}

func decodeAvroScalar(name, typ string, data []byte) (*uir.Node, []byte, error) {
	switch typ {
	case "null":
		return uir.NewNode(uir.TypeNull, name, nil), data, nil
	case "boolean":
		if len(data) < 1 {
			return nil, data, fmt.Errorf("eof avro bool")
		}
		if data[0] > 1 {
			return nil, data, fmt.Errorf("invalid avro boolean")
		}
		return uir.NewNode(uir.TypeBoolean, name, data[0] != 0), data[1:], nil
	case "int":
		v, n, err := readAvroLong(data)
		if err != nil {
			return nil, data, err
		}
		if v < math.MinInt32 || v > math.MaxInt32 {
			return nil, data, fmt.Errorf("avro int overflow")
		}
		return uir.NewNode(uir.TypeInt32, name, int32(v)), data[n:], nil
	case "long":
		v, n, err := readAvroLong(data)
		if err != nil {
			return nil, data, err
		}
		return uir.NewNode(uir.TypeInt64, name, v), data[n:], nil
	case "float":
		if len(data) < 4 {
			return nil, data, fmt.Errorf("eof avro float")
		}
		return uir.NewNode(uir.TypeFloat32, name, math.Float32frombits(binary.LittleEndian.Uint32(data))), data[4:], nil
	case "double":
		if len(data) < 8 {
			return nil, data, fmt.Errorf("eof avro double")
		}
		bits := uint64(data[0]) | uint64(data[1])<<8 | uint64(data[2])<<16 | uint64(data[3])<<24 |
			uint64(data[4])<<32 | uint64(data[5])<<40 | uint64(data[6])<<48 | uint64(data[7])<<56
		f := floatFromBits(bits)
		return uir.NewNode(uir.TypeFloat64, name, f), data[8:], nil
	case "bytes":
		b, rest, err := readAvroBytes(data)
		if err != nil {
			return nil, data, err
		}
		return uir.NewNode(uir.TypeBytes, name, b), rest, nil
	default:
		b, rest, err := readAvroBytes(data)
		if err != nil {
			return nil, data, err
		}
		if !utf8.Valid(b) {
			return nil, data, fmt.Errorf("invalid avro UTF-8 string")
		}
		return uir.NewNode(uir.TypeString, name, string(b)), rest, nil
	}
}

func writeAvroMap(buf *bytes.Buffer, m map[string][]byte) {
	writeAvroLong(buf, int64(len(m)))
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := m[k]
		writeAvroBytes(buf, []byte(k))
		writeAvroBytes(buf, v)
	}
	writeAvroLong(buf, 0)
}

func readAvroMap(data []byte) (map[string][]byte, []byte, error) {
	out := map[string][]byte{}
	for {
		n, size, err := readAvroLong(data)
		if err != nil {
			return nil, data, err
		}
		data = data[size:]
		if n == 0 {
			return out, data, nil
		}
		if n < 0 {
			if n == math.MinInt64 {
				return nil, data, fmt.Errorf("invalid avro metadata count")
			}
			n = -n
			blockSize, s2, err := readAvroLong(data)
			if err != nil {
				return nil, data, err
			}
			data = data[s2:]
			if blockSize < 0 || blockSize > int64(len(data)) {
				return nil, data, fmt.Errorf("invalid avro metadata size")
			}
		}
		if n > 4096 || int64(len(out))+n > 4096 {
			return nil, data, errBinaryDecodeLimit
		}
		for i := int64(0); i < n; i++ {
			k, rest, err := readAvroBytes(data)
			if err != nil {
				return nil, data, err
			}
			v, rest, err := readAvroBytes(rest)
			if err != nil {
				return nil, data, err
			}
			if _, exists := out[string(k)]; exists {
				return nil, data, fmt.Errorf("duplicate avro metadata key")
			}
			out[string(k)] = v
			data = rest
		}
	}
}

func writeAvroLong(buf *bytes.Buffer, v int64) {
	zigzag := uint64((v << 1) ^ (v >> 63))
	encodeAvroVarint(buf, zigzag)
}

func readAvroLong(data []byte) (int64, int, error) {
	var v uint64
	var shift uint
	for i, b := range data {
		if i == 9 && b > 1 || i > 9 {
			return 0, 0, fmt.Errorf("avro long overflow")
		}
		v |= uint64(b&0x7f) << shift
		if b < 0x80 {
			u := v
			return int64(u>>1) ^ -int64(u&1), i + 1, nil
		}
		shift += 7
		if i > 9 {
			return 0, 0, fmt.Errorf("avro long overflow")
		}
	}
	return 0, 0, fmt.Errorf("eof avro long")
}

func writeAvroBytes(buf *bytes.Buffer, b []byte) {
	writeAvroLong(buf, int64(len(b)))
	buf.Write(b)
}

func readAvroBytes(data []byte) ([]byte, []byte, error) {
	n, size, err := readAvroLong(data)
	if err != nil {
		return nil, data, err
	}
	data = data[size:]
	if n < 0 || n > int64(len(data)) {
		return nil, data, fmt.Errorf("eof avro bytes")
	}
	return append([]byte(nil), data[:n]...), data[n:], nil
}

func writeAvroDouble(buf *bytes.Buffer, f float64) {
	bits := mathFloat64bits(f)
	var b [8]byte
	b[0] = byte(bits)
	b[1] = byte(bits >> 8)
	b[2] = byte(bits >> 16)
	b[3] = byte(bits >> 24)
	b[4] = byte(bits >> 32)
	b[5] = byte(bits >> 40)
	b[6] = byte(bits >> 48)
	b[7] = byte(bits >> 56)
	buf.Write(b[:])
}

func encodeAvroVarint(buf *bytes.Buffer, v uint64) {
	for v >= 1<<7 {
		buf.WriteByte(uint8(v&0x7f | 0x80))
		v >>= 7
	}
	buf.WriteByte(uint8(v))
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func mathFloat64bits(f float64) uint64 {
	return floatBits(f)
}
