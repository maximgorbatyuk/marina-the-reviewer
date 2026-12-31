package staticanalysis

import (
	"context"
	"strconv"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
)

type javaSharedCalls struct {
	prefix    branchSpan
	scope     string
	wholeBody bool
}

func javaSharedCallPrefix(ctx context.Context, input javaLexicalInput, method, body, parameters transit.Node) javaSharedCalls {
	if method.Kind() != "method_declaration" || parameters == (transit.Node{}) || body.Kind() != "block" {
		return javaSharedCalls{}
	}
	if _, generic := method.ChildByFieldName("type_parameters"); generic {
		return javaSharedCalls{}
	}
	owner, ok := method.Parent()
	if !ok || owner.Kind() != "class_body" {
		return javaSharedCalls{}
	}
	count := 0
	prefix := branchSpan{}
	wholeBody := true
	for statement := range body.NamedChildren() {
		if ctx.Err() != nil {
			return javaSharedCalls{}
		}
		if javaComment(statement.Kind()) {
			continue
		}
		call := transit.Node{}
		if statement.Kind() == "expression_statement" {
			for child := range statement.NamedChildren() {
				if !javaComment(child.Kind()) {
					call = child
					break
				}
			}
		}
		if syntaxNodeKind(call) != "method_invocation" {
			wholeBody = false
			break
		}
		if count == 0 {
			prefix.start = statement.StartByte()
		}
		prefix.end = statement.EndByte()
		count++
	}
	if count < 2 {
		return javaSharedCalls{}
	}
	storage := "instance"
	for child := range method.NamedChildren() {
		if child.Kind() == "modifiers" {
			for modifier := range child.Children() {
				if modifier.Kind() == "static" {
					storage = "static"
				}
			}
			break
		}
	}
	return javaSharedCalls{prefix: input.originalSpan(prefix),
		scope: review.Hash(strconv.Itoa(owner.StartByte()) + "\x00" + storage + "\x00" + javaSignaturePart(ctx, parameters, input.data)), wholeBody: wholeBody}
}
