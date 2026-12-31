package staticanalysis

import (
	"slices"
	"strings"

	"github.com/dobbo-ca/gositter"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
)

func (b *branchBuilder) ternaryChoice(actions [3]branchSpan) string {
	first, second, third := b.key(actions[0]), b.key(actions[1]), b.key(actions[2])
	if first == "-" || second == "-" || third == "-" || first == "" || second == "" || third == "" ||
		first == second || first == third || second == third {
		return ""
	}
	keys := []string{first, second, third}
	slices.Sort(keys)
	return review.Hash(strings.Join(keys, ":"))
}

func classifyTernaryPublication(finding *Finding, issue branchIssue, before *functionMetrics) {
	if issue.choice == "" {
		finding.Publication = &Publication{SuppressionReason: "low_actionability"}
		return
	}
	if before != nil && slices.ContainsFunc(before.branchIssues, func(previous branchIssue) bool { return previous.choice == issue.choice }) {
		finding.Publication = &Publication{SuppressionReason: "unchanged_target"}
		return
	}
	finding.Publication = &Publication{InlineEligible: true}
	finding.Message = "Новая вложенная развилка выбирает между тремя действиями. Вынесите выбор в именованную функцию с явными ветвями. Сохраните порядок вычисления условий и запуск только выбранного действия."
}

func transitTernaryActions(outer, inner transit.Node, target func(transit.Node) transit.Node) [3]branchSpan {
	left, _ := outer.ChildByFieldName("consequence")
	right, _ := outer.ChildByFieldName("alternative")
	switch {
	case webUnwrapValue(left).Equal(inner):
		left = right
	case webUnwrapValue(right).Equal(inner):
	default:
		return [3]branchSpan{}
	}
	yes, _ := inner.ChildByFieldName("consequence")
	no, _ := inner.ChildByFieldName("alternative")
	return [3]branchSpan{
		webBranchSpan(target(webUnwrapValue(left))), webBranchSpan(target(webUnwrapValue(yes))), webBranchSpan(target(webUnwrapValue(no))),
	}
}

func webTernaryAction(node, outer transit.Node, source []byte) transit.Node {
	if syntaxNodeKind(node) == "call_expression" {
		target, _ := node.ChildByFieldName("function")
		if kind := syntaxNodeKind(target); kind == "identifier" || kind == "member_expression" {
			return target
		}
	}
	if syntaxNodeKind(node) != "identifier" {
		return transit.Node{}
	}
	parent, ok := outer.Parent()
	for ok && parent.Kind() == "parenthesized_expression" {
		parent, ok = parent.Parent()
	}
	if !ok || parent.Kind() != "jsx_expression" {
		return transit.Node{}
	}
	attribute, _ := parent.Parent()
	if syntaxNodeKind(attribute) == "jsx_attribute" {
		name, _ := webFirstTypeChild(attribute)
		if syntaxNodeKind(name) == "property_identifier" {
			text := name.Text(source)
			if len(text) > 2 && strings.HasPrefix(text, "on") && text[2] >= 'A' && text[2] <= 'Z' {
				return node
			}
		}
	}
	return transit.Node{}
}

func javaTernaryAction(node transit.Node) transit.Node {
	if syntaxNodeKind(node) == "method_invocation" {
		name, _ := node.ChildByFieldName("name")
		return name
	}
	return transit.Node{}
}

func csharpTernaryActions(outer, inner gositter.Node) [3]branchSpan {
	left, right := outer.ChildByFieldName("consequence"), outer.ChildByFieldName("alternative")
	switch {
	case csharpUnwrapTernary(left).Equals(inner):
		left = right
	case csharpUnwrapTernary(right).Equals(inner):
	default:
		return [3]branchSpan{}
	}
	target := func(node gositter.Node) branchSpan {
		node = csharpUnwrapTernary(node)
		if csharpKind(node) == "invocation_expression" {
			return csharpBranchSpan(node.ChildByFieldName("function"))
		}
		return branchSpan{}
	}
	return [3]branchSpan{target(left), target(inner.ChildByFieldName("consequence")), target(inner.ChildByFieldName("alternative"))}
}

func csharpUnwrapTernary(node gositter.Node) gositter.Node {
	for csharpKind(node) == "parenthesized_expression" {
		node = node.NamedChild(0)
	}
	return node
}
