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
	maximumRuleThreshold            = 1<<31 - 1
	defaultFormattingEnabled        = true
	defaultFormattingSeverity       = Info
	defaultGoMetricEnabled          = true
	defaultGoMetricSeverity         = Warning
)
