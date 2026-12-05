package codec

import (
	"fmt"
	"math"
	"math/bits"
	"sort"

	"omni-schema/internal/uir"
)

type analysisBudget struct{ remaining int }

func (b *analysisBudget) spend(n int) bool {
	if n < 0 || n > b.remaining {
		b.remaining = 0
		return false
	}
	b.remaining -= n
	return true
}

// Account for sorting work up front, without overflow or allocating the keys.
func (b *analysisBudget) sortKeys(n int) bool {
	if n == 0 {
		return true
	}
	comparisons := bits.Len(uint(n)) + 1
	return n <= b.remaining/comparisons && b.spend(n*comparisons)
}

func reportAnalysisLimit(report *uir.ConversionReport) {
	const detail = "conversion analysis exceeded its bounded work limit"
	before := len(report.Entries)
	report.AddEntry(uir.ConversionUnsupported, "$", "report_limit", detail)
	if before > 0 && len(report.Entries) == before {
		// Keep this terminal diagnosis visible even if ordinary entries filled
		// the report; the aggregate kind and omitted count are already updated.
		old := report.Entries[before-1]
		report.Entries[before-1] = uir.ConversionEntry{Path: "$", Kind: uir.ConversionUnsupported, Category: "report_limit", Detail: detail}
		if old.Path != "" && len(report.Fields) > 0 {
			report.Fields[len(report.Fields)-1] = "$"
		}
		if old.Detail != "" && len(report.Notes) > 0 {
			report.Notes[len(report.Notes)-1] = detail
		}
	}
}

// AnalyzeConversion describes known semantic changes outside schema projection.
// It is conservative and does not imply that unreported metadata was preserved.
func AnalyzeConversion(source, target string, original, projected *uir.Node, report *uir.ConversionReport) {
	source, target = NormalizeFormat(source), NormalizeFormat(target)
	if report == nil || projected == nil {
		return
	}
	budget := &analysisBudget{remaining: maxBinaryDecodeNodes}
	container := IsContainerFormat(target)
	if target == "parquet" || target == "hdf5" {
		report.AddEntry(uir.ConversionLossy, "$", "format_limitation", "Omni-specific wire format, not a standard interoperable container")
	}
	if target == "graphql" || target == "graphql_sdl" {
		report.AddEntry(uir.ConversionLossy, "$", "shape", "HTTP GraphQL target emits schema definitions, not data values")
	}
	if container {
		rows := parquetRows(projected)
		if !budget.spend(len(rows)) {
			reportAnalysisLimit(report)
			return
		}
		if projected.Type == uir.TypeArray && len(rows) == 1 {
			report.AddEntry(uir.ConversionLossy, "$", "shape", "single-row collection decodes as an object")
		} else if len(rows) == 1 && rows[0] != projected && projected.Type == uir.TypeMap {
			report.AddEntry(uir.ConversionLossy, "$", "shape", "outer object wrapper removed")
		}
		var firstFields map[string]bool
		var firstKeys []string
		if target == "avro" && len(rows) > 0 {
			// The inferred first-record schema is walked against every row.
			// Bound that dense shape before spending time or producing diagnostics.
			n := len(rows[0].Children)
			if n > budget.remaining/len(rows) || !budget.spend(n*len(rows)) || !budget.sortKeys(n) {
				reportAnalysisLimit(report)
				return
			}
			firstFields = map[string]bool{}
			for _, n := range rows[0].Children {
				if len(n.Key) > 8192 {
					reportAnalysisLimit(report)
					return
				}
				firstFields[n.Key] = true
			}
			firstKeys = make([]string, 0, len(firstFields))
			for k := range firstFields {
				firstKeys = append(firstKeys, k)
			}
			sort.Strings(firstKeys)
		}
		for i, row := range rows {
			if row.Type != uir.TypeMap {
				report.AddEntry(uir.ConversionLossy, fmt.Sprintf("$[%d]", i), "shape", "container requires flat record rows")
			}
			if target == "avro" {
				if !budget.spend(len(row.Children)) {
					reportAnalysisLimit(report)
					return
				}
				rowFields := map[string]bool{}
				for _, n := range row.Children {
					if len(n.Key) > 8192 {
						reportAnalysisLimit(report)
						return
					}
					rowFields[n.Key] = true
					if !firstFields[n.Key] {
						report.AddEntry(uir.ConversionLossy, uir.FieldPath(fmt.Sprintf("$[%d]", i), n.Key), "dropped_field", "not present in the first inferred Avro record schema")
					}
				}
				for _, k := range firstKeys {
					if !rowFields[k] {
						report.AddEntry(uir.ConversionLossy, uir.FieldPath(fmt.Sprintf("$[%d]", i), k), "presence", "absent field encoded as explicit Avro null")
					}
				}
			}
		}
	}
	if source == "protobuf" && original != nil && original.Annotation("protobuf_schema") == "" {
		report.AddEntry(uir.ConversionLossy, "$", "metadata", "schema-free protobuf decoding cannot recover names or distinguish all wire-compatible types")
	}
	if !walkReport(original, "$", budget, func(n *uir.Node, path string) bool {
		if source == "protobuf" && n.Type == uir.TypeMap {
			if !budget.spend(len(n.Children)) {
				return false
			}
			seen := map[string]bool{}
			for _, child := range n.Children {
				if len(child.Key) > 8192-len(path) {
					return false
				}
				if seen[child.Key] {
					report.AddEntry(uir.ConversionLossy, uir.FieldPath(path, child.Key), "shape", "repeated field occurrences are not modeled as a single typed collection")
				}
				seen[child.Key] = true
			}
		}
		if n.Annotation("protobuf_unknown_field") != "" {
			report.AddEntry(uir.ConversionLossy, path, "metadata", "source schema has no declaration for this protobuf field; inferred type may be incorrect")
		}
		if source != target || source == "avro" || source == "odata" {
			if !budget.sortKeys(len(n.TypeAnnotations)) {
				return false
			}
			keys := make([]string, 0, len(n.TypeAnnotations))
			for k := range n.TypeAnnotations {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				switch k {
				case "proto_number", "proto_type", "edm_type", "odata_context", "avro_logical_type", "avro_custom_metadata":
					report.AddEntry(uir.ConversionLossy, path, "metadata", fmt.Sprintf("%s annotation has no guaranteed representation in %s", k, target))
				}
			}
		}
		return true
	}) {
		reportAnalysisLimit(report)
		return
	}
	if !walkReport(projected, "$", budget, func(n *uir.Node, path string) bool {
		if target == "json" || target == "odata" || target == "graphql" || target == "graphql_sdl" {
			if n.Type == uir.TypeBytes {
				report.AddEntry(uir.ConversionSafeCoerce, path, "coercion", "binary bytes represented as base64 text")
			}
			if n.Type.IsInteger() {
				switch v := n.Value.(type) {
				case int64:
					if v > 1<<53-1 || v < -(1<<53-1) {
						report.AddEntry(uir.ConversionSafeCoerce, path, "precision", "integer exceeds interoperable IEEE-754 JSON safe range; emitted as exact decimal integer")
					}
				case uint64:
					if v > 1<<53-1 {
						report.AddEntry(uir.ConversionSafeCoerce, path, "precision", "integer exceeds interoperable IEEE-754 JSON safe range; emitted as exact decimal integer")
					}
				}
			}
		}
		if target == "protobuf" && (n.Type == uir.TypeNull || n.Presence == uir.PresenceNull) {
			report.AddEntry(uir.ConversionLossy, path, "presence", "protobuf omits explicit null values")
		}
		if target == "protobuf" && path != "$" && n.Annotation("proto_number") == "" && n.Parent != nil && n.Parent.Type == uir.TypeMap {
			report.AddEntry(uir.ConversionLossy, path, "metadata", "field number inferred from declaration order; source field name is not represented in the wire payload")
		}
		if target == "protobuf" && n.Type == uir.TypeMap {
			if !budget.spend(len(n.Children)) {
				return false
			}
			seen := make(map[string]bool, len(n.Children))
			for _, child := range n.Children {
				if len(child.Key) > 8192-len(path) {
					return false
				}
				if seen[child.Key] {
					report.AddEntry(uir.ConversionLossy, uir.FieldPath(path, child.Key), "shape", "duplicate protobuf field key may be collapsed during projection or encoding")
				}
				seen[child.Key] = true
			}
		}
		if target == "capnproto" && n.Parent != nil && n.Parent.Type == uir.TypeMap && n.Annotation("capnp_ordinal") == "" {
			report.AddEntry(uir.ConversionLossy, path, "metadata", "schema-free Cap'n Proto layout cannot retain field identity")
		}
		if container {
			if n.Type == uir.TypeNull || n.Presence == uir.PresenceMissing || n.Presence == uir.PresenceNull {
				if target != "avro" {
					report.AddEntry(uir.ConversionLossy, path, "presence", "columnar format replaces null/missing with a type zero value")
				}
			}
			if n.Type == uir.TypeMap && n.Parent != nil && n.Parent.Type == uir.TypeMap || n.Type == uir.TypeArray && n.Parent != nil {
				report.AddEntry(uir.ConversionLossy, path, "shape", "nested structures are not supported by the flat container codec")
			}
			if v, ok := n.Value.(uint64); ok && v > math.MaxInt64 {
				report.AddEntry(uir.ConversionLossy, path, "precision", "unsigned integer exceeds signed 64-bit container range")
			}
			if v, ok := n.Value.(uint32); ok && v > math.MaxInt32 && target != "avro" {
				report.AddEntry(uir.ConversionLossy, path, "precision", "unsigned integer exceeds signed 32-bit container range")
			}
			if n.Type == uir.TypeBytes && target == "parquet" {
				report.AddEntry(uir.ConversionLossy, path, "coercion", "Omni Parquet byte arrays decode as strings")
			}
			if target == "avro" && n.Parent != nil && n.Parent.Type == uir.TypeMap && avroWireName(n.Key) != n.Key {
				report.AddEntry(uir.ConversionSafeCoerce, path, "rename", "Avro field name escaped; original preserved in Omni-specific schema metadata")
			}
		}
		return true
	}) {
		reportAnalysisLimit(report)
	}
}

func walkReport(n *uir.Node, path string, budget *analysisBudget, visit func(*uir.Node, string) bool) bool {
	// UIR may contain larger/deeper trees than binary format limits.
	var walk func(*uir.Node, string, int) bool
	walk = func(n *uir.Node, path string, depth int) bool {
		if n == nil {
			return true
		}
		if depth > 512 || len(path) > 8192 || !budget.spend(1) || !budget.spend(len(n.Children)) || !visit(n, path) {
			return false
		}
		for i, child := range n.Children {
			if child == nil {
				continue
			}
			var childPath string
			if n.Type == uir.TypeArray {
				childPath = fmt.Sprintf("%s[%d]", path, i)
			} else {
				if len(child.Key) > 8192-len(path) {
					return false
				}
				childPath = uir.FieldPath(path, child.Key)
			}
			if !walk(child, childPath, depth+1) {
				return false
			}
		}
		return true
	}
	return walk(n, path, 0)
}
