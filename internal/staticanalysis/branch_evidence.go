package staticanalysis

import "slices"

const (
	maxBranchGroupsPerFunction = 4096
	maxBranchTokensPerFile     = 1 << 18
	maxBranchBytesPerFile      = 16 << 20
)

type branchSpan struct{ start, end int }

func (s branchSpan) valid() bool { return s.start >= 0 && s.end > s.start }

type branchArm struct {
	condition, body             branchSpan
	stable, empty, fallsThrough bool
	conditionShape, bodyShape   string
	conditionBinding            string
}

type branchGroup struct {
	rule                        RuleID
	anchor, detail, at, related branchSpan
	slot                        string
	arms                        []branchArm
	actions                     [3]branchSpan
}

type branchEvidence struct {
	groups          []branchGroup
	limitedSwitches []branchSpan
	ruleReasons     map[RuleID]string
	limited         bool
}

func (e *branchEvidence) limitRule(id RuleID, reason string) {
	if e.ruleReasons == nil {
		e.ruleReasons = map[RuleID]string{}
	}
	e.ruleReasons[id] = reason
}

func (e *branchEvidence) add(group branchGroup) {
	if len(e.groups) >= maxBranchGroupsPerFunction {
		e.limited = true
		return
	}
	e.groups = append(e.groups, group)
}

func (e *branchEvidence) ifChain(arms []branchArm) {
	if len(arms) > 0 {
		e.add(branchGroup{rule: DuplicateConditions, anchor: arms[0].condition, arms: slices.Clone(arms)})
	}
}

func (e *branchEvidence) switchCases(selector branchSpan, arms []branchArm) {
	if len(arms) > 1 {
		e.add(branchGroup{rule: DuplicateSwitchCases, anchor: selector, arms: slices.Clone(arms)})
	}
}

func (e *branchEvidence) limitedSwitch(selector branchSpan) {
	if !selector.valid() || len(e.limitedSwitches) >= maxBranchGroupsPerFunction {
		e.limitRule(DuplicateSwitchCases, "rust_conditional_compilation")
		return
	}
	e.limitedSwitches = append(e.limitedSwitches, selector)
}

func (e *branchEvidence) emptyCatch(header, body, tryBody branchSpan) {
	e.add(branchGroup{rule: EmptyCatch, anchor: header, detail: tryBody, at: body})
}

func (e *branchEvidence) nestedTernary(outerCondition, innerCondition, outer, inner, outerAlternative branchSpan, actions [3]branchSpan) {
	slot := "consequence"
	if inner.start >= outerCondition.start && inner.end <= outerCondition.end {
		slot = "condition"
	} else if outerAlternative.valid() && inner.start >= outerAlternative.start {
		slot = "alternative"
	}
	e.add(branchGroup{rule: NestedTernaryOperator, anchor: outerCondition, detail: innerCondition, at: inner, related: outer, slot: slot, actions: actions})
}

func (e *branchEvidence) relocate(offset func(int) int) {
	move := func(span *branchSpan) {
		if span.valid() {
			span.start, span.end = offset(span.start), offset(span.end)
		}
	}
	for i := range e.groups {
		group := &e.groups[i]
		move(&group.anchor)
		move(&group.detail)
		move(&group.at)
		move(&group.related)
		for j := range group.actions {
			move(&group.actions[j])
		}
		for j := range group.arms {
			move(&group.arms[j].condition)
			move(&group.arms[j].body)
		}
	}
	for i := range e.limitedSwitches {
		move(&e.limitedSwitches[i])
	}
}
