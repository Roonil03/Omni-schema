package registry

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"omni-schema/internal/uir"
)

func parseRoot(t *testing.T, format, raw string) *uir.Node {
	t.Helper()
	n, err := rebuildRoot(&SchemaMetadata{Format: format, RawContent: []byte(raw)})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestFormatAwareCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name, format, old, new, classification, path, direction string
	}{
		{"protobuf optional addition", "protobuf", `message User { int32 id = 1; }`, `message User { int32 id = 1; string label = 2; }`, "full", "", ""},
		{"protobuf required addition", "protobuf", `message User { int32 id = 1; }`, `message User { int32 id = 1; required string label = 2; }`, "forward", "User.label", "backward"},
		{"protobuf renumber", "protobuf", `message User { int32 id = 1; }`, `message User { int32 id = 2; }`, "breaking", "User.id", "backward"},
		{"protobuf reused tag", "protobuf", `message User { int32 id = 1; }`, `message User { int32 other = 1; }`, "breaking", "User.id", "backward"},
		{"protobuf zigzag", "protobuf", `message User { int32 id = 1; }`, `message User { sint32 id = 1; }`, "breaking", "User.id", "backward"},
		{"protobuf repeated", "protobuf", `message User { int32 id = 1; }`, `message User { repeated int32 id = 1; }`, "breaking", "User.id", "backward"},
		{"protobuf nested", "protobuf", `message User { message Profile { int32 id = 1; } Profile profile = 1; }`, `message User { message Profile { int32 id = 2; } Profile profile = 1; }`, "breaking", "User.Profile.id", "backward"},
		{"GraphQL output addition", "graphql", `type Query { id: ID! }`, `type Query { id: ID! name: String! }`, "backward", "Query.name", "forward"},
		{"GraphQL output weakening", "graphql", `type Query { users: [ID!]! }`, `type Query { users: [ID]! }`, "forward", "Query.users[]", "backward"},
		{"GraphQL required input", "graphql", `type Query { user: ID }`, `type Query { user(id: ID!): ID }`, "breaking", "Query.user.id", "backward"},
		{"GraphQL optional input", "graphql", `input Filter { term: String }`, `input Filter { term: String limit: Int }`, "backward", "Filter.limit", "forward"},
		{"GraphQL input strengthening", "graphql", `input Filter { term: String }`, `input Filter { term: String! }`, "forward", "Filter.term", "backward"},
		{"GraphQL enum change", "graphql", `enum State { A B }`, `enum State { A C }`, "breaking", "State.B", "backward"},
		{"Capnp ordinals", "capnproto", `struct User { id @0 :Int32; }`, `struct User { id @1 :Int32; }`, "breaking", "User.id", "backward"},
		{"Capnp scalar width", "capnproto", `struct User { id @0 :Int16; }`, `struct User { id @0 :Int32; }`, "breaking", "User.id", "backward"},
		{"JSON shapes", "json", `{"profile":{"id":1}}`, `{"profile":{"id":"x"}}`, "breaking", "$.profile.id", "backward"},
		{"JSON sample field addition", "json", `{"id":1}`, `{"id":2,"name":"x"}`, "forward", "$.name", "backward"},
		{"JSON sample values", "json", `{"id":1}`, `{"id":2}`, "full", "", ""},
		{"JSON nested list", "json", `{"items":[{"id":1}]}`, `{"items":[{"id":"x"}]}`, "breaking", "$.items[0].id", "backward"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := AssessCompatibility(tc.format, tc.format, parseRoot(t, tc.format, tc.old), parseRoot(t, tc.format, tc.new))
			if report.Classification != tc.classification {
				t.Fatalf("got %s, want %s: %+v", report.Classification, tc.classification, report)
			}
			if tc.path == "" {
				return
			}
			issues := report.Backward
			if tc.direction == "forward" {
				issues = report.Forward
			}
			for _, issue := range issues {
				if issue.Path == tc.path && issue.Direction == tc.direction && issue.Reason != "" {
					return
				}
			}
			t.Fatalf("missing %s issue at %s: %+v", tc.direction, tc.path, issues)
		})
	}
}

func TestPolicyChecksTransitiveHistoryAndRollsBack(t *testing.T) {
	r, path := newDiskRegistry(t)
	a := registerRaw(t, r, "X", "protobuf", `message User { int32 id = 1; }`, PolicyNone)
	b := registerRaw(t, r, "X", "protobuf", `message User { string id = 1; }`, PolicyNone)
	if err := r.Deprecate("X", a.Version); err != nil {
		t.Fatal(err)
	}
	before, disk := snapshot(t, r, "X"), readFile(t, path)
	raw := `message User { string id = 1; string label = 2; }`
	for _, policy := range []CompatibilityPolicy{PolicyBackward, PolicyForward, PolicyFull} {
		_, err := r.RegisterWithPolicy("X", "protobuf", []byte(raw), parseRoot(t, "protobuf", raw), policy)
		var rejected *CompatibilityError
		if !errors.As(err, &rejected) || rejected.Policy != policy || len(rejected.Issues) == 0 {
			t.Fatalf("expected %s rejection from deprecated history, got %v", policy, err)
		}
		for _, i := range rejected.Issues {
			if i.Version != a.Version || i.Path != "User.id" {
				t.Fatalf("issue did not identify conflicting historical path: %+v", i)
			}
		}
		if !bytes.Equal(before, snapshot(t, r, "X")) || !bytes.Equal(disk, readFile(t, path)) {
			t.Fatal("policy rejection mutated registry")
		}
	}
	active, _ := r.GetActive("X")
	if active.Version != b.Version {
		t.Fatal("active version changed on policy rejection")
	}
	// Policies are scoped to the full supplied registry name.
	registerRaw(t, r, "another/X", "protobuf", raw, PolicyFull)
	// The legacy default is deliberately permissive.
	m := registerRaw(t, r, "X", "protobuf", raw, PolicyNone)
	if !m.Active || len(r.List("X")) != 3 {
		t.Fatal("default policy unexpectedly rejected registration")
	}
}

func TestPolicyParsingAndCrossFormat(t *testing.T) {
	for _, value := range []string{"", "none", "Backward", " forward ", "FULL"} {
		if _, err := ParseCompatibilityPolicy(value); err != nil {
			t.Fatalf("policy %q: %v", value, err)
		}
	}
	if _, err := ParseCompatibilityPolicy("strict-ish"); err == nil {
		t.Fatal("accepted unknown policy")
	}
	report := AssessCompatibility("json", "avro", parseRoot(t, "json", `{"id":1}`), parseRoot(t, "avro", `{"id":1}`))
	if report.Classification != "breaking" || !strings.Contains(report.Backward[0].Reason, "format changed") {
		t.Fatalf("cross-format compatibility accepted: %+v", report)
	}
	r := NewRegistry()
	a := registerRaw(t, r, "X", "json", `{"id":1}`, PolicyNone)
	b := registerRaw(t, r, "X", "avro", `{"id":1}`, PolicyNone)
	if a.Version == b.Version || len(r.List("X")) != 2 {
		t.Fatal("permissive format change did not produce distinct versions")
	}
}
