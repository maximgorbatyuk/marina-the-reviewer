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
	MaxLineLength              RuleID = "MAX_LINE_LENGTH"
	TrailingWhitespace         RuleID = "TRAILING_WHITESPACE"
	MaxConsecutiveBlankLines   RuleID = "MAX_CONSECUTIVE_BLANK_LINES"
	MissingFinalNewline        RuleID = "MISSING_FINAL_NEWLINE"
	MaxFileLines               RuleID = "MAX_FILE_LINES"
	MaxFunctionLines           RuleID = "MAX_FUNCTION_LINES"
	MaxCyclomaticComplexity    RuleID = "MAX_CYCLOMATIC_COMPLEXITY"
	MaxNestingDepth            RuleID = "MAX_NESTING_DEPTH"
	MaxParameters              RuleID = "MAX_PARAMETERS"
	MaxBooleanOperators        RuleID = "MAX_BOOLEAN_OPERATORS"
	MaxCognitiveComplexity     RuleID = "MAX_COGNITIVE_COMPLEXITY"
	MaxNestedLoops             RuleID = "MAX_NESTED_LOOPS"
	MaxLocalVariables          RuleID = "MAX_LOCAL_VARIABLES"
	MaxSwitchCases             RuleID = "MAX_SWITCH_CASES"
	MaxCallChainLength         RuleID = "MAX_CALL_CHAIN_LENGTH"
	MaxBooleanParameters       RuleID = "MAX_BOOLEAN_PARAMETERS"
	MaxMethodsPerType          RuleID = "MAX_METHODS_PER_TYPE"
	MaxFieldsPerType           RuleID = "MAX_FIELDS_PER_TYPE"
	MaxDependenciesPerType     RuleID = "MAX_DEPENDENCIES_PER_TYPE"
	MaxReferencedTypes         RuleID = "MAX_REFERENCED_TYPES"
	DuplicateConditions        RuleID = "DUPLICATE_CONDITIONS"
	IdenticalBranches          RuleID = "IDENTICAL_BRANCHES"
	DuplicateSwitchCases       RuleID = "DUPLICATE_SWITCH_CASES"
	EmptyCatch                 RuleID = "EMPTY_CATCH"
	EmptyConditionalBlock      RuleID = "EMPTY_CONDITIONAL_BLOCK"
	NestedTernaryOperator      RuleID = "NESTED_TERNARY_OPERATOR"
	UnreachableCode            RuleID = "UNREACHABLE_CODE"
	SelfAssignment             RuleID = "SELF_ASSIGNMENT"
	IgnoredError               RuleID = "IGNORED_ERROR"
	UnusedVariable             RuleID = "UNUSED_VARIABLE"
	UnusedImport               RuleID = "UNUSED_IMPORT"
	RedundantBooleanComparison RuleID = "REDUNDANT_BOOLEAN_COMPARISON"
	UnnecessaryElse            RuleID = "UNNECESSARY_ELSE"
	DuplicateCodeBlocks        RuleID = "DUPLICATE_CODE_BLOCKS"
	DuplicateMethods           RuleID = "DUPLICATE_METHODS"
	DuplicateStringLiterals    RuleID = "DUPLICATE_STRING_LITERALS"
	NamingConvention           RuleID = "NAMING_CONVENTION"
	MagicNumber                RuleID = "MAGIC_NUMBER"
	CommentedOutCode           RuleID = "COMMENTED_OUT_CODE"
	TodoFixme                  RuleID = "TODO_FIXME"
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
	Rules                    map[Language]map[RuleID]RuleSettings `json:"rules"`
	MinDuplicateStringLength map[Language]int                     `json:"minDuplicateStringLength,omitempty"`
	AllowedMagicNumbers      map[Language][]string                `json:"allowedMagicNumbers,omitempty"`
	IncludeGenerated         bool                                 `json:"includeGenerated,omitempty"`
	IncludeVendor            bool                                 `json:"includeVendor,omitempty"`
	ExcludePathPrefixes      []string                             `json:"excludePathPrefixes,omitempty"`
}

type ruleGroup uint8

const (
	formattingRule ruleGroup = iota
	structuralRule
	branchRule
	typeRule
	semanticRule
	duplicateRule
	styleRule
)

type ruleDefinition struct {
	id           RuleID
	group        ruleGroup
	description  string
	bound        Bound
	minimum      int
	maximum      int
	defaultValue RuleSettings
}

var ruleDefinitions = [...]ruleDefinition{
	{
		id:          MaxLineLength,
		group:       formattingRule,
		description: "Maximum physical line length in Unicode code points.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultFormattingEnabled, Severity: defaultFormattingSeverity, Threshold: defaultMaxLineLength,
		},
	},
	{
		id:          TrailingWhitespace,
		group:       formattingRule,
		description: "Spaces or tabs at the end of a line.",
		defaultValue: RuleSettings{
			Enabled: defaultFormattingEnabled, Severity: defaultFormattingSeverity,
		},
	},
	{
		id:          MaxConsecutiveBlankLines,
		group:       formattingRule,
		description: "Maximum consecutive empty or whitespace-only lines.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultFormattingEnabled, Severity: defaultFormattingSeverity, Threshold: defaultMaxConsecutiveBlankLines,
		},
	},
	{
		id:          MissingFinalNewline,
		group:       formattingRule,
		description: "Missing final LF or CRLF in a nonempty file.",
		defaultValue: RuleSettings{
			Enabled: defaultFormattingEnabled, Severity: defaultFormattingSeverity,
		},
	},
	{
		id:          MaxFileLines,
		group:       structuralRule,
		description: "Maximum lines of code in a file.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxFileLines,
		},
	},
	{
		id:          MaxFunctionLines,
		group:       structuralRule,
		description: "Maximum lines of code in a function.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxFunctionLines,
		},
	},
	{
		id:          MaxCyclomaticComplexity,
		group:       structuralRule,
		description: "Maximum cyclomatic complexity of a function.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxCyclomaticComplexity,
		},
	},
	{
		id:          MaxNestingDepth,
		group:       structuralRule,
		description: "Maximum nesting depth of control structures in a function.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxNestingDepth,
		},
	},
	{
		id:          MaxParameters,
		group:       structuralRule,
		description: "Maximum input parameters of a function.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxParameters,
		},
	},
	{
		id:          MaxBooleanOperators,
		group:       structuralRule,
		description: "Maximum boolean operators in one expression.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxBooleanOperators,
		},
	},
	{
		id:          MaxCognitiveComplexity,
		group:       structuralRule,
		description: "Maximum cognitive complexity of a function.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxCognitiveComplexity,
		},
	},
	{
		id:          MaxNestedLoops,
		group:       structuralRule,
		description: "Maximum depth of nested loops, including the outer loop.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxNestedLoops,
		},
	},
	{
		id:          MaxLocalVariables,
		group:       structuralRule,
		description: "Maximum local variables declared in a function.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxLocalVariables,
		},
	},
	{
		id:          MaxSwitchCases,
		group:       structuralRule,
		description: "Maximum distinct branches in a switch or equivalent selection.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxSwitchCases,
		},
	},
	{
		id:          MaxCallChainLength,
		group:       structuralRule,
		description: "Maximum linked calls in a single chain.",
		bound:       UpperBound,
		maximum:     maximumRuleThreshold,
		defaultValue: RuleSettings{
			Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: defaultMaxCallChainLength,
		},
	},
	{MaxBooleanParameters, structuralRule, "Maximum parameters with a confirmed boolean type.", UpperBound, 0, maximumRuleThreshold, defaultTypeMetric(defaultMaxBooleanParameters)},
	{DuplicateConditions, branchRule, "Repeated stable conditions in the same chain.", "", 0, 0, defaultBranchRule()},
	{IdenticalBranches, branchRule, "Nonempty conditional branches with identical code.", "", 0, 0, defaultBranchRule()},
	{DuplicateSwitchCases, branchRule, "Separate selection branches with identical code.", "", 0, 0, defaultBranchRule()},
	{EmptyCatch, branchRule, "Catch blocks without executable instructions.", "", 0, 0, defaultBranchRule()},
	{EmptyConditionalBlock, branchRule, "Explicit conditional branches without executable instructions.", "", 0, 0, defaultBranchRule()},
	{NestedTernaryOperator, branchRule, "Ternary operators nested inside another ternary.", "", 0, 0, defaultBranchRule()},
	{MaxMethodsPerType, typeRule, "Maximum methods declared by a type.", UpperBound, 0, maximumRuleThreshold, defaultTypeMetric(defaultMaxMethodsPerType)},
	{MaxFieldsPerType, typeRule, "Maximum fields declared by a type.", UpperBound, 0, maximumRuleThreshold, defaultTypeMetric(defaultMaxFieldsPerType)},
	{MaxDependenciesPerType, typeRule, "Maximum direct dependencies of a type.", UpperBound, 0, maximumRuleThreshold, defaultTypeMetric(defaultMaxDependenciesPerType)},
	{MaxReferencedTypes, typeRule, "Maximum distinct types referenced by a declaration.", UpperBound, 0, maximumRuleThreshold, defaultTypeMetric(defaultMaxReferencedTypes)},
	{UnreachableCode, semanticRule, "Instructions beyond the proven control flow.", "", 0, 0, defaultSemanticRule(defaultSemanticSeverity)},
	{SelfAssignment, semanticRule, "Assignment to the same proven binding.", "", 0, 0, defaultSemanticRule(defaultSemanticSeverity)},
	{IgnoredError, semanticRule, "Discarded results with a proven Go error type.", "", 0, 0, defaultSemanticRule(defaultSemanticSeverity)},
	{UnusedVariable, semanticRule, "Local declarations without a reading reference.", "", 0, 0, defaultSemanticRule(defaultSemanticStyleSeverity)},
	{UnusedImport, semanticRule, "Unused explicit import bindings.", "", 0, 0, defaultSemanticRule(defaultSemanticStyleSeverity)},
	{RedundantBooleanComparison, semanticRule, "Boolean comparisons with an equivalent simpler expression.", "", 0, 0, defaultSemanticRule(defaultSemanticStyleSeverity)},
	{UnnecessaryElse, semanticRule, "Else branches after a definite function exit with preserved scope.", "", 0, 0, defaultSemanticRule(defaultSemanticStyleSeverity)},
	{DuplicateCodeBlocks, duplicateRule, "Minimum significant lines in matching code blocks.", LowerBound, 1, maximumRuleThreshold, defaultDuplicateRule(defaultDuplicateCodeBlockLines)},
	{DuplicateMethods, duplicateRule, "Repeated implementations of nonempty methods or functions.", "", 0, 0, defaultDuplicateRule(0)},
	{DuplicateStringLiterals, duplicateRule, "Minimum occurrences of the same nonempty string in one language.", LowerBound, 2, maximumRuleThreshold, RuleSettings{Enabled: defaultDuplicateEnabled, Severity: Info, Threshold: defaultDuplicateStringOccurrences}},
	{id: NamingConvention, group: styleRule, description: "Declaration names that differ from the language convention.", defaultValue: RuleSettings{Severity: Info}},
	{id: MagicNumber, group: styleRule, description: "Numeric literals in executable expressions outside the allowlist.", defaultValue: RuleSettings{Severity: Info}},
	{id: CommentedOutCode, group: styleRule, description: "Commented-out statements outside documentation.", defaultValue: RuleSettings{Severity: Info}},
	{id: TodoFixme, group: styleRule, description: "TODO or FIXME markers in source comments.", defaultValue: RuleSettings{Enabled: true, Severity: Info}},
}

func defaultDuplicateRule(threshold int) RuleSettings {
	return RuleSettings{Enabled: defaultDuplicateEnabled, Severity: defaultDuplicateSeverity, Threshold: threshold}
}

func defaultSemanticRule(severity Severity) RuleSettings {
	return RuleSettings{Enabled: defaultSemanticEnabled, Severity: severity}
}

func defaultTypeMetric(threshold int) RuleSettings {
	return RuleSettings{Enabled: defaultStructuralMetricEnabled, Severity: defaultStructuralMetricSeverity, Threshold: threshold}
}

func defaultBranchRule() RuleSettings {
	return RuleSettings{Enabled: defaultBranchesEnabled, Severity: defaultBranchesSeverity}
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

func formattingRuleIDs() []RuleID { return ruleIDsInGroup(formattingRule) }

func structuralRuleIDs() []RuleID { return ruleIDsInGroup(structuralRule) }

func branchRuleIDs() []RuleID { return ruleIDsInGroup(branchRule) }

func typeRuleIDs() []RuleID { return ruleIDsInGroup(typeRule) }

func semanticRuleIDs() []RuleID { return ruleIDsInGroup(semanticRule) }

func duplicateRuleIDs() []RuleID { return ruleIDsInGroup(duplicateRule) }

func styleRuleIDs() []RuleID { return ruleIDsInGroup(styleRule) }

func ruleIDsInGroup(group ruleGroup) []RuleID {
	var ids []RuleID
	for _, rule := range ruleDefinitions {
		if rule.group == group {
			ids = append(ids, rule.id)
		}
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
	policy := Policy{
		Rules:                    make(map[Language]map[RuleID]RuleSettings, len(languages)),
		MinDuplicateStringLength: make(map[Language]int, len(languages)),
	}
	for _, language := range languages {
		policy.Rules[language] = maps.Clone(base)
		policy.MinDuplicateStringLength[language] = defaultDuplicateStringLength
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
	for language, length := range p.MinDuplicateStringLength {
		if !IsSupportedLanguage(language) || length < 0 || length > maximumRuleThreshold {
			return errors.New("static policy has invalid duplicate string lengths")
		}
	}
	return p.validateStyleOptions()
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
