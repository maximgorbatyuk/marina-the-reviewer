package main

import (
	"github.com/dobbo-ca/gositter"
	gosCSharp "github.com/dobbo-ca/gositter/grammars/csharp"
	gosJava "github.com/dobbo-ca/gositter/grammars/java"
)

func gosParser(s sample) *gositter.Parser {
	lang := gosCSharp.Language()
	if s.isJava() {
		lang = gosJava.Language()
	}
	p := gositter.NewParser()
	if err := p.SetLanguage(lang); err != nil {
		panic(err)
	}
	return p
}

func gosScan(s sample) result {
	tree := gosParser(s).ParseBudget([]byte(s.input), 100000)
	defer tree.Close()
	res := result{hasError: tree.RootNode().HasError()}
	var walk func(gositter.Node)
	walk = func(n gositter.Node) {
		kind := n.Kind()
		if s.selectedKind(kind) {
			var condition string
			if field := n.ChildByFieldName("condition"); !field.IsNull() {
				condition = s.input[field.StartByte():field.EndByte()]
			}
			res.hits = append(res.hits, s.newHit(kind, condition, n.StartByte(), n.EndByte()))
		}
		for i := uint32(0); i < n.ChildCount(); i++ {
			walk(n.Child(i))
		}
	}
	walk(tree.RootNode())
	return res
}
