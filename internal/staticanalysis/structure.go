package staticanalysis

type functionStructure struct {
	cognitive                                           cognitiveMetric
	nestedLoops, localVariables, switchCases, callChain int
	chainSpan                                           branchSpan
}

func (s *functionStructure) recordChain(count int, span branchSpan) {
	if count > s.callChain || (count == s.callChain &&
		(span.start < s.chainSpan.start || span.start == s.chainSpan.start && span.end > s.chainSpan.end)) {
		s.callChain, s.chainSpan = count, span
	}
}

func (s functionStructure) addValues(values map[RuleID]int) {
	values[MaxCognitiveComplexity] = s.cognitive.value()
	values[MaxNestedLoops] = s.nestedLoops
	values[MaxLocalVariables] = s.localVariables
	values[MaxSwitchCases] = s.switchCases
	values[MaxCallChainLength] = s.callChain
}
