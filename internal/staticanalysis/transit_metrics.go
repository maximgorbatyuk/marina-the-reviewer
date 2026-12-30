package staticanalysis

import (
	"context"
	"errors"
	"time"

	"github.com/xo/transit"
)

const (
	maxTreeSourceBytes = 4 << 20
	maxTreeNodes       = 1 << 19
	maxTreeDepth       = 4096
	maxTreeParseTime   = 2 * time.Second
)

func parseTransitTree(ctx context.Context, language *transit.Language, input []byte) (*transit.Tree, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if len(input) > maxTreeSourceBytes {
		return nil, "structural_source_limit", nil
	}
	parser := transit.NewParser()
	if err := parser.SetLanguage(language); err != nil {
		return nil, "", errors.New("static analysis parser could not load its grammar")
	}
	parseCtx, cancel := context.WithTimeout(ctx, maxTreeParseTime)
	defer cancel()
	tree, err := parser.Parse(parseCtx, input, nil)
	if err == nil && parseCtx.Err() == nil && tree != nil && !tree.RootNode().HasError() {
		return tree, "", nil
	}
	if tree != nil {
		tree.Close()
	}
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if parseCtx.Err() != nil {
		return nil, "structural_budget_limit", nil
	}
	return nil, "syntax_incomplete", nil
}

func transitMetricTokens(ctx context.Context, root transit.Node, ignore func(string) bool) ([]metricToken, error) {
	cursor := root.Walk()
	tokens := []metricToken{}
	depth := 0
	for visited := 0; ; visited++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if visited == maxTreeNodes || depth == maxTreeDepth {
			return nil, nil
		}
		node := cursor.Node()
		if ignore == nil || !ignore(node.Kind()) {
			if cursor.GotoFirstChild() {
				depth++
				continue
			}
			if node.EndByte() > node.StartByte() {
				tokens = append(tokens, metricToken{start: node.StartByte(), end: node.EndByte()})
			}
		}
		for !cursor.GotoNextSibling() {
			if !cursor.GotoParent() {
				return tokens, ctx.Err()
			}
			depth--
		}
	}
}

func styleTransitUnparen(node transit.Node) transit.Node {
	for node != (transit.Node{}) && node.Kind() == "parenthesized_expression" {
		node = styleTransitOperand(node)
	}
	return node
}

func styleTransitOperand(node transit.Node) transit.Node {
	var operand transit.Node
	for child := range node.NamedChildren() {
		if child.IsExtra() {
			continue
		}
		if operand != (transit.Node{}) {
			return transit.Node{}
		}
		operand = child
	}
	return operand
}
