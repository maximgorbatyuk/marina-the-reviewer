package staticanalysis

import "testing"

func TestGoReferencesUseTheLocalAliasTarget(t *testing.T) {
	const decl = "package sample\ntype A struct{}\ntype B struct{}\ntype C struct{}\n"
	policy := DefaultPolicy()
	setting := policy.Rule(Go, MaxReferencedTypes)
	setting.Threshold = 0
	policy.Rules[Go][MaxReferencedTypes] = setting
	for _, tc := range []struct {
		body string
		want int
	}{
		{"type B = int; _ = new(B); var x B; _ = x", 0},
		{"type B = A; _ = new(B)", 0},
		{"type B = C; _ = new(B); _ = new(C)", 1},
		{"_ = new(B); { type B = int; _ = new(B) }", 1},
	} {
		t.Run(tc.body, func(t *testing.T) {
			source := decl + "func (A) run() { " + tc.body + " }\n"
			result := pinnedStructuralResult(t, nil, map[string]string{"sample.go": source}, policy)
			got := 0
			for _, f := range result.Findings {
				if f.RuleID == MaxReferencedTypes && f.DeclaringType == "A" {
					got = *f.Head
				}
			}
			if got != tc.want || result.Status != Complete {
				t.Fatalf("got %d references and status %s, want %d references and complete coverage", got, result.Status, tc.want)
			}
		})
	}
}

func TestFormattingAcrossAMoveWithANewComment(t *testing.T) {
	const a, b = "package sample\nfunc first() {}\n", "package sample\nfunc second() {}\n"
	body := func(comment, whitespace string) string {
		return "func moved() int {\n\treturn 1 // " + comment + whitespace + "\n}\n"
	}
	for _, tc := range []struct {
		name, beforeSpace, afterSpace string
		want                          int
	}{{"existing whitespace", "  ", "  ", 0}, {"added whitespace", "", "  ", 1}, {"removed whitespace", "  ", "", 0}} {
		t.Run(tc.name, func(t *testing.T) {
			before := map[string]string{"a.go": a + body("base", tc.beforeSpace), "b.go": b}
			after := map[string]string{"a.go": a, "b.go": b + body("head", tc.afterSpace)}
			result := pinnedStructuralResult(t, before, after, DefaultPolicy())
			count := 0
			for _, f := range result.Findings {
				if f.RuleID == TrailingWhitespace {
					count++
					if f.Path != "b.go" || f.Range.StartLine != 4 {
						t.Errorf("unexpected finding %+v", f)
					}
				}
			}
			if count != tc.want || result.Status != Complete {
				t.Fatalf("got %d findings and status %s, want %d findings and complete coverage", count, result.Status, tc.want)
			}
		})
	}
}

func TestJavaScriptDynamicDocTypes(t *testing.T) {
	for _, tc := range []struct {
		name, status, reason string
		limited, violation   bool
	}{
		{"any", string(Complete), "dynamic_boolean_parameter_type_unproven", true, false},
		{"unknown", string(Complete), "dynamic_boolean_parameter_type_unproven", true, false},
		{"*", string(Complete), "dynamic_boolean_parameter_type_unproven", true, false},
		{"MissingType", string(Partial), "boolean_parameter_type_unproven", false, false},
		{"boolean", string(Complete), "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := "/**\n * @param {" + tc.name + "} a\n * @param {" + tc.name + "} b\n */\nfunction f(a,b){return [a,b];}\n"
			result := pinnedStructuralResult(t, nil, map[string]string{"source.js": source}, DefaultPolicy())
			if string(result.Status) != tc.status {
				t.Errorf("status %s, want %s", result.Status, tc.status)
			}
			for _, rule := range result.Coverage[0].Rules {
				if rule.RuleID == MaxBooleanParameters {
					if rule.Reason != tc.reason || rule.EvidenceLimited != tc.limited || (rule.Status == "violation") != tc.violation {
						t.Errorf("unexpected rule coverage %+v", rule)
					}
					return
				}
			}
			t.Error("missing MAX_BOOLEAN_PARAMETERS coverage")
		})
	}
}
