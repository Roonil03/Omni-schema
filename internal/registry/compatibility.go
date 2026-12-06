package registry

import (
	"fmt"
	"sort"
	"strings"

	"omni-schema/internal/codec"
	"omni-schema/internal/uir"
)

// CompatibilityPolicy regulates new registrations against every stored version,
// including deprecated versions. None preserves the permissive default.
type CompatibilityPolicy string

const (
	PolicyNone     CompatibilityPolicy = "none"
	PolicyBackward CompatibilityPolicy = "backward"
	PolicyForward  CompatibilityPolicy = "forward"
	PolicyFull     CompatibilityPolicy = "full"
)

func ParseCompatibilityPolicy(value string) (CompatibilityPolicy, error) {
	switch p := CompatibilityPolicy(strings.ToLower(strings.TrimSpace(value))); p {
	case "", PolicyNone:
		return PolicyNone, nil
	case PolicyBackward, PolicyForward, PolicyFull:
		return p, nil
	default:
		return "", fmt.Errorf("invalid compatibility policy %q; expected none, backward, forward, or full", value)
	}
}

type CompatibilityIssue struct {
	Direction string `json:"direction"`
	Version   string `json:"version,omitempty"`
	Path      string `json:"path"`
	Reason    string `json:"reason"`
}

type CompatibilityError struct {
	Name   string               `json:"name"`
	Policy CompatibilityPolicy  `json:"policy"`
	Issues []CompatibilityIssue `json:"issues"`
}

func (e *CompatibilityError) Error() string {
	first := e.Issues[0]
	return fmt.Sprintf("%s compatibility rejected schema %s against version %s: %s at %s: %s (%d issue(s))",
		e.Policy, e.Name, first.Version, first.Direction, first.Path, first.Reason, len(e.Issues))
}

type CompatibilityReport struct {
	Classification string               `json:"classification"`
	Backward       []CompatibilityIssue `json:"backward"`
	Forward        []CompatibilityIssue `json:"forward"`
}

func checkHistory(name, format string, root *uir.Node, policy CompatibilityPolicy, previous []*SchemaMetadata) error {
	if policy == PolicyNone {
		return nil
	}
	err := &CompatibilityError{Name: name, Policy: policy}
	for _, version := range previous {
		report := AssessCompatibility(version.Format, format, version.Root, root)
		add := func(issues []CompatibilityIssue) {
			for _, i := range issues {
				i.Version = version.Version
				err.Issues = append(err.Issues, i)
			}
		}
		if policy == PolicyFull || policy == PolicyBackward {
			add(report.Backward)
		}
		if policy == PolicyFull || policy == PolicyForward {
			add(report.Forward)
		}
	}
	if len(err.Issues) != 0 {
		return err
	}
	return nil
}

// AssessCompatibility tests old data/new reader (backward), and new data/old
// reader (forward). For GraphQL, backward instead means old clients can use
// the new schema. These are conservative checks of the supported UIR subset,
// not a proof of compatibility with arbitrary external runtimes.
func AssessCompatibility(oldFormat, newFormat string, oldN, newN *uir.Node) CompatibilityReport {
	oldFormat, newFormat = codec.NormalizeFormat(oldFormat), codec.NormalizeFormat(newFormat)
	back := &compatCheck{direction: "backward", issues: []CompatibilityIssue{}}
	forward := &compatCheck{direction: "forward", issues: []CompatibilityIssue{}}
	if oldFormat != newFormat {
		for _, c := range []*compatCheck{back, forward} {
			c.issue("$", fmt.Sprintf("schema format changed from %s to %s", oldFormat, newFormat))
		}
	} else {
		back.compare(oldFormat, oldN, newN)
		forward.compare(oldFormat, newN, oldN)
	}
	report := CompatibilityReport{Backward: back.issues, Forward: forward.issues}
	switch {
	case len(report.Backward) == 0 && len(report.Forward) == 0:
		report.Classification = "full"
	case len(report.Backward) == 0:
		report.Classification = "backward"
	case len(report.Forward) == 0:
		report.Classification = "forward"
	default:
		report.Classification = "breaking"
	}
	return report
}

type compatCheck struct {
	direction    string
	issues       []CompatibilityIssue
	sampleBudget *int
}

func (c *compatCheck) issue(path, reason string) {
	if path == "" {
		path = "$"
	}
	c.issues = append(c.issues, CompatibilityIssue{Direction: c.direction, Path: path, Reason: reason})
}

func fieldPath(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

func sortedChildren(n *uir.Node) []*uir.Node {
	out := append([]*uir.Node(nil), n.Children...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out
}

func indexChildren(n *uir.Node) map[string]*uir.Node {
	out := make(map[string]*uir.Node, len(n.Children))
	for _, child := range n.Children {
		out[child.Key] = child
	}
	return out
}

func required(n *uir.Node) bool {
	return n.Cardinality == uir.CardinalityRequired || n.Annotation("nonNull") == "true"
}

func isSampleFormat(format string) bool {
	return format == "json" || format == "avro" || format == "odata"
}

func (c *compatCheck) compare(format string, writer, reader *uir.Node) {
	if writer == nil || reader == nil {
		c.issue("$", "schema is missing")
		return
	}
	switch format {
	case "graphql":
		c.graphql(writer, reader)
	case "protobuf", "capnproto":
		c.tagged(format, "", writer, reader)
	case "json", "avro", "odata":
		budget := 100000
		c.sampleBudget = &budget
		c.sample("$", writer, reader)
	default:
		c.issue("$", fmt.Sprintf("compatibility checks unavailable for format %q", format))
	}
}

// GraphQL compatibility models an existing client consuming a replacement
// service. Arguments and input fields are contravariant; output types are
// covariant, including nested list nullability.
func (c *compatCheck) graphql(old, replacement *uir.Node) {
	for _, def := range sortedChildren(old) {
		path := def.Key
		next := replacement.ChildByKey(def.Key)
		if next == nil {
			c.issue(path, "definition removed")
			continue
		}
		kind := def.Annotation("kind")
		if kind != next.Annotation("kind") {
			c.issue(path, "definition kind changed")
			continue
		}
		switch kind {
		case "input":
			c.gqlInputs(path, def, next)
		case "type", "interface":
			for _, f := range sortedChildren(def) {
				p := fieldPath(path, f.Key)
				n := next.ChildByKey(f.Key)
				if n == nil {
					c.issue(p, "output field removed")
					continue
				}
				// New output values must satisfy the old client's type.
				c.gqlType(p, n.TypeExpr, f.TypeExpr)
				c.gqlInputs(p, f, n)
			}
			for _, implemented := range strings.Split(def.Annotation("implements"), ",") {
				if implemented != "" && !contains(strings.Split(next.Annotation("implements"), ","), implemented) {
					c.issue(path, "implemented interface removed: "+implemented)
				}
			}
		case "union", "enum":
			// Without full input/output reachability analysis the safest
			// approximation is to preserve existing members in each direction.
			for _, member := range sortedChildren(def) {
				if next.ChildByKey(member.Key) == nil {
					c.issue(fieldPath(path, member.Key), "member removed")
				}
			}
		case "schema":
			for _, op := range []string{"query", "mutation", "subscription"} {
				if def.Annotation(op) != "" && def.Annotation(op) != next.Annotation(op) {
					c.issue(fieldPath(path, op), "root operation type changed")
				}
			}
		}
	}
}

func contains(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func (c *compatCheck) gqlInputs(path string, old, new *uir.Node) {
	input := func(n *uir.Node) bool {
		return old.Annotation("kind") == "input" || n.Annotation("kind") == "argument"
	}
	for _, f := range sortedChildren(old) {
		if !input(f) {
			continue
		}
		p := fieldPath(path, f.Key)
		n := new.ChildByKey(f.Key)
		if n == nil {
			c.issue(p, "input field or argument removed")
			continue
		}
		c.gqlType(p, f.TypeExpr, n.TypeExpr)
		// Omission of an input with a default was permitted even when the
		// declared type was non-null. A changed default can also change a
		// previously valid omitted input's meaning; reject conservatively.
		if before, after := f.Annotation("gql_default"), n.Annotation("gql_default"); before != after && (before != "" || !required(f)) {
			c.issue(p, "input default changed or removed")
		}
	}
	for _, f := range sortedChildren(new) {
		if input(f) && old.ChildByKey(f.Key) == nil && required(f) && f.DefaultValue == nil && f.Annotation("gql_default") == "" {
			c.issue(fieldPath(path, f.Key), "required input field or argument added")
		}
	}
}

// gqlType checks whether every source value is permitted by the target type
// expression, recursively through lists.
func (c *compatCheck) gqlType(path string, source, target *uir.TypeExpr) {
	if source == nil || target == nil {
		if source != target {
			c.issue(path, "type expression missing")
		}
		return
	}
	if target.IsNonNull() && !source.IsNonNull() {
		c.issue(path, fmt.Sprintf("nullable type %s is not accepted as %s", source, target))
	}
	source, target = source.UnwrapNonNull(), target.UnwrapNonNull()
	if source == nil || target == nil || source.Kind != target.Kind || source.Name != target.Name {
		c.issue(path, fmt.Sprintf("type changed from %s to %s", source, target))
		return
	}
	if source.Kind == uir.TypeExprList {
		c.gqlType(path+"[]", source.Of, target.Of)
	}
}

// tagged models protobuf/Cap'n Proto data compatibility. It checks field
// identity by both name and wire tag, requiredness, multiplicity, declared
// type and oneof membership. No protocol-unsafe integer coercions are allowed.
func (c *compatCheck) tagged(format, path string, writer, reader *uir.Node) {
	tag := "proto_number"
	typeKey := "proto_type"
	if format == "capnproto" {
		tag, typeKey = "capnp_ordinal", "capnp_type"
	}
	if writer.Type != reader.Type || writer.Annotation("kind") != reader.Annotation("kind") {
		c.issue(path, "definition kind or type changed")
		return
	}
	if path == "" && format == "protobuf" {
		for _, key := range []string{"syntax", "package"} {
			if writer.Annotation(key) != reader.Annotation(key) {
				c.issue("$", "protobuf "+key+" changed")
			}
		}
	}
	if writer.Annotation("kind") == "rpc" {
		for _, key := range []string{"request", "response"} {
			if writer.Annotation(key) != reader.Annotation(key) {
				c.issue(fieldPath(path, key), "RPC type changed")
			}
		}
	}
	readFields, writeFields := indexChildren(reader), indexChildren(writer)
	tagFields := make(map[string][]*uir.Node)
	for _, field := range sortedChildren(reader) {
		if number := field.Annotation(tag); number != "" {
			tagFields[number] = append(tagFields[number], field)
		}
	}
	for _, w := range sortedChildren(writer) {
		p := fieldPath(path, w.Key)
		if w.Annotation("kind") == "oneof" {
			// Lowering also exposes each member as a message child.
			continue
		}
		r := readFields[w.Key]
		number := w.Annotation(tag)
		if number != "" {
			for _, other := range tagFields[number] {
				if other != r {
					c.issue(p, fmt.Sprintf("wire tag %s reused by %s", number, other.Key))
				}
			}
			if r == nil {
				// Unknown writer fields are skippable. Reusing their numbers
				// under a new name above is conservatively rejected.
				continue
			}
			if r.Annotation(tag) != number {
				c.issue(p, fmt.Sprintf("wire tag changed from %s to %s", number, r.Annotation(tag)))
			}
			if w.Annotation(typeKey) != r.Annotation(typeKey) || w.Type != r.Type || w.ElementType != r.ElementType {
				c.issue(p, fmt.Sprintf("field type/cardinality changed from %s (%s) to %s (%s)", w.Annotation(typeKey), w.Type, r.Annotation(typeKey), r.Type))
			}
			if w.Annotation("oneof") != r.Annotation("oneof") {
				c.issue(p, "oneof membership changed")
			}
			if required(r) && !required(w) {
				c.issue(p, "optional writer field cannot satisfy a required reader field")
			}
			continue
		}
		if writer.Type == uir.TypeEnum {
			if r == nil || w.Annotation("enum_number") != r.Annotation("enum_number") {
				c.issue(p, "enum member removed or renumbered")
			}
			continue
		}
		if r == nil {
			c.issue(p, "named definition removed")
			continue
		}
		c.tagged(format, p, w, r)
	}
	for _, r := range sortedChildren(reader) {
		if r.Annotation(tag) != "" && required(r) && writeFields[r.Key] == nil {
			c.issue(fieldPath(path, r.Key), "required reader field added")
		}
	}
}

// Sample-shaped JSON, Avro and OData registrations do not encode full schema
// constraints in their UIR. Treat present object keys as required, ignore
// unknown writer keys, and compare every observed array item shape.
func (c *compatCheck) sample(path string, writer, reader *uir.Node) {
	if *c.sampleBudget <= 0 {
		c.issue(path, "sample compatibility comparison budget exceeded")
		return
	}
	*c.sampleBudget--
	if writer.Type != reader.Type {
		if writer.Type == uir.TypeInt32 && reader.Type == uir.TypeInt64 ||
			writer.Type == uir.TypeInt32 && reader.Type == uir.TypeFloat64 ||
			writer.Type == uir.TypeFloat32 && reader.Type == uir.TypeFloat64 {
			return
		}
		c.issue(path, fmt.Sprintf("writer type %s cannot satisfy reader type %s", writer.Type, reader.Type))
		return
	}
	switch writer.Type {
	case uir.TypeMap:
		writeFields := indexChildren(writer)
		for _, r := range sortedChildren(reader) {
			p := fieldPath(path, r.Key)
			w := writeFields[r.Key]
			if w == nil {
				c.issue(p, "reader field missing in writer sample")
				continue
			}
			c.sample(p, w, r)
			if *c.sampleBudget <= 0 {
				c.issue(path, "sample compatibility comparison budget exceeded")
				return
			}
		}
	case uir.TypeArray:
		if len(writer.Children) == 0 || len(reader.Children) == 0 {
			if len(writer.Children) != len(reader.Children) {
				c.issue(path+"[]", "cannot infer element compatibility from an empty array")
			}
			return
		}
		for i, w := range writer.Children {
			matched := false
			var failure []CompatibilityIssue
			for _, r := range reader.Children {
				probe := &compatCheck{direction: c.direction, sampleBudget: c.sampleBudget}
				probe.sample(fmt.Sprintf("%s[%d]", path, i), w, r)
				if *c.sampleBudget <= 0 {
					c.issue(path, "sample compatibility comparison budget exceeded")
					return
				}
				if len(probe.issues) == 0 {
					matched = true
					break
				}
				if failure == nil {
					failure = probe.issues
				}
			}
			if !matched {
				c.issues = append(c.issues, failure...)
			}
		}
	}
}
