package staticanalysis

const (
	defaultMaxLineLength              = 120
	defaultMaxConsecutiveBlankLines   = 2
	defaultMaxFileLines               = 500
	defaultMaxFunctionLines           = 60
	defaultMaxCyclomaticComplexity    = 15
	defaultMaxNestingDepth            = 3
	defaultMaxParameters              = 5
	defaultMaxBooleanOperators        = 3
	defaultMaxCognitiveComplexity     = 15
	defaultMaxNestedLoops             = 2
	defaultMaxLocalVariables          = 10
	defaultMaxSwitchCases             = 10
	defaultMaxCallChainLength         = 4
	defaultMaxBooleanParameters       = 1
	defaultMaxMethodsPerType          = 20
	defaultMaxFieldsPerType           = 15
	defaultMaxDependenciesPerType     = 10
	defaultMaxReferencedTypes         = 20
	maximumRuleThreshold              = 1<<31 - 1
	defaultFormattingEnabled          = true
	defaultFormattingSeverity         = Info
	defaultStructuralMetricEnabled    = true
	defaultStructuralMetricSeverity   = Warning
	defaultBranchesEnabled            = true
	defaultBranchesSeverity           = Warning
	defaultSemanticEnabled            = true
	defaultSemanticSeverity           = Warning
	defaultSemanticStyleSeverity      = Info
	defaultDuplicateEnabled           = true
	defaultDuplicateSeverity          = Warning
	defaultDuplicateCodeBlockLines    = 10
	defaultDuplicateStringOccurrences = 3
	defaultDuplicateStringLength      = 4
)
