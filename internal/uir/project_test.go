package uir

import (
	"fmt"
	"strings"
	"testing"
)

func TestProjectNameMatchingPolicies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dataKey string
		wantKey string
		policy  NameMatchPolicy
		match   bool
	}{
		{"exact", "display_name", "display_name", NameMatchExact, true},
		{"exact rejects normalization", "display_name", "displayName", NameMatchExact, false},
		{"snake camel", "display_name", "displayName", NameMatchSnakeCamel, true},
		{"hyphen normalization", "display-name", "DisplayName", NameMatchSnakeCamel, true},
		{"snake camel preserves Unicode case", "résumé", "RÉSUMÉ", NameMatchSnakeCamel, false},
		{"fold retains normalization", "display_name", "displayName", NameMatchFold, true},
		{"fold accented letters", "résumé", "RÉSUMÉ", NameMatchFold, true},
		{"fold Kelvin sign", "K", "k", NameMatchFold, true},
		{"fold final sigma", "ς", "Σ", NameMatchFold, true},
		{"fold long s", "ſ", "S", NameMatchFold, true},
		{"fold does not expand runes", "ß", "ss", NameMatchFold, false},
		{"fold does not combine normalization", "RÉSUMÉ-name", "résuméName", NameMatchFold, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := NewNode(TypeMap, "record", nil)
			data.AddChild(NewNode(TypeString, tc.dataKey, "value"))
			schema := NewNode(TypeMap, "record", nil)
			schema.AddChild(NewNode(TypeString, tc.wantKey, nil))
			options := DefaultProjectOptions()
			options.NameMatch = tc.policy
			got, err := Project(data, schema, options)
			if err != nil {
				t.Fatal(err)
			}
			field := got.ChildByKey(tc.wantKey)
			if tc.match {
				if field == nil || field.Value != "value" {
					t.Fatalf("expected matching value, got %v", field)
				}
			} else if field != nil {
				t.Fatalf("unexpected match: %v", field)
			}
		})
	}
}

func TestProjectExplicitNamePrecedence(t *testing.T) {
	for _, policy := range []NameMatchPolicy{NameMatchExact, NameMatchSnakeCamel, NameMatchFold} {
		for _, tc := range []struct {
			name string
			keys []string
			want string
		}{
			{"exact before number and alias", []string{"displayName", "7", "legacy", "display_name", "DISPLAYNAME"}, "displayName"},
			{"number before alias", []string{"7", "legacy", "display_name", "DISPLAYNAME"}, "7"},
			{"alias before fallback", []string{"legacy", "display_name", "DISPLAYNAME"}, "legacy"},
		} {
			t.Run(fmt.Sprintf("%d/%s", policy, tc.name), func(t *testing.T) {
				data := NewNode(TypeMap, "record", nil)
				for _, key := range tc.keys {
					data.AddChild(NewNode(TypeString, key, key))
				}
				schema := NewNode(TypeMap, "record", nil)
				field := NewNode(TypeString, "displayName", nil)
				field.SetAnnotation("proto_number", "7")
				field.SetAnnotation("alias", "legacy")
				schema.AddChild(field)
				options := DefaultProjectOptions()
				options.NameMatch = policy
				got, err := Project(data, schema, options)
				if err != nil {
					t.Fatal(err)
				}
				if actual := got.ChildByKey(field.Key); actual == nil || actual.Value != tc.want {
					t.Fatalf("expected %q, got %v", tc.want, actual)
				}
			})
		}
	}
}

func TestProjectAmbiguousFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		keys   []string
		want   string
		policy NameMatchPolicy
	}{
		{"normalized collision", []string{"first_name", "first-name", "FIRSTNAME"}, "FirstName", NameMatchSnakeCamel},
		{"folded collision", []string{"σ", "ς"}, "Σ", NameMatchFold},
		{"normalized and folded disagree", []string{"k_", "K"}, "K", NameMatchFold},
		{"normalization ambiguous despite unique fold", []string{"first_name", "FIRSTNAME"}, "FirstName", NameMatchFold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for reverse := 0; reverse < 2; reverse++ {
				data := NewNode(TypeMap, "record", nil)
				for i := range tc.keys {
					if reverse != 0 {
						i = len(tc.keys) - 1 - i
					}
					data.AddChild(NewNode(TypeString, tc.keys[i], "value"))
				}
				schema := NewNode(TypeMap, "record", nil)
				schema.AddChild(NewNode(TypeString, tc.want, nil))
				options := DefaultProjectOptions()
				options.NameMatch = tc.policy
				for attempt := 0; attempt < 10; attempt++ {
					if _, err := Project(data, schema, options); err == nil || !strings.Contains(err.Error(), "ambiguous") || !strings.Contains(err.Error(), tc.want) {
						t.Fatalf("expected an ambiguity error naming %q, got %v", tc.want, err)
					}
				}
			}
		})
	}
}

func TestProjectFallbackUnknownFields(t *testing.T) {
	data := NewNode(TypeMap, "record", nil)
	data.AddChild(NewNode(TypeString, "display_name", "matched"))
	data.AddChild(NewNode(TypeString, "extra", "unknown"))
	schema := NewNode(TypeMap, "record", nil)
	schema.AddChild(NewNode(TypeString, "displayName", nil))
	options := DefaultProjectOptions()
	options.UnknownFields = UnknownFieldPreserve
	got, err := Project(data, schema, options)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Children) != 2 || got.ChildByKey("displayName") == nil || got.ChildByKey("extra") == nil {
		t.Fatalf("unexpected preserved fields: %v", got.Children)
	}
	options.UnknownFields = UnknownFieldStrict
	if _, err := Project(data, schema, options); err == nil || !strings.Contains(err.Error(), "extra") {
		t.Fatalf("expected unknown field extra, got %v", err)
	}
	data.Children = data.Children[:1]
	if _, err := Project(data, schema, options); err != nil {
		t.Fatalf("matched fallback was treated as unknown: %v", err)
	}
}

func BenchmarkProjectNameMatching(b *testing.B) {
	for _, width := range []int{16, 256, 4096} {
		b.Run(fmt.Sprintf("fields_%d", width), func(b *testing.B) {
			data := NewNode(TypeMap, "record", nil)
			schema := NewNode(TypeMap, "record", nil)
			for i := 0; i < width; i++ {
				data.AddChild(NewNode(TypeString, fmt.Sprintf("field_%d", i), "value"))
				schema.AddChild(NewNode(TypeString, fmt.Sprintf("Field%d", i), nil))
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := Project(data, schema); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestProjectNameMatchingPrecedence(t *testing.T) {
	data := NewNode(TypeMap, "record", nil)
	data.AddChild(NewNode(TypeString, "display_name", "exact"))
	data.AddChild(NewNode(TypeString, "displayName", "also normalized"))
	schema := NewNode(TypeMap, "record", nil)
	field := NewNode(TypeString, "display_name", nil)
	schema.AddChild(field)

	got, err := Project(data, schema)
	if err != nil {
		t.Fatal(err)
	}
	if exact := got.ChildByKey(field.Key); exact == nil || exact.Value != "exact" {
		t.Fatalf("exact match did not take precedence: %v", exact)
	}
	field.Key = "Display-Name"
	if _, err := Project(data, schema); err == nil {
		t.Fatal("projection accepted an ambiguous field name")
	}
}

func TestProjectUnicodeCaseFold(t *testing.T) {
	data := NewNode(TypeMap, "record", nil)
	data.AddChild(NewNode(TypeString, "résumé", "folded"))
	schema := NewNode(TypeMap, "record", nil)
	schema.AddChild(NewNode(TypeString, "RÉSUMÉ", nil))
	options := DefaultProjectOptions()
	options.NameMatch = NameMatchFold

	got, err := Project(data, schema, options)
	if err != nil {
		t.Fatal(err)
	}
	if field := got.ChildByKey("RÉSUMÉ"); field == nil || field.Value != "folded" {
		t.Fatalf("Unicode case fold yielded %v", field)
	}
}

func TestTypeExprNestedLists(t *testing.T) {
	expr := ParseGraphQLTypeExpr("[[User!]!]!")
	if expr.String() != "[[User!]!]!" {
		t.Fatalf("got %s", expr.String())
	}
	if expr.NamedLeaf() != "User" {
		t.Fatalf("leaf %s", expr.NamedLeaf())
	}
	if !expr.IsNonNull() {
		t.Fatal("outer should be non-null")
	}
}

func TestFloatToIntStrict(t *testing.T) {
	n := NewNode(TypeFloat64, "x", 12.9)
	_, _, err := coerceValue(n, TypeInt32, ProjectOptions{Lossiness: LossyStrict})
	if err == nil {
		t.Fatal("expected precision loss error")
	}
}

func TestUint64ToInt64Overflow(t *testing.T) {
	n := NewNode(TypeUInt64, "x", uint64(^uint64(0)))
	_, _, err := coerceValue(n, TypeInt64, ProjectOptions{Lossiness: LossyStrict})
	if err == nil {
		t.Fatal("expected overflow")
	}
}

func TestMissingRequired(t *testing.T) {
	schema := NewNode(TypeMap, "User", nil)
	id := NewNode(TypeString, "id", nil)
	id.SetAnnotation("nonNull", "true")
	schema.AddChild(id)
	data := NewNode(TypeMap, "User", nil)
	_, err := Project(data, schema, ProjectOptions{Lossiness: LossyStrict})
	if err == nil {
		t.Fatal("expected missing required")
	}
}

func TestDefaultValue(t *testing.T) {
	schema := NewNode(TypeMap, "User", nil)
	role := NewNode(TypeString, "role", nil)
	role.SetAnnotation("default", "guest")
	schema.AddChild(role)
	data := NewNode(TypeMap, "User", nil)
	out, err := Project(data, schema, ProjectOptions{Lossiness: LossySafe})
	if err != nil {
		t.Fatal(err)
	}
	if out.ChildByKey("role").Value != "guest" {
		t.Fatalf("default not applied: %#v", out.ChildByKey("role"))
	}
}
