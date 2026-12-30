//go:build probe_main_registry

package main

import (
	"fmt"
	"github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars"
)

func main() {
	for _, s := range samples {
		lang := grammars.CSharpLanguage()
		if s.isJava() {
			lang = grammars.JavaLanguage()
		}
		tree, err := gotreesitter.NewParser(lang).Parse([]byte(s.input))
		if err != nil {
			panic(err)
		}
		fmt.Println(s.name, tree.RootNode().HasError())
		tree.Release()
	}
}
