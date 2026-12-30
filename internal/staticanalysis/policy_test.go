package staticanalysis

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestStaticPolicy(t *testing.T) {
	defaults := DefaultPolicy()
	if err := defaults.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, language := range SupportedLanguages() {
		for _, rule := range formattingRuleIDs() {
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

func TestStaticStructuralMetricPolicy(t *testing.T) {
	tests := []struct {
		id        RuleID
		threshold int
	}{
		{"MAX_FILE_LINES", 500},
		{"MAX_FUNCTION_LINES", 60},
		{"MAX_CYCLOMATIC_COMPLEXITY", 15},
		{"MAX_NESTING_DEPTH", 3},
		{"MAX_PARAMETERS", 5},
		{"MAX_BOOLEAN_OPERATORS", 3},
		{"MAX_COGNITIVE_COMPLEXITY", 15},
		{"MAX_NESTED_LOOPS", 2},
		{"MAX_LOCAL_VARIABLES", 10},
		{"MAX_SWITCH_CASES", 10},
		{"MAX_CALL_CHAIN_LENGTH", 4},
		{"MAX_BOOLEAN_PARAMETERS", 1},
		{"MAX_METHODS_PER_TYPE", 20},
		{"MAX_FIELDS_PER_TYPE", 15},
		{"MAX_DEPENDENCIES_PER_TYPE", 10},
		{"MAX_REFERENCED_TYPES", 20},
	}
	for _, test := range tests {
		t.Run(string(test.id), func(t *testing.T) {
			defaults := DefaultPolicy()
			want := RuleSettings{Enabled: true, Severity: Warning, Threshold: test.threshold}
			if settings := defaults.Rule(Go, test.id); settings != want {
				t.Errorf("default settings = %+v, want %+v", settings, want)
			}
			key := strings.ToLower(string(test.id))
			definition, ok := ruleByKey(key)
			if !ok || definition.id != test.id || definition.bound != UpperBound {
				t.Fatalf("invalid registry entry for %s: %+v", key, definition)
			}
			configuration := fmt.Sprintf(`%[1]s = 0
enabled.%[1]s = false
[languages.go]
%[1]s = 2147483647
severity.%[1]s = "error"
`, key)
			policy := loadTestPolicy(t, configuration)
			if err := policy.Validate(); err != nil {
				t.Fatal(err)
			}
			if got := policy.Rule(Go, test.id); got != (RuleSettings{Severity: Error, Threshold: 2147483647}) {
				t.Errorf("Go settings = %+v", got)
			}
			if got := policy.Rule(Java, test.id); got != (RuleSettings{Severity: Warning, Threshold: 0}) {
				t.Errorf("Java settings = %+v", got)
			}
			if got := DefaultPolicy().Rule(Go, test.id); got != want {
				t.Errorf("loading a policy changed the default settings: %+v", got)
			}
			for _, invalid := range []string{"-1", "2147483648"} {
				if _, err := parsePolicy([]byte(key + " = " + invalid)); err == nil {
					t.Errorf("accepted out-of-range %s = %s", key, invalid)
				}
			}
		})
	}
	var wantMetrics, wantTypes []RuleID
	for i, test := range tests {
		if i < len(tests)-4 {
			wantMetrics = append(wantMetrics, test.id)
		} else {
			wantTypes = append(wantTypes, test.id)
		}
	}
	wantFormatting := []RuleID{MaxLineLength, TrailingWhitespace, MaxConsecutiveBlankLines, MissingFinalNewline}
	wantBranches := []RuleID{DuplicateConditions, IdenticalBranches, DuplicateSwitchCases, EmptyCatch, EmptyConditionalBlock, NestedTernaryOperator}
	wantSemantic := []RuleID{UnreachableCode, SelfAssignment, IgnoredError, UnusedVariable, UnusedImport, RedundantBooleanComparison, UnnecessaryElse}
	wantDuplicates := []RuleID{DuplicateCodeBlocks, DuplicateMethods, DuplicateStringLiterals}
	wantStyle := []RuleID{NamingConvention, MagicNumber, CommentedOutCode, TodoFixme}
	wantRules := slices.Concat(wantFormatting, wantMetrics, wantBranches, wantTypes, wantSemantic, wantDuplicates, wantStyle)
	if !reflect.DeepEqual(structuralRuleIDs(), wantMetrics) || !reflect.DeepEqual(formattingRuleIDs(), wantFormatting) ||
		!reflect.DeepEqual(branchRuleIDs(), wantBranches) || !reflect.DeepEqual(typeRuleIDs(), wantTypes) ||
		!reflect.DeepEqual(semanticRuleIDs(), wantSemantic) || !reflect.DeepEqual(duplicateRuleIDs(), wantDuplicates) ||
		!reflect.DeepEqual(styleRuleIDs(), wantStyle) || !reflect.DeepEqual(RuleIDs(), wantRules) {
		t.Fatal("rule scopes do not partition the registered rules in order")
	}
	for _, id := range slices.Concat(wantBranches, wantSemantic, []RuleID{DuplicateMethods}, wantStyle) {
		if _, err := parsePolicy([]byte(strings.ToLower(string(id)) + " = 1")); err == nil {
			t.Errorf("accepted a numerical threshold for %s", id)
		}
	}
}

func TestStaticDuplicatePolicy(t *testing.T) {
	for _, test := range []struct {
		id                    RuleID
		minimum, defaultValue int
	}{{DuplicateCodeBlocks, 1, 10}, {DuplicateStringLiterals, 2, 3}} {
		key := strings.ToLower(string(test.id))
		entry, ok := ruleByKey(key)
		if !ok || entry.bound != LowerBound || entry.defaultValue.Threshold != test.defaultValue {
			t.Fatalf("unexpected definition: %+v", entry)
		}
		policy := loadTestPolicy(t, fmt.Sprintf("%[1]s = %[2]d\nenabled.%[1]s = false\n[languages.go]\n%[1]s = 17\nseverity.%[1]s = \"error\"\n", key, test.minimum))
		if got := policy.Rule(Go, test.id); got != (RuleSettings{Threshold: 17, Severity: Error}) {
			t.Errorf("invalid override of %s: %+v", key, got)
		}
		if got := policy.Rule(Java, test.id); got != (RuleSettings{Threshold: test.minimum, Severity: entry.defaultValue.Severity}) {
			t.Errorf("invalid minimum of %s: %+v", key, got)
		}
		if _, err := parsePolicy([]byte(fmt.Sprintf("%s = %d", key, test.minimum-1))); err == nil {
			t.Errorf("%s accepted a value below its minimum", key)
		}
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
