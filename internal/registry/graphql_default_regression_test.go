package registry

import (
	"errors"
	"strings"
	"testing"
)

func TestGraphQLDefaultsAffectCompatibilityAndVersion(t *testing.T) {
	for _, tc := range []struct{ old, replacement, path string }{
		{`type Query { value(limit: Int! = 10): Int }`, `type Query { value(limit: Int!): Int }`, "Query.value.limit"},
		{`input Filter { limit: Int! = -10 }`, `input Filter { limit: Int! }`, "Filter.limit"},
		{`type Query { value(limit: Int = 10): Int }`, `type Query { value(limit: Int = 20): Int }`, "Query.value.limit"},
	} {
		t.Run(tc.path+tc.old, func(t *testing.T) {
			r := NewRegistry()
			first := registerRaw(t, r, "query", "graphql", tc.old, PolicyNone)
			_, err := r.RegisterWithPolicy("query", "graphql", []byte(tc.replacement), parseRoot(t, "graphql", tc.replacement), PolicyBackward)
			var rejection *CompatibilityError
			if !errors.As(err, &rejection) || len(rejection.Issues) == 0 || rejection.Issues[0].Path != tc.path || !strings.Contains(rejection.Issues[0].Reason, "default") {
				t.Fatalf("backward policy accepted changed default: %v", err)
			}
			second := registerRaw(t, r, "query", "graphql", tc.replacement, PolicyNone)
			if first.Version == second.Version || len(r.List("query")) != 2 {
				t.Fatal("defaults did not contribute to semantic hash")
			}
		})
	}
}

func TestGraphQLRequiredArgumentAddedWithDefaultIsBackwardCompatible(t *testing.T) {
	old := parseRoot(t, "graphql", `type Query { value: Int }`)
	replacement := parseRoot(t, "graphql", `type Query { value(limit: Int! = 10): Int }`)
	if report := AssessCompatibility("graphql", "graphql", old, replacement); len(report.Backward) != 0 {
		t.Fatalf("defaulted argument can be omitted: %+v", report)
	}
}

func TestUnsupportedGraphQLDefaultsFailClosed(t *testing.T) {
	for _, raw := range []string{
		`type Query { value(limit: [Int] = [1,2]): Int }`,
		`input Filter { limit: Int! = null }`,
		`type Query { value: Int = 10 }`,
	} {
		if _, err := rebuildRoot(&SchemaMetadata{Format: "graphql", RawContent: []byte(raw)}); err == nil {
			t.Fatalf("accepted unsupported or invalid GraphQL default: %s", raw)
		}
	}
}
