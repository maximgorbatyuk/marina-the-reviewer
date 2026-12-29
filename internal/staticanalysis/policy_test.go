package staticanalysis

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestStaticPolicy(t *testing.T) {
	defaults := DefaultPolicy()
	if err := defaults.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, language := range SupportedLanguages() {
		for _, rule := range RuleIDs() {
			settings := defaults.Rule(language, rule)
			if !settings.Enabled || settings.Severity != Info {
				t.Errorf("%s/%s default: %+v", language, rule, settings)
			}
		}
	}
	if got := defaults.Rule(Go, MaxLineLength).Threshold; got != 120 {
		t.Errorf("maximum line length = %d, want 120", got)
	}
	if got := defaults.Rule(Go, MaxConsecutiveBlankLines).Threshold; got != 2 {
		t.Errorf("maximum blank lines = %d, want 2", got)
	}

	first := loadTestPolicy(t, `max_line_length = 90
max_consecutive_blank_lines = 0
enabled.max_line_length = false
severity.max_line_length = "warning"

[languages.go]
max_line_length = 75
enabled.trailing_whitespace = false

[languages.java]
severity.max_line_length = "critical"
enabled.max_line_length = true
`)
	for _, test := range []struct {
		language Language
		rule     RuleID
		want     RuleSettings
	}{
		{Go, MaxLineLength, RuleSettings{Enabled: false, Severity: Warning, Threshold: 75}},
		{Java, MaxLineLength, RuleSettings{Enabled: true, Severity: Critical, Threshold: 90}},
		{Rust, MaxLineLength, RuleSettings{Enabled: false, Severity: Warning, Threshold: 90}},
		{Java, MaxConsecutiveBlankLines, RuleSettings{Enabled: true, Severity: Info, Threshold: 0}},
		{Go, TrailingWhitespace, RuleSettings{Enabled: false, Severity: Info}},
		{Java, TrailingWhitespace, RuleSettings{Enabled: true, Severity: Info}},
	} {
		if settings := first.Rule(test.language, test.rule); settings != test.want {
			t.Errorf("%s/%s = %+v, want %+v", test.language, test.rule, settings, test.want)
		}
	}
	if err := first.Validate(); err != nil {
		t.Fatal(err)
	}
	second := loadTestPolicy(t, "max_line_length = 24")
	if second.Rule(Go, MaxLineLength).Threshold != 24 || first.Rule(Go, MaxLineLength).Threshold != 75 ||
		!reflect.DeepEqual(defaults, DefaultPolicy()) {
		t.Fatal("independent policy loads affected each other")
	}
}

func TestStaticPolicyIdentity(t *testing.T) {
	first := loadTestPolicy(t, "# one\nmax_line_length = 99\nenabled.trailing_whitespace = false\n")
	second := loadTestPolicy(t, "# two\nenabled.trailing_whitespace = false\nmax_line_length = 99\n")
	if first.Hash() == "" || first.Hash() != second.Hash() || first.Hash() == DefaultPolicy().Hash() {
		t.Fatal("policy identity does not describe effective values")
	}
	stored, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	var reopened Policy
	if err := json.Unmarshal(stored, &reopened); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Validate(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, reopened) || reopened.Hash() != first.Hash() {
		t.Fatal("policy changed after serialization")
	}
	delete(reopened.Rules[Go], MaxLineLength)
	if err := reopened.Validate(); err == nil {
		t.Fatal("accepted an incomplete saved policy")
	}
}
