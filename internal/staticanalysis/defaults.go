package staticanalysis

const (
	defaultMaxLineLength            = 120
	defaultMaxConsecutiveBlankLines = 2
	defaultMaxFileLines             = 500
	defaultMaxFunctionLines         = 60
	defaultMaxCyclomaticComplexity  = 15
	defaultMaxNestingDepth          = 3
	defaultMaxParameters            = 5
	defaultMaxBooleanOperators      = 3
	defaultMaxCognitiveComplexity   = 15
	defaultMaxNestedLoops           = 2
	defaultMaxLocalVariables        = 10
	defaultMaxSwitchCases           = 10
	defaultMaxCallChainLength       = 4
	maximumRuleThreshold            = 1<<31 - 1
	defaultFormattingEnabled        = true
	defaultFormattingSeverity       = Info
	defaultStructuralMetricEnabled  = true
	defaultStructuralMetricSeverity = Warning
	defaultBranchesEnabled          = true
	defaultBranchesSeverity         = Warning
)
