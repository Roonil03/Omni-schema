package uir

import (
	"fmt"
	"strings"
	"testing"
)

func TestProjectionArrayPreservesNullableElements(t *testing.T) {
	for _, required := range []bool{false, true} {
		t.Run(fmt.Sprintf("required=%v", required), func(t *testing.T) {
			schema := NewNode(TypeMap, "Root", nil)
			array := NewNode(TypeArray, "values", nil)
			array.ElementType = TypeInt32
			inner := NewNode(TypeInt32, "element", nil)
			inner.TypeExpr = NamedType("Int")
			if required {
				inner.TypeExpr = NonNullOf(inner.TypeExpr)
			}
			array.TypeExpr = ListOf(inner.TypeExpr)
			array.AddChild(inner)
			schema.AddChild(array)
			data := NewNode(TypeMap, "Root", nil)
			values := NewNode(TypeArray, "values", nil)
			values.AddChild(NewNode(TypeInt64, "0", int64(7)))
			values.AddChild(NewNode(TypeNull, "1", nil))
			values.AddChild(NewNode(TypeInt64, "2", int64(0)))
			data.AddChild(values)
			opts := DefaultProjectOptions()
			projected, err := Project(data, schema, opts)
			if required {
				if err == nil || !strings.Contains(err.Error(), `$["values"][1]`) {
					t.Fatalf("expected indexed null rejection, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := projected.ChildByKey("values").Children
			if len(got) != 3 || got[0].Value != int32(7) || got[1].Type != TypeNull || got[1].Presence != PresenceNull || got[1].Value != nil || got[2].Value != int32(0) || opts.Report.Lossy {
				t.Fatalf("null did not remain distinct from zero: %#v (%+v)", got, opts.Report)
			}
		})
	}
}

func TestProjectionNestedNullableListAndObject(t *testing.T) {
	schema := NewNode(TypeMap, "Root", nil)
	outer := NewNode(TypeArray, "items", nil)
	outer.ElementType = TypeArray
	inner := NewNode(TypeArray, "element", nil)
	inner.ElementType = TypeInt32
	inner.AddChild(NewNode(TypeInt32, "element", nil))
	outer.AddChild(inner)
	schema.AddChild(outer)
	schema.AddChild(NewNode(TypeMap, "object", nil))
	data := NewNode(TypeMap, "Root", nil)
	values := NewNode(TypeArray, "items", nil)
	values.AddChild(NewNode(TypeNull, "0", nil))
	nested := NewNode(TypeArray, "1", nil)
	nested.AddChild(NewNode(TypeNull, "0", nil))
	values.AddChild(nested)
	data.AddChild(values)
	data.AddChild(NewNode(TypeNull, "object", nil))
	got, err := Project(data, schema)
	if err != nil {
		t.Fatal(err)
	}
	children := got.ChildByKey("items").Children
	if children[0].Type != TypeNull || children[1].Children[0].Type != TypeNull || got.ChildByKey("object").Type != TypeNull {
		t.Fatal("nullable list or object substituted for explicit null")
	}
}

func TestIntegerToBooleanReportDistinguishesBinaryValues(t *testing.T) {
	for _, n := range []int64{0, 1, 2, -1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			schema := NewNode(TypeMap, "Root", nil)
			schema.AddChild(NewNode(TypeBoolean, "value", nil))
			data := NewNode(TypeMap, "Root", nil)
			data.AddChild(NewNode(TypeInt64, "value", n))
			opts := DefaultProjectOptions()
			got, err := Project(data, schema, opts)
			if err != nil {
				t.Fatal(err)
			}
			if got.ChildByKey("value").Value != (n != 0) || opts.Report.Lossy != (n != 0 && n != 1) || len(opts.Report.Entries) != 1 || opts.Report.Entries[0].Path != `$["value"]` {
				t.Fatalf("unexpected numeric Boolean conversion: %+v", opts.Report)
			}
		})
	}
}

func TestPlanCacheKeyIsUnambiguous(t *testing.T) {
	a := PlanCacheKey("a", "b:c", "d", "e", "x", "y")
	b := PlanCacheKey("a", "c", "d", "e", "x:b", "y")
	if a == b {
		t.Fatal("plan cache key must distinguish component boundaries")
	}
	if PlanCacheKey("\xff", "", "", "", "", "") == PlanCacheKey("\xfe", "", "", "", "", "") {
		t.Fatal("plan cache key must distinguish arbitrary bytes")
	}
}

func TestPlanCacheBoundsAndRequestLocalOptions(t *testing.T) {
	target := NewNode(TypeString, "Root", nil)
	data := NewNode(TypeInt64, "Root", int64(1))
	a, b := DefaultProjectOptions(), DefaultProjectOptions()
	b.EmitNullForMissing = true
	key := PlanCacheKey("a", "", "b", "", "1", "2")
	first := GetOrCompilePlan(key, data, target, a)
	second := GetOrCompilePlan(key, data, target, b)
	if first == second || second.Options.Report != b.Report || !second.Options.EmitNullForMissing || first.Options.EmitNullForMissing {
		t.Fatal("cached transformation plan leaked request-local options")
	}
	if _, err := ApplyPlan(data, first); err != nil {
		t.Fatal(err)
	}
	if len(a.Report.Entries) == 0 || len(b.Report.Entries) != 0 {
		t.Fatal("report unexpectedly shared between plans")
	}
	for i := 0; i < maxCachedPlans+20; i++ {
		GetOrCompilePlan(fmt.Sprintf("bounded-%d", i), data, target, b)
		planCache.Lock()
		if len(planCache.entries) > maxCachedPlans {
			planCache.Unlock()
			t.Fatal("unbounded transformation plan cache")
		}
		planCache.Unlock()
	}
}

func TestProjectionRejectsDenseSchemaExpansion(t *testing.T) {
	schema := NewNode(TypeArray, "Root", nil)
	schema.ElementType = TypeMap
	rowSchema := NewNode(TypeMap, "element", nil)
	for i := 0; i < 1000; i++ {
		rowSchema.AddChild(NewNode(TypeInt32, fmt.Sprint(i), nil))
	}
	schema.AddChild(rowSchema)
	data := NewNode(TypeArray, "Root", nil)
	for i := 0; i < 1000; i++ {
		data.AddChild(NewNode(TypeMap, fmt.Sprint(i), nil))
	}
	opts := DefaultProjectOptions()
	opts.EmitNullForMissing = true
	if _, err := Project(data, schema, opts); err == nil || !strings.Contains(err.Error(), "complexity limit") {
		t.Fatalf("expected bounded projection failure, got %v", err)
	}
}
