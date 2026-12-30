package staticanalysis

type functionStructure struct {
	cognitive                                           cognitiveMetric
	nestedLoops, localVariables, switchCases, callChain int
}

func (s functionStructure) addValues(values map[RuleID]int) {
	values[MaxCognitiveComplexity] = s.cognitive.value()
	values[MaxNestedLoops] = s.nestedLoops
	values[MaxLocalVariables] = s.localVariables
	values[MaxSwitchCases] = s.switchCases
	values[MaxCallChainLength] = s.callChain
}
