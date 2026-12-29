package staticanalysis

import (
	"cmp"
	"slices"
)

type cognitiveMetric struct {
	branches  int
	operators []logicalOccurrence
}

type logicalOccurrence struct {
	group, offset int
	operator      string
}

func (m *cognitiveMetric) control(depth int) {
	m.branches += 1 + depth
}

func (m *cognitiveMetric) continuation() {
	m.branches++
}

func (m *cognitiveMetric) logical(group, offset int, operator string) {
	m.operators = append(m.operators, logicalOccurrence{group, offset, operator})
}

func (m cognitiveMetric) value() int {
	// Preorder visits a binary node before its left operand, which can reverse the logical groups.
	slices.SortFunc(m.operators, func(left, right logicalOccurrence) int {
		return cmp.Or(cmp.Compare(left.group, right.group), cmp.Compare(left.offset, right.offset))
	})
	value := m.branches
	var previous logicalOccurrence
	for i, occurrence := range m.operators {
		if i == 0 || occurrence.group != previous.group || occurrence.operator != previous.operator {
			value++
		}
		previous = occurrence
	}
	return value
}
