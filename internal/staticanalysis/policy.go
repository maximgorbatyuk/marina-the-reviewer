package staticanalysis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"strings"
)

// RuleID identifies a rule across configuration and reports.
type RuleID string

// Rule IDs stay stable when users override the default policy.
const (
	MaxLineLength            RuleID = "MAX_LINE_LENGTH"
	TrailingWhitespace       RuleID = "TRAILING_WHITESPACE"
	MaxConsecutiveBlankLines RuleID = "MAX_CONSECUTIVE_BLANK_LINES"
	MissingFinalNewline      RuleID = "MISSING_FINAL_NEWLINE"
)

// Severity describes the configured importance of a finding.
type Severity string

// Severity names are shared by findings, policy and CLI thresholds.
const (
	Info     Severity = "info"
	Warning  Severity = "warning"
	Error    Severity = "error"
	Critical Severity = "critical"
)

// Bound describes which side of a threshold may produce a finding.
type Bound string

// Numeric rules may use either side of a threshold as the permitted range.
const (
	UpperBound Bound = "maximum"
	LowerBound Bound = "minimum"
)

// RuleSettings contains the effective settings for one rule and language.
type RuleSettings struct {
	Enabled   bool     `json:"enabled"`
	Severity  Severity `json:"severity"`
	Threshold int      `json:"threshold"`
}

// Policy records resolved settings so analysis can be reproduced on resume.
type Policy struct {
	Rules map[Language]map[RuleID]RuleSettings `json:"rules"`
}

type ruleDefinition struct {
	id           RuleID
	description  string
	bound        Bound
	minimum      int
	maximum      int
	defaultValue RuleSettings
}

var ruleDefinitions = [...]ruleDefinition{
	{
		id:          MaxLineLength,
		description: "Maximum physical line length in Unicode code points.",
		bound:       UpperBound,
		maximum:     maximumFormattingThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultFormattingEnabled, Severity: defaultFormattingSeverity, Threshold: defaultMaxLineLength,
		},
	},
	{
		id:          TrailingWhitespace,
		description: "Spaces or tabs at the end of a line.",
		defaultValue: RuleSettings{
			Enabled: defaultFormattingEnabled, Severity: defaultFormattingSeverity,
		},
	},
	{
		id:          MaxConsecutiveBlankLines,
		description: "Maximum consecutive empty or whitespace-only lines.",
		bound:       UpperBound,
		maximum:     maximumFormattingThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultFormattingEnabled, Severity: defaultFormattingSeverity, Threshold: defaultMaxConsecutiveBlankLines,
		},
	},
	{
		id:          MissingFinalNewline,
		description: "Missing final LF or CRLF in a nonempty file.",
		defaultValue: RuleSettings{
			Enabled: defaultFormattingEnabled, Severity: defaultFormattingSeverity,
		},
	},
}

func (rule ruleDefinition) key() string {
	return strings.ToLower(string(rule.id))
}

func ruleByKey(key string) (ruleDefinition, bool) {
	for _, rule := range ruleDefinitions {
		if rule.key() == key {
			return rule, true
		}
	}
	return ruleDefinition{}, false
}

// RuleIDs returns the rules in registration order.
func RuleIDs() []RuleID {
	ids := make([]RuleID, 0, len(ruleDefinitions))
	for _, rule := range ruleDefinitions {
		ids = append(ids, rule.id)
	}
	return ids
}

// DefaultPolicy returns a new policy with the built-in settings.
func DefaultPolicy() Policy {
	return policyFromRules(defaultRules())
}

func defaultRules() map[RuleID]RuleSettings {
	rules := make(map[RuleID]RuleSettings, len(ruleDefinitions))
	for _, rule := range ruleDefinitions {
		rules[rule.id] = rule.defaultValue
	}
	return rules
}

func policyFromRules(base map[RuleID]RuleSettings) Policy {
	languages := SupportedLanguages()
	policy := Policy{Rules: make(map[Language]map[RuleID]RuleSettings, len(languages))}
	for _, language := range languages {
		policy.Rules[language] = maps.Clone(base)
	}
	return policy
}

// Rule returns the resolved settings for one rule and language.
func (p Policy) Rule(language Language, id RuleID) RuleSettings {
	return p.Rules[language][id]
}

// Validate checks a resolved policy loaded from persistent storage.
func (p Policy) Validate() error {
	languages := SupportedLanguages()
	if len(p.Rules) != len(languages) {
		return errors.New("static policy has an invalid language set")
	}
	for _, language := range languages {
		settings := p.Rules[language]
		if len(settings) != len(ruleDefinitions) {
			return errors.New("static policy has an invalid rule set")
		}
		for _, rule := range ruleDefinitions {
			current, exists := settings[rule.id]
			if !exists || !validSeverity(current.Severity) || !rule.validThreshold(int64(current.Threshold)) {
				return errors.New("static policy has invalid rule settings")
			}
		}
	}
	return nil
}

func validSeverity(severity Severity) bool {
	switch severity {
	case Info, Warning, Error, Critical:
		return true
	default:
		return false
	}
}

func (rule ruleDefinition) validThreshold(value int64) bool {
	return value >= int64(rule.minimum) && value <= int64(rule.maximum)
}

// Hash identifies a resolved policy by its canonical JSON.
func (p Policy) Hash() string {
	encoded, err := json.Marshal(p)
	if err != nil {
		return ""
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}
