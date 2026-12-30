package main

import (
	_ "embed"
	"fmt"
	"strings"
)

type sample struct {
	name, input string
}

//go:embed fixtures/Example.java
var javaExample string

//go:embed fixtures/Bad.java
var javaBad string

//go:embed fixtures/Unicode.java
var javaUnicode string

//go:embed fixtures/Escaped.java
var javaEscaped string

//go:embed fixtures/Example.cs
var csharpExample string

//go:embed fixtures/Bad.cs
var csharpBad string

//go:embed fixtures/Script.csx
var csharpScript string

//go:embed fixtures/TopLevel.cs
var csharpTopLevel string

var samples = []sample{
	{"Example.java", javaExample},
	{"Bad.java", javaBad},
	{"Unicode.java", javaUnicode},
	{"Escaped.java", javaEscaped},
	{"Example.cs", csharpExample},
	{"Bad.cs", csharpBad},
	{"Script.csx", csharpScript},
	{"TopLevel.cs", csharpTopLevel},
}

type hit struct {
	kind, lead, condition string
	start, end            uint32
}

type result struct {
	hasError, early bool
	reason          string
	hits            []hit
}

func (s sample) selectedKind(kind string) bool {
	switch kind {
	case "constructor_declaration", "compact_constructor_declaration",
		"method_declaration", "lambda_expression", "local_function_statement",
		"if_statement", "catch_clause", "switch_expression",
		"class_declaration", "record_declaration", "property_declaration",
		"interpolated_string_expression", "string_literal",
		"conditional_expression", "ternary_expression",
		"is_pattern_expression", "preproc_load", "preproc_reference",
		"ERROR", "global_statement":
		return true
	}
	return false
}

func (s sample) newHit(kind, actualCondition string, start, end uint32) hit {
	firstLine, _, _ := strings.Cut(s.input[start:end], "\n")
	return hit{kind, strings.TrimSpace(firstLine), actualCondition, start, end}
}

func (s sample) show(parse func(sample) result) {
	res := parse(s)
	fmt.Printf("%s error=%v early=%v %s\n", s.name, res.hasError, res.early, res.reason)
	for _, h := range res.hits {
		startLine := 1 + strings.Count(s.input[:h.start], "\n")
		endLine := startLine + strings.Count(s.input[h.start:h.end], "\n")
		fmt.Printf("  %s bytes=%d..%d lines=%d..%d lead=%q condition=%q\n",
			h.kind, h.start, h.end, startLine, endLine, h.lead, h.condition)
	}
}

func (s sample) isJava() bool { return strings.HasSuffix(s.name, ".java") }
