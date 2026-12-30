package staticanalysis

import "testing"

func TestStaticGoMetricBoundaries(t *testing.T) {
	low, exact, high, higher := 2, 3, 4, 5
	for _, id := range structuralRuleIDs() {
		t.Run(string(id), func(t *testing.T) {
			for _, tc := range []struct {
				name     string
				base     *int
				head     int
				disabled bool
				want     bool
			}{
				{name: "new below limit", head: low},
				{name: "increased to limit", base: &low, head: exact},
				{name: "grew above limit", base: &exact, head: high, want: true},
				{name: "new above limit", head: high, want: true},
				{name: "unchanged above limit", base: &high, head: high},
				{name: "improved above limit", base: &higher, head: high},
				{name: "disabled", head: high, disabled: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					setting := RuleSettings{Enabled: !tc.disabled, Severity: Warning, Threshold: exact}
					finding, ok := structuralMetricFinding(id, setting, Range{StartLine: 1, StartColumn: 1, EndLine: 4, EndColumn: 2}, tc.base, tc.head)
					if ok != tc.want {
						t.Fatalf("finding = %t, want %t", ok, tc.want)
					}
					if !ok {
						return
					}
					if finding.Head == nil || *finding.Head != tc.head || finding.Base != tc.base ||
						finding.Threshold == nil || *finding.Threshold != (Threshold{Kind: UpperBound, Value: exact}) {
						t.Fatalf("unexpected evidence: %+v", finding)
					}
					if tc.base == nil && finding.Delta != nil || tc.base != nil && (finding.Delta == nil || *finding.Delta != tc.head-*tc.base) {
						t.Fatalf("unexpected delta: %v", finding.Delta)
					}
				})
			}
		})
	}
}

func TestStaticEvidenceCoverage(t *testing.T) {
	for _, tt := range []struct {
		path, source string
		rule         RuleID
	}{
		{"dynamic.js", "function add(a, b) { return a + b }\n", MaxBooleanParameters},
		{"outside.go", "package sample\nimport \"log\"\nfunc write() { log.Println(1) }\n", IgnoredError},
	} {
		t.Run(tt.path, func(t *testing.T) {
			report := pinnedStructuralResult(t, nil, map[string]string{tt.path: tt.source}, DefaultPolicy())
			if report.Status != Complete || len(report.Findings) != 0 || len(report.Coverage) != 1 || report.Coverage[0].Status != "checked" {
				t.Fatalf("status %s, findings %+v, coverage %+v", report.Status, report.Findings, report.Coverage)
			}
			for _, rule := range report.Coverage[0].Rules {
				if rule.RuleID == tt.rule && rule.Status == "limited" && rule.Reason != "" {
					return
				}
			}
			t.Errorf("missing evidence limitation for %s", tt.rule)
		})
	}
}

func TestStaticTechnicalEvidenceTakesPriority(t *testing.T) {
	for _, source := range []string{
		"package sample\nimport \"log\"\nfunc f() { log.Println(1); _ = missing.Check() }\n",
		"package sample\nimport \"log\"\nfunc f() { _ = missing.Check(); log.Println(1) }\n",
	} {
		report := pinnedStructuralResult(t, nil, map[string]string{"sample.go": source}, DefaultPolicy())
		if report.Status != Partial {
			t.Fatalf("expected partial coverage, got %s", report.Status)
		}
		for _, rule := range report.Coverage[0].Rules {
			if rule.RuleID == IgnoredError && (rule.EvidenceLimited || rule.Reason != "ignored_error_result_unverified") {
				t.Errorf("technical loss was hidden: %+v", rule)
			}
		}
	}
}
