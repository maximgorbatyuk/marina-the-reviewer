package staticanalysis

import (
	"slices"
	"strings"
	"testing"
)

func TestStaticFormattingByLanguage(t *testing.T) {
	clean := strings.Repeat("é", 120) + "\n\n\n// end\n"
	bad := strings.Repeat("é", 121) + "\n \t\n\n\n// end"
	for _, language := range SupportedLanguages() {
		t.Run(string(language), func(t *testing.T) {
			policy := DefaultPolicy()
			assertStaticFormattingRules(t, language, policy, bad)
			assertClearStaticFormatting(t, language, policy, textComparison{head: clean})
			assertClearStaticFormatting(t, language, policy, textComparison{base: &bad, head: bad})
			for _, id := range formattingRuleIDs() {
				settings := policy.Rule(language, id)
				settings.Enabled = false
				policy.Rules[language][id] = settings
			}
			assertClearStaticFormatting(t, language, policy, textComparison{head: bad})
		})
	}
}

func assertStaticFormattingRules(t *testing.T, language Language, policy Policy, source string) {
	t.Helper()
	findings, limits, err := compareText(t.Context(), policy, language, textComparison{head: source})
	formatting := formattingRuleIDs()
	if err != nil || len(limits) != 0 || len(findings) != len(formatting) {
		t.Fatalf("expected all formatting rules, got %+v, limits %v, error %v", findings, limits, err)
	}
	for _, id := range formatting {
		if !slices.ContainsFunc(findings, func(finding Finding) bool { return finding.RuleID == id }) {
			t.Errorf("missing %s", id)
		}
	}
}

func assertClearStaticFormatting(t *testing.T, language Language, policy Policy, comparison textComparison) {
	t.Helper()
	findings, limits, err := compareText(t.Context(), policy, language, comparison)
	if err != nil || len(limits) != 0 || len(findings) != 0 {
		t.Fatalf("unexpected findings %+v, limits %v, error %v", findings, limits, err)
	}
}
