package staticanalysis

import (
	"strings"
	"testing"
)

func TestStaticFormattingByLanguage(t *testing.T) {
	clean := strings.Repeat("é", 120) + "\n\n\n// end\n"
	bad := strings.Repeat("é", 121) + "\n \t\n\n\n// end"
	for _, language := range SupportedLanguages() {
		t.Run(string(language), func(t *testing.T) {
			policy := DefaultPolicy()
			findings, complete, err := compareText(t.Context(), nil, bad, policy, language, nil)
			formatting := formattingRuleIDs()
			if err != nil || !complete || len(findings) != len(formatting) {
				t.Fatalf("expected all formatting rules, got %+v, complete %t, error %v", findings, complete, err)
			}
			seen := map[RuleID]bool{}
			for _, finding := range findings {
				seen[finding.RuleID] = true
			}
			for _, id := range formatting {
				if !seen[id] {
					t.Errorf("missing %s", id)
				}
				settings := policy.Rule(language, id)
				settings.Enabled = false
				policy.Rules[language][id] = settings
			}
			for _, target := range []struct {
				base   *string
				head   string
				policy Policy
			}{{nil, clean, DefaultPolicy()}, {&bad, bad, DefaultPolicy()}, {nil, bad, policy}} {
				findings, complete, err := compareText(t.Context(), target.base, target.head, target.policy, language, nil)
				if err != nil || !complete || len(findings) != 0 {
					t.Fatalf("unexpected findings %+v, complete %t, error %v", findings, complete, err)
				}
			}
		})
	}
}
