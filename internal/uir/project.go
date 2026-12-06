package uir

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
)

type UnknownFieldPolicy int

const (
	UnknownFieldIgnore UnknownFieldPolicy = iota
	UnknownFieldStrict
	UnknownFieldPreserve
)

type LossinessPolicy int

const (
	LossyStrict     LossinessPolicy = iota // No precision loss, no overflow
	LossySafe                              // widening coercions only
	LossyPermissive                        // allow truncation with report
)

type NameMatchPolicy int

const (
	NameMatchExact NameMatchPolicy = iota
	NameMatchFold
	NameMatchSnakeCamel
)

type ProjectOptions struct {
	UnknownFields      UnknownFieldPolicy
	EmitNullForMissing bool
	Lossiness          LossinessPolicy
	Bytes              BytesPolicy
	NameMatch          NameMatchPolicy
	SchemaRoot         *Node
	Report             *ConversionReport
	path               string
	depth              int
	budget             *projectionBudget
}

const (
	maxProjectionWork  = 100_000
	maxProjectionDepth = 128
	maxProjectionPath  = 8192
)

type projectionBudget struct {
	remaining int
	named     map[string]*Node
}

func (b *projectionBudget) spend(n int) error {
	if n < 0 || n > b.remaining {
		return fmt.Errorf("projection complexity limit exceeded")
	}
	b.remaining -= n
	return nil
}

func DefaultProjectOptions() ProjectOptions {
	return ProjectOptions{
		UnknownFields:      UnknownFieldIgnore,
		EmitNullForMissing: false,
		Lossiness:          LossyStrict,
		Bytes:              BytesBase64,
		NameMatch:          NameMatchSnakeCamel,
		Report:             &ConversionReport{},
	}
}

// Project takes a data UIR graph and a schema UIR graph and returns a new UIR graph
// containing only the fields declared in the schema, with types coerced to match the
// schema's type declarations.
func Project(data *Node, schema *Node, opts ...ProjectOptions) (*Node, error) {
	opt := DefaultProjectOptions()
	if len(opts) > 0 {
		opt = opts[0]
		if opt.Report == nil {
			opt.Report = &ConversionReport{}
		}
		if opt.Bytes == "" {
			opt.Bytes = BytesBase64
		}
	}
	root := opt.SchemaRoot
	if root == nil && schema != nil {
		root = schema
		for depth := 0; root.Parent != nil; depth++ {
			if depth >= maxProjectionDepth {
				return nil, fmt.Errorf("projection schema parent depth exceeded")
			}
			root = root.Parent
		}
		opt.SchemaRoot = root
	}
	if schema == nil {
		return data, nil
	}
	opt.path = "$"
	opt.depth = 0
	opt.budget = &projectionBudget{remaining: maxProjectionWork}
	return projectNode(data, schema, schema.Key, opt)
}

// FieldPath builds a JSONPath-like field location with unambiguous quoted keys.
func FieldPath(parent, key string) string {
	return parent + "[" + strconv.Quote(key) + "]"
}

func projectNode(data *Node, schema *Node, typeName string, opt ProjectOptions) (*Node, error) {
	if opt.depth >= maxProjectionDepth || len(opt.path) > maxProjectionPath {
		return nil, fmt.Errorf("projection depth or path limit exceeded")
	}
	if err := opt.budget.spend(1); err != nil {
		return nil, err
	}
	opt.depth++
	if schema == nil {
		return data, nil
	}

	// Presence belongs to the field (including a list element), rather than the
	// resolved named type. Handle it before resolving references or projecting
	// containers so explicit nulls never become type zero values or empty maps.
	if data == nil || data.Presence == PresenceMissing {
		return applyMissing(schema, typeName, opt)
	}
	if data.Type == TypeNull || data.Presence == PresenceNull {
		if isRequired(schema) {
			return nil, fmt.Errorf("field %s: required field is null", opt.path)
		}
		projected := NewNode(TypeNull, typeName, nil)
		copyMeta(projected, schema)
		return projected, nil
	}

	if schema.Type == TypeRef {
		name := schema.Annotation("gql_type")
		if name == "" {
			name = schema.Key
		}
		resolved, err := resolveNamed(name, opt)
		if err != nil {
			return nil, err
		}
		if resolved != nil {
			schema = resolved
		}
	}

	if schema.Type != TypeMap && schema.Type != TypeArray && schema.Type != TypeUnion && schema.Type != TypeInterface && schema.Type != TypeDefinition {
		projected := NewNode(schema.Type, typeName, nil)
		copyMeta(projected, schema)
		val, kind, err := coerceValue(data, schema.Type, opt)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", opt.path, err)
		}
		if data.Type != schema.Type || kind != ConversionLossless {
			reportCoercion(opt.Report, opt.path, data.Type, schema.Type, kind)
		}
		projected.Value = val
		projected.Presence = PresencePresent
		return projected, nil
	}

	if schema.Type == TypeArray {
		return projectArray(data, schema, typeName, opt)
	}

	projected := NewNode(TypeMap, typeName, nil)
	copyMeta(projected, schema)

	if data.Type != TypeMap {
		opt.Report.AddEntry(ConversionLossy, opt.path, "shape", fmt.Sprintf("%s replaced by projected object", data.Type))
	}

	// Charge both lookup/index work and all declared fields before allocating
	// projections. Missing/defaulted fields can expand a small input massively.
	if err := opt.budget.spend(len(data.Children)); err != nil {
		return nil, err
	}
	if err := opt.budget.spend(len(schema.Children)); err != nil {
		return nil, err
	}
	dataIndex := indexDataChildren(data, opt.NameMatch)
	matchedData := make(map[string]bool)

	for _, schemaField := range schema.Children {
		if len(schemaField.Key) > maxProjectionPath-len(opt.path) {
			return nil, fmt.Errorf("projection field path limit exceeded")
		}
		childOpt := opt
		childOpt.path = FieldPath(opt.path, schemaField.Key)
		dataChild, err := dataIndex.lookup(schemaField)
		if err != nil {
			return nil, err
		}
		if dataChild == nil {
			child, err := applyMissing(schemaField, schemaField.Key, childOpt)
			if err != nil {
				return nil, err
			}
			if child != nil {
				projected.AddChild(child)
			}
			continue
		}
		matchedData[dataChild.Key] = true
		if dataChild.Key != schemaField.Key {
			opt.Report.AddEntry(ConversionSafeCoerce, childOpt.path, "rename", fmt.Sprintf("matched source field %q", dataChild.Key))
		}

		targetSchema := schemaField
		if schemaField.Type == TypeRef || schemaField.Type == TypeMap && schemaField.Annotation("gql_type") != "" && len(schemaField.Children) == 0 {
			resolved, err := resolveNamed(schemaField.Annotation("gql_type"), opt)
			if err != nil {
				return nil, err
			}
			if resolved != nil {
				targetSchema = resolved.CloneShallow()
				targetSchema.Key = schemaField.Key
				targetSchema.Cardinality = schemaField.Cardinality
				targetSchema.TypeExpr = schemaField.TypeExpr
				for k, v := range schemaField.TypeAnnotations {
					targetSchema.SetAnnotation(k, v)
				}
				targetSchema.Children = resolved.Children
				targetSchema.Type = resolved.Type
			}
		}

		childProjected, err := projectNode(dataChild, targetSchema, schemaField.Key, childOpt)
		if err != nil {
			return nil, err
		}
		if childProjected != nil {
			childProjected.Key = schemaField.Key
			projected.AddChild(childProjected)
		}
	}

	for _, dc := range data.Children {
		if matchedData[dc.Key] {
			continue
		}
		if opt.UnknownFields == UnknownFieldStrict {
			return nil, fmt.Errorf("unknown field in data: %s", dc.Key)
		}
		if opt.UnknownFields == UnknownFieldPreserve {
			projected.AddChild(dc)
		} else {
			if len(dc.Key) > maxProjectionPath-len(opt.path) {
				return nil, fmt.Errorf("projection field path limit exceeded")
			}
			opt.Report.AddEntry(ConversionLossy, FieldPath(opt.path, dc.Key), "dropped_field", "not declared by target schema")
		}
	}

	return projected, nil
}

func projectArray(data *Node, schema *Node, typeName string, opt ProjectOptions) (*Node, error) {
	arrayNode := NewNode(TypeArray, typeName, nil)
	copyMeta(arrayNode, schema)

	if data.Type != TypeArray {
		return nil, fmt.Errorf("field %s: expected array", opt.path)
	}
	if err := opt.budget.spend(len(data.Children)); err != nil {
		return nil, err
	}

	elemSchema := NewNode(schema.ElementType, "element", nil)
	if len(schema.Children) > 0 {
		elemSchema = schema.Children[0]
	} else if schema.Annotation("proto_type") != "" {
		// Repeated protobuf elements cannot be null even though their list is
		// optional; the element schema has no separate lowered child.
		elemSchema.Cardinality = CardinalityRequired
		elemSchema.SetAnnotation("proto_type", schema.Annotation("proto_type"))
		if schema.ElementType == TypeMap {
			named, err := resolveNamed(schema.Annotation("proto_type"), opt)
			if err != nil {
				return nil, err
			}
			if named != nil {
				elemSchema = named.CloneShallow()
				elemSchema.Children = named.Children
				elemSchema.Cardinality = CardinalityRequired
			}
		}
	}

	for i, elem := range data.Children {
		childOpt := opt
		childOpt.path = fmt.Sprintf("%s[%d]", opt.path, i)
		if elem == nil || elem.Presence == PresenceMissing {
			return nil, fmt.Errorf("field %s: missing array element", childOpt.path)
		}
		projElem, err := projectNode(elem, elemSchema, elem.Key, childOpt)
		if err != nil {
			return nil, err
		}
		arrayNode.AddChild(projElem)
	}
	return arrayNode, nil
}

func reportCoercion(report *ConversionReport, path string, src, dst UIRType, kind ConversionKind) {
	category := "coercion"
	detail := fmt.Sprintf("%s -> %s", src, dst)
	if kind == ConversionLossy && sameNumericFamily(src, dst) {
		category = "precision"
		detail += " (numeric precision or range loss)"
	}
	report.AddEntry(kind, path, category, detail)
}

func applyMissing(schema *Node, typeName string, opt ProjectOptions) (*Node, error) {
	if schema.DefaultValue != nil || schema.Annotation("default") != "" {
		opt.Report.AddEntry(ConversionSafeCoerce, opt.path, "presence", "missing value replaced by schema default")
		def := schema.DefaultValue
		if def == nil {
			def = schema.Annotation("default")
			tmp := NewNode(TypeString, schema.Key, def)
			v, _, err := coerceValue(tmp, schema.Type, ProjectOptions{Lossiness: LossySafe, Bytes: opt.Bytes, Report: opt.Report})
			if err == nil {
				def = v
			}
		}
		n := NewNode(schema.Type, typeName, def)
		copyMeta(n, schema)
		n.Presence = PresenceDefaulted
		return n, nil
	}
	if isRequired(schema) {
		return nil, fmt.Errorf("missing required field: %s", opt.path)
	}
	if opt.EmitNullForMissing {
		opt.Report.AddEntry(ConversionLossy, opt.path, "presence", "missing field replaced by explicit null")
		n := NewNode(TypeNull, typeName, nil)
		n.Presence = PresenceNull
		copyMeta(n, schema)
		n.Type = TypeNull
		return n, nil
	}
	n := NewNode(schema.Type, typeName, nil)
	copyMeta(n, schema)
	n.Presence = PresenceMissing
	return nil, nil
}

func isRequired(schema *Node) bool {
	return schema.Cardinality == CardinalityRequired || schema.Annotation("nonNull") == "true" || schema.TypeExpr.IsNonNull()
}

func copyMeta(dst, src *Node) {
	if src == nil {
		return
	}
	for k, v := range src.TypeAnnotations {
		dst.SetAnnotation(k, v)
	}
	dst.ElementType = src.ElementType
	dst.TypeExpr = src.TypeExpr
	dst.Cardinality = src.Cardinality
	dst.DefaultValue = src.DefaultValue
}

func resolveNamed(name string, opt ProjectOptions) (*Node, error) {
	if name == "" || opt.SchemaRoot == nil {
		return nil, nil
	}
	// A named type lookup used by many array elements must not rescan the
	// complete schema for every element. Build one bounded index per projection.
	if opt.budget.named == nil {
		opt.budget.named = make(map[string]*Node)
		var visit func(*Node, int) error
		visit = func(n *Node, depth int) error {
			if n == nil || depth >= maxProjectionDepth {
				return fmt.Errorf("projection schema depth limit exceeded")
			}
			if err := opt.budget.spend(1); err != nil {
				return err
			}
			switch n.Type {
			case TypeMap, TypeEnum, TypeUnion, TypeInterface, TypeDefinition:
				if opt.budget.named[n.Key] == nil {
					opt.budget.named[n.Key] = n
				}
			}
			for _, child := range n.Children {
				if err := visit(child, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		if err := visit(opt.SchemaRoot, 0); err != nil {
			return nil, err
		}
	}
	return opt.budget.named[name], nil
}

type dataFieldIndex struct {
	exact      map[string]*Node
	normalized map[string]*Node
	folded     map[string]*Node
}

func indexDataChildren(data *Node, policy NameMatchPolicy) dataFieldIndex {
	idx := dataFieldIndex{exact: make(map[string]*Node, len(data.Children))}
	for _, dc := range data.Children {
		idx.exact[dc.Key] = dc
	}
	if policy == NameMatchExact {
		return idx
	}
	idx.normalized = make(map[string]*Node, len(idx.exact))
	if policy == NameMatchFold {
		idx.folded = make(map[string]*Node, len(idx.exact))
	}
	for key, node := range idx.exact {
		addFallbackField(idx.normalized, normalizeName(key), node)
		if idx.folded != nil {
			addFallbackField(idx.folded, foldName(key), node)
		}
	}
	return idx
}

func addFallbackField(index map[string]*Node, key string, node *Node) {
	if _, exists := index[key]; exists {
		// A present nil entry marks an ambiguous fallback match.
		index[key] = nil
		return
	}
	index[key] = node
}

func (idx dataFieldIndex) lookup(schemaField *Node) (*Node, error) {
	if n := idx.exact[schemaField.Key]; n != nil {
		return n, nil
	}
	if protoNum := schemaField.Annotation("proto_number"); protoNum != "" {
		if n := idx.exact[protoNum]; n != nil {
			return n, nil
		}
	}
	if alias := schemaField.Annotation("alias"); alias != "" {
		if n := idx.exact[alias]; n != nil {
			return n, nil
		}
	}
	if idx.normalized == nil {
		return nil, nil
	}
	normalized, matched := idx.normalized[normalizeName(schemaField.Key)]
	var folded *Node
	var foldMatched bool
	if idx.folded != nil {
		folded, foldMatched = idx.folded[foldName(schemaField.Key)]
	}
	if (matched && normalized == nil) || (foldMatched && folded == nil) ||
		(normalized != nil && folded != nil && normalized != folded) {
		return nil, fmt.Errorf("field %q: ambiguous data field match", schemaField.Key)
	}
	if normalized != nil {
		return normalized, nil
	}
	return folded, nil
}

func foldName(s string) string {
	// Use one representative for each simple-fold cycle, matching EqualFold's
	// Unicode equivalence (including cycles such as K, k, and the Kelvin sign).
	return strings.Map(func(r rune) rune {
		first := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			first = min(first, next)
		}
		return first
	}, s)
}

func normalizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '_' || r == '-' {
			continue
		}
		if r >= 'A' && r <= 'Z' {
			b.WriteRune(r + 32)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func coerceValue(data *Node, targetType UIRType, opt ProjectOptions) (any, ConversionKind, error) {
	if data == nil || data.Value == nil || data.Type == TypeNull || data.Presence == PresenceNull || data.Presence == PresenceMissing {
		return nil, ConversionUnsupported, fmt.Errorf("cannot coerce absent scalar value to %s", targetType)
	}
	if targetType == TypeBytes {
		return coerceBytes(data, opt)
	}
	if targetType == TypeString && data.Type == TypeBytes {
		return bytesToText(data.Value, opt)
	}

	entry := LookupCompat(data.Type, targetType)
	if !entry.Allowed && data.Type != targetType && !sameNumericFamily(data.Type, targetType) {
		if opt.Lossiness == LossyPermissive {
			opt.Report.AddEntry(ConversionLossy, opt.path, "coercion", fmt.Sprintf("%s -> %s forced", data.Type, targetType))
		} else if data.Type != TypeUnknown {
			// still attempt numeric/string paths below
		}
	}

	val := data.Value
	kind := ConversionLossless
	if data.Type != targetType && data.Type != TypeUnknown {
		if entry.Lossless {
			kind = ConversionLossless
		} else if entry.Safe || sameNumericFamily(data.Type, targetType) {
			kind = ConversionSafeCoerce
		} else {
			kind = ConversionLossy
		}
	}

	switch targetType {
	case TypeInt32, TypeSInt32, TypeSFixed32:
		i, k, err := toInt64(val, opt.Lossiness)
		if err != nil {
			return nil, k, err
		}
		if i < math.MinInt32 || i > math.MaxInt32 {
			if opt.Lossiness != LossyPermissive {
				return nil, ConversionUnsupported, fmt.Errorf("cannot coerce %v to int32: overflow", val)
			}
			opt.Report.AddEntry(ConversionLossy, opt.path, "precision", "int32 overflow truncated")
			k = ConversionLossy
		}
		return int32(i), mergeKind(kind, k), nil
	case TypeInt64, TypeSInt64, TypeSFixed64:
		i, k, err := toInt64(val, opt.Lossiness)
		if err != nil {
			return nil, k, err
		}
		return i, mergeKind(kind, k), nil
	case TypeUInt32, TypeFixed32:
		u, k, err := toUint64(val, opt.Lossiness)
		if err != nil {
			return nil, k, err
		}
		if u > math.MaxUint32 {
			if opt.Lossiness != LossyPermissive {
				return nil, ConversionUnsupported, fmt.Errorf("cannot coerce %v to uint32: overflow", val)
			}
			opt.Report.AddEntry(ConversionLossy, opt.path, "precision", "uint32 overflow truncated")
			k = ConversionLossy
		}
		return uint32(u), mergeKind(kind, k), nil
	case TypeUInt64, TypeFixed64:
		u, k, err := toUint64(val, opt.Lossiness)
		if err != nil {
			return nil, k, err
		}
		return u, mergeKind(kind, k), nil
	case TypeFloat32:
		f, k, err := toFloat64(val, opt.Lossiness)
		if err != nil {
			return nil, k, err
		}
		if opt.Lossiness == LossyStrict && float64(float32(f)) != f && !math.IsInf(f, 0) && !math.IsNaN(f) {
			return nil, ConversionUnsupported, fmt.Errorf("cannot safely coerce float64 %v to float32: precision loss", f)
		}
		if float64(float32(f)) != f && !math.IsNaN(f) {
			k = ConversionLossy
			opt.Report.AddEntry(k, opt.path, "precision", "float64 to float32 precision loss")
		}
		return float32(f), mergeKind(kind, k), nil
	case TypeFloat64:
		f, k, err := toFloat64(val, opt.Lossiness)
		if err != nil {
			return nil, k, err
		}
		return f, mergeKind(kind, k), nil
	case TypeString, TypeEnum, TypeTimestamp, TypeDate, TypeTime, TypeDuration, TypeDecimal:
		if s, ok := val.(string); ok {
			return s, kind, nil
		}
		return fmt.Sprint(val), ConversionSafeCoerce, nil
	case TypeBoolean:
		switch v := val.(type) {
		case bool:
			return v, kind, nil
		case int64:
			return numericBoolean(v == 0, v == 1)
		case int32:
			return numericBoolean(v == 0, v == 1)
		case int:
			return numericBoolean(v == 0, v == 1)
		case uint32:
			return numericBoolean(v == 0, v == 1)
		case uint64:
			return numericBoolean(v == 0, v == 1)
		case string:
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, ConversionUnsupported, fmt.Errorf("cannot coerce %q to bool", v)
			}
			return b, ConversionSafeCoerce, nil
		default:
			return val, kind, nil
		}
	case TypeNull:
		return nil, kind, nil
	default:
		return val, kind, nil
	}
}

// Numeric truthiness is reversible only for 0 and 1. Preserve legacy truthy
// behavior in ordinary conversions, but report loss for every other integer.
func numericBoolean(zero, one bool) (any, ConversionKind, error) {
	if zero || one {
		return one, ConversionSafeCoerce, nil
	}
	return true, ConversionLossy, nil
}

func coerceBytes(data *Node, opt ProjectOptions) (any, ConversionKind, error) {
	switch v := data.Value.(type) {
	case []byte:
		return v, ConversionLossless, nil
	case string:
		switch opt.Bytes {
		case BytesHex:
			b, err := hex.DecodeString(v)
			if err != nil {
				return nil, ConversionUnsupported, fmt.Errorf("invalid hex bytes: %w", err)
			}
			return b, ConversionSafeCoerce, nil
		case BytesReject:
			return nil, ConversionUnsupported, fmt.Errorf("refusing to interpret string as bytes")
		default:
			b, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				return []byte(v), ConversionLossy, nil
			}
			return b, ConversionSafeCoerce, nil
		}
	default:
		return nil, ConversionUnsupported, fmt.Errorf("cannot coerce %T to bytes", data.Value)
	}
}

func bytesToText(val any, opt ProjectOptions) (any, ConversionKind, error) {
	b, ok := val.([]byte)
	if !ok {
		return fmt.Sprint(val), ConversionSafeCoerce, nil
	}
	switch opt.Bytes {
	case BytesHex:
		return hex.EncodeToString(b), ConversionSafeCoerce, nil
	case BytesReject:
		return nil, ConversionUnsupported, fmt.Errorf("refusing to encode bytes as text")
	case BytesCustomScalar:
		return base64.StdEncoding.EncodeToString(b), ConversionSafeCoerce, nil
	default:
		return base64.StdEncoding.EncodeToString(b), ConversionSafeCoerce, nil
	}
}

func toInt64(val any, lossiness LossinessPolicy) (int64, ConversionKind, error) {
	switch v := val.(type) {
	case int64:
		return v, ConversionLossless, nil
	case int32:
		return int64(v), ConversionLossless, nil
	case int:
		return int64(v), ConversionLossless, nil
	case uint32:
		return int64(v), ConversionLossless, nil
	case uint64:
		if v > math.MaxInt64 {
			if lossiness != LossyPermissive {
				return 0, ConversionUnsupported, fmt.Errorf("cannot safely coerce uint64 %d to int64: overflow", v)
			}
			return int64(v), ConversionLossy, nil
		}
		return int64(v), ConversionSafeCoerce, nil
	case float32:
		return floatToInt64(float64(v), lossiness)
	case float64:
		return floatToInt64(v, lossiness)
	case string:
		i, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, ConversionUnsupported, fmt.Errorf("cannot coerce %q to int", v)
		}
		return i, ConversionSafeCoerce, nil
	case bool:
		if v {
			return 1, ConversionSafeCoerce, nil
		}
		return 0, ConversionSafeCoerce, nil
	default:
		return 0, ConversionUnsupported, fmt.Errorf("cannot coerce %T to int", val)
	}
}

func floatToInt64(f float64, lossiness LossinessPolicy) (int64, ConversionKind, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, ConversionUnsupported, fmt.Errorf("cannot coerce non-finite float %v to int", f)
	}
	if f != math.Trunc(f) {
		if lossiness == LossyStrict {
			return 0, ConversionUnsupported, fmt.Errorf("cannot safely coerce float %v to int: precision loss", f)
		}
		if lossiness == LossySafe {
			return 0, ConversionUnsupported, fmt.Errorf("cannot safely coerce float %v to int: rounding required", f)
		}
		if f >= math.Exp2(63) || f < -math.Exp2(63) {
			return 0, ConversionUnsupported, fmt.Errorf("cannot coerce float %v to int: overflow", f)
		}
		return int64(f), ConversionLossy, nil
	}
	if f >= math.Exp2(63) || f < -math.Exp2(63) {
		return 0, ConversionUnsupported, fmt.Errorf("cannot coerce float %v to int: overflow", f)
	}
	return int64(f), ConversionSafeCoerce, nil
}

func toUint64(val any, lossiness LossinessPolicy) (uint64, ConversionKind, error) {
	switch v := val.(type) {
	case uint64:
		return v, ConversionLossless, nil
	case uint32:
		return uint64(v), ConversionLossless, nil
	case int64:
		if v < 0 {
			if lossiness != LossyPermissive {
				return 0, ConversionUnsupported, fmt.Errorf("cannot safely coerce negative int to uint")
			}
			return uint64(v), ConversionLossy, nil
		}
		return uint64(v), ConversionSafeCoerce, nil
	case int32:
		if v < 0 {
			if lossiness != LossyPermissive {
				return 0, ConversionUnsupported, fmt.Errorf("cannot safely coerce negative int to uint")
			}
			return uint64(v), ConversionLossy, nil
		}
		return uint64(v), ConversionSafeCoerce, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || v >= math.Exp2(64) || v < 0 {
			return 0, ConversionUnsupported, fmt.Errorf("cannot coerce float %v to uint: overflow or non-finite", v)
		}
		if v < 0 || v != math.Trunc(v) {
			if lossiness != LossyPermissive {
				return 0, ConversionUnsupported, fmt.Errorf("cannot safely coerce float %v to uint", v)
			}
			return uint64(v), ConversionLossy, nil
		}
		return uint64(v), ConversionSafeCoerce, nil
	default:
		i, k, err := toInt64(val, lossiness)
		if err != nil {
			return 0, k, err
		}
		if i < 0 {
			if lossiness != LossyPermissive {
				return 0, ConversionUnsupported, fmt.Errorf("cannot safely coerce negative int to uint")
			}
			return uint64(i), ConversionLossy, nil
		}
		return uint64(i), k, nil
	}
}

func toFloat64(val any, lossiness LossinessPolicy) (float64, ConversionKind, error) {
	switch v := val.(type) {
	case float64:
		return v, ConversionLossless, nil
	case float32:
		return float64(v), ConversionSafeCoerce, nil
	case int64:
		f := float64(v)
		if lossiness == LossyStrict && int64(f) != v {
			return 0, ConversionUnsupported, fmt.Errorf("cannot safely coerce int64 %d to float64: precision loss", v)
		}
		if int64(f) != v {
			return f, ConversionLossy, nil
		}
		return f, ConversionSafeCoerce, nil
	case int32:
		return float64(v), ConversionLossless, nil
	case uint64:
		f := float64(v)
		if f >= math.Exp2(64) || uint64(f) != v {
			if lossiness != LossyStrict {
				return f, ConversionLossy, nil
			}
			return 0, ConversionUnsupported, fmt.Errorf("cannot safely coerce uint64 %d to float64: precision loss", v)
		}
		return f, ConversionSafeCoerce, nil
	case uint32:
		return float64(v), ConversionLossless, nil
	case string:
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0, ConversionUnsupported, fmt.Errorf("cannot coerce %q to float", v)
		}
		return f, ConversionSafeCoerce, nil
	default:
		return 0, ConversionUnsupported, fmt.Errorf("cannot coerce %T to float", val)
	}
}

func mergeKind(a, b ConversionKind) ConversionKind {
	if b > a {
		return b
	}
	return a
}

func sameNumericFamily(a, b UIRType) bool {
	return (a.IsInteger() || a.IsFloat()) && (b.IsInteger() || b.IsFloat())
}
