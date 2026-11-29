package codec

import (
	"fmt"
	"math"

	"omni-schema/internal/uir"
)

const (
	maxColumnarRows        = 1 << 20
	maxColumnarFields      = 4096
	maxColumnarCells       = 1 << 20
	maxColumnarOutputBytes = 16 << 20
)

type columnarField struct {
	name   string
	kind   byte
	values []*uir.Node
}

// collectColumnarFields preserves schema order and first-value matching within
// each row. It checks the record shape before allocating any dense columns.
func collectColumnarFields(rows []*uir.Node, schema *uir.Node, typeOf func(*uir.Node) byte) ([]*columnarField, int, error) {
	if len(rows) > maxColumnarRows {
		return nil, 0, fmt.Errorf("columnar row limit exceeded")
	}
	maxFields := maxColumnarFields
	if len(rows) > 0 {
		maxFields = min(maxFields, maxColumnarCells/len(rows))
	}
	// Reserve space for both formats' headers and their largest per-field metadata.
	remaining := maxColumnarOutputBytes - 64
	byName := make(map[string]*columnarField)
	var fields []*columnarField
	add := func(node *uir.Node, fromSchema bool) error {
		if node == nil {
			return fmt.Errorf("columnar field is nil")
		}
		field := byName[node.Key]
		if field != nil && !fromSchema {
			return nil
		}
		if len(fields) >= maxFields {
			return fmt.Errorf("columnar field or cell limit exceeded")
		}
		if len(node.Key) > math.MaxUint16 {
			return fmt.Errorf("columnar field name too long")
		}
		if err := reserveColumnarBytes(&remaining, 40+len(node.Key)); err != nil {
			return err
		}
		if field == nil {
			field = &columnarField{name: node.Key}
			byName[node.Key] = field
		}
		field.kind = typeOf(node)
		fields = append(fields, field)
		return nil
	}
	if schema != nil {
		for _, node := range schema.Children {
			if err := add(node, true); err != nil {
				return nil, 0, err
			}
		}
	}
	for _, row := range rows {
		if row == nil {
			return nil, 0, fmt.Errorf("columnar row is nil")
		}
		for _, node := range row.Children {
			if err := add(node, false); err != nil {
				return nil, 0, err
			}
		}
	}
	// Each fixed-width value needs at most eight bytes; variable-width values
	// need a four-byte length prefix plus their separately reserved payload.
	// The cell limit above keeps this multiplication bounded.
	if err := reserveColumnarBytes(&remaining, 8*len(rows)*len(fields)); err != nil {
		return nil, 0, err
	}
	for _, field := range byName {
		field.values = make([]*uir.Node, len(rows))
	}
	for i, row := range rows {
		for _, node := range row.Children {
			field := byName[node.Key]
			if field.values[i] == nil {
				field.values[i] = node
			}
		}
	}
	return fields, remaining, nil
}

func reserveColumnarBytes(remaining *int, size int) error {
	if size < 0 || size > *remaining {
		return fmt.Errorf("columnar output byte limit exceeded")
	}
	*remaining -= size
	return nil
}
