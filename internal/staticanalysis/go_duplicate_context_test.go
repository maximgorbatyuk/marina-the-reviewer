package staticanalysis

import (
	"strings"
	"testing"
)

func TestGoDuplicateSyntaxContext(t *testing.T) {
	const damaged = "package sample\nvar = 1\n"
	const method = "func check(n int) int {\n n++\n n *= 3\n return n\n}\n"
	const target = "package sample\n" + method + "var s = \"target\"\n"
	tests := []struct {
		name, other string
		rule        RuleID
		want        Status
	}{
		{"different method", "func old(){ println(3) }", DuplicateMethods, Complete},
		{"possible method", method, DuplicateMethods, Partial},
		{"different block", "func old(){\n println(3)\n println(5)\n}", DuplicateCodeBlocks, Complete},
		{"possible block", "func old(){\n n++\n n *= 3\n return n\n}", DuplicateCodeBlocks, Partial},
		{"different literal", "var x = \"unrelated\"", DuplicateStringLiterals, Complete},
		{"possible literal", "var x = \"targ\\u0065t\"", DuplicateStringLiterals, Partial},
		{"invalid token", "var x = \"unterminated", DuplicateStringLiterals, Partial},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			context := damaged + test.other + "\n"
			policy := goEvidencePolicy(test.rule)
			rule := policy.Rule(Go, DuplicateCodeBlocks)
			rule.Threshold = 3
			policy.Rules[Go][DuplicateCodeBlocks] = rule
			base := map[string]string{"context.go": context}
			head := map[string]string{"context.go": context, "new.go": target}
			report := pinnedStructuralResult(t, base, head, policy)
			if report.Status != test.want || len(report.Findings) != 0 {
				t.Fatalf("status %s, findings %d, want %s and 0", report.Status, len(report.Findings), test.want)
			}
		})
	}
}

func TestGoChangedSyntaxErrorStillLimitsCoverage(t *testing.T) {
	files := map[string]string{"invalid.go": "package sample\nvar = 1\n"}
	report := pinnedStructuralResult(t, nil, files, goEvidencePolicy(DuplicateMethods))
	if report.Status != Partial || report.Coverage[0].Reason != "go_syntax_incomplete" {
		t.Fatalf("changed file lost its parse error: %+v", report.Coverage)
	}
}

func TestGoDuplicateSyntaxContextImpossibleMatches(t *testing.T) {
	multiline := "`" + strings.Repeat("one ", 1024) + "\ntwo\nthree\nfour\nfive\nsix\nseven\neight\nnine\nten`"
	tests := []struct {
		name, context, target string
		rule                  RuleID
		want                  Status
	}{
		{"short literal", "var old = \"é界🙂x\"", "var newer = \"é界🙂x\"", DuplicateStringLiterals, Complete},
		{"minimum-length literal", "var old = \"é界🙂xy\"", "var newer = \"é界🙂xy\"", DuplicateStringLiterals, Partial},
		{"empty method", "func old() {}", "func newer() {}", DuplicateMethods, Complete},
		{"empty nested block", "func old() { {} }", "func newer() { {} }", DuplicateMethods, Complete},
		{"insufficient target lines", "func old(){\n println(\n\n\n\n\n\n\n\n\n\n1)\n}", "func newer(){ println(\n1) }",
			DuplicateCodeBlocks, Complete},
		{"raw string with significant lines", "var x = " + strings.ReplaceAll(multiline, "\n", "\r\n"),
			"var y = " + multiline, DuplicateCodeBlocks, Partial},
		{"raw string with blank lines", "var x = `one\n\n\n\n\n\n\n\n\n\nten`",
			"var y = `one\n\n\n\n\n\n\n\n\n\nten`", DuplicateCodeBlocks, Complete},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			context := "package sample\nvar = 1\n" + test.context + "\n"
			base := map[string]string{"context.go": context}
			head := map[string]string{
				"context.go": context, "new.go": "package sample\n" + test.target + "\n",
				"unrelated.go": "package sample\nvar independent = 0\n",
			}
			policy := goEvidencePolicy(test.rule)
			policy.MinDuplicateStringLength[Go] = 5
			report := pinnedStructuralResult(t, base, head, policy)
			if report.Status != test.want || len(report.Findings) != 0 {
				t.Fatalf("status %s, findings %d, want %s and 0", report.Status, len(report.Findings), test.want)
			}
			for _, file := range report.Coverage {
				if file.Path == "unrelated.go" && file.Status != coverageChecked {
					t.Fatalf("unrelated file lost coverage: %+v", file)
				}
			}
		})
	}
}
