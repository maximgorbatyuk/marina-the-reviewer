package main

import (
	"github.com/odvcencio/gotreesitter"
	"sync"

	blobs "github.com/odvcencio/gotreesitter/grammars/grammar_blobs"
	grammarruntime "github.com/odvcencio/gotreesitter/grammars/runtime"
)

var gotJava = sync.OnceValue(func() *gotreesitter.Language {
	return gotLoad("java", blobs.Java())
})

func init() { grammarruntime.RegisterC_sharpSupport() }

var gotCSharp = sync.OnceValue(func() *gotreesitter.Language {
	return gotLoad("c_sharp", blobs.C_sharp())
})

func gotLoad(name string, data []byte) *gotreesitter.Language {
	language, err := grammarruntime.LoadLanguage(name, data)
	if err != nil {
		panic(err)
	}
	return language
}

func gotParser(s sample) (*gotreesitter.Parser, *gotreesitter.Language) {
	var lang *gotreesitter.Language
	if s.isJava() {
		lang = gotJava()
	} else {
		lang = gotCSharp()
	}
	p := gotreesitter.NewParser(lang)
	p.SetMemoryBudgetBytes(64 << 20)
	p.SetParseWorkLimits(gotreesitter.ParseWorkLimits{IterationLimit: 500000, NodeLimit: 100000})
	p.SetTimeoutMicros(250000)
	return p, lang
}

func gotScan(s sample) result {
	p, lang := gotParser(s)
	tree, err := p.Parse([]byte(s.input))
	if err != nil {
		panic(err)
	}
	defer tree.Release()
	res := result{
		hasError: tree.RootNode().HasErrorOrMissing(),
		early:    tree.ParseStoppedEarly(),
		reason:   string(tree.ParseStopReason()) + "/" + string(tree.RetryStopReason()),
	}
	var walk func(*gotreesitter.Node)
	walk = func(n *gotreesitter.Node) {
		kind := n.Type(lang)
		if s.selectedKind(kind) {
			var condition string
			if field := n.ChildByFieldName("condition", lang); field != nil {
				condition = s.input[field.StartByte():field.EndByte()]
			}
			res.hits = append(res.hits, s.newHit(kind, condition, n.StartByte(), n.EndByte()))
		}
		for i := 0; i < n.ChildCount(); i++ {
			walk(n.Child(i))
		}
	}
	walk(tree.RootNode())
	return res
}
