package staticanalysis

import (
	"math/big"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxStyleFactsPerFile = 8192

type styleNameKind uint8

const (
	styleTypeName styleNameKind = iota + 1
	styleMethodName
	styleVariableName
	styleConstantName
)

type styleName struct {
	span branchSpan
	name string
	kind styleNameKind
}

type styleNumber struct {
	span  branchSpan
	value string
}

type styleComment struct {
	span          branchSpan
	documentation bool
	text          string
	todoOnly      bool
}

type styleEvidence struct {
	names    []styleName
	numbers  []styleNumber
	comments []styleComment
	reasons  map[RuleID]string
}

func (e *styleEvidence) limit(id RuleID) {
	if e.reasons == nil {
		e.reasons = map[RuleID]string{}
	}
	e.reasons[id] = "style_evidence_limit"
}

func (e *styleEvidence) addName(name styleName) {
	if len(e.names) == maxStyleFactsPerFile {
		e.limit(NamingConvention)
		return
	}
	e.names = append(e.names, name)
}

func (e *styleEvidence) addNumber(number styleNumber) {
	if len(e.numbers) == maxStyleFactsPerFile {
		e.limit(MagicNumber)
		return
	}
	e.numbers = append(e.numbers, number)
}

func (e *styleEvidence) addComment(comment styleComment) {
	if len(e.comments) == maxStyleFactsPerFile {
		e.limit(TodoFixme)
		e.limit(CommentedOutCode)
		return
	}
	e.comments = append(e.comments, comment)
}

func styleEnabled(policy Policy, language Language) bool {
	return slices.ContainsFunc(styleRuleIDs(), func(id RuleID) bool { return policy.Rule(language, id).Enabled })
}

func expectedStyleName(language Language, name styleName) string {
	value := name.name
	first, _ := utf8.DecodeRuneInString(value)
	if value == "" || value == "_" || unicode.IsDigit(first) {
		return ""
	}
	switch {
	case language == Go:
		if strings.ContainsRune(value, '_') {
			return "mixedCaps"
		}
	case language == Rust && name.kind != styleTypeName:
		ordinary := name.kind != styleConstantName
		if !rustStyleCase(value, ordinary) {
			if ordinary {
				return "snake_case"
			}
			return "SCREAMING_SNAKE_CASE"
		}
	case language == Java && name.kind == styleConstantName:
		if !rustStyleCase(value, false) {
			return "UPPER_SNAKE_CASE"
		}
	case name.kind == styleTypeName || language == CSharp && (name.kind == styleMethodName || name.kind == styleConstantName):
		if unicode.IsLower(first) || strings.ContainsRune(value, '_') {
			return "PascalCase"
		}
	default:
		if (language == JavaScript || language == TypeScript) && name.kind == styleConstantName && rustStyleCase(value, false) {
			return ""
		}
		if unicode.IsUpper(first) || strings.ContainsRune(value, '_') {
			return "camelCase"
		}
	}
	return ""
}

func rustStyleCase(value string, lower bool) bool {
	for _, letter := range value {
		if lower && unicode.IsUpper(letter) || !lower && unicode.IsLower(letter) {
			return false
		}
	}
	return true
}

func styleTestPath(filename string) bool {
	base := path.Base(filename)
	for _, segment := range strings.Split(strings.ToLower(path.Dir(filename)), "/") {
		if segment == "test" || segment == "tests" || segment == "testdata" || segment == "__tests__" {
			return true
		}
	}
	return strings.HasSuffix(base, "_test.go") || strings.Contains(base, ".test.") || strings.Contains(base, ".spec.") ||
		strings.HasSuffix(base, "Test.java") || strings.HasSuffix(base, "Tests.java") ||
		strings.HasSuffix(base, "Test.cs") || strings.HasSuffix(base, "Tests.cs")
}

func styleNumberValue(spelling string) (string, bool) {
	spelling = strings.ReplaceAll(spelling, "_", "")
	if len(spelling) == 0 || len(spelling) > 128 || strings.ContainsRune(spelling, '/') {
		return "", false
	}
	digits := strings.ToLower(strings.TrimLeft(spelling, "+-"))
	exponent := -1
	switch {
	case strings.HasPrefix(digits, "0x"):
		exponent = strings.IndexAny(spelling, "pP")
	case strings.HasPrefix(digits, "0b") || strings.HasPrefix(digits, "0o"):
	default:
		exponent = strings.IndexAny(spelling, "eE")
	}
	if exponent >= 0 {
		power, err := strconv.Atoi(spelling[exponent+1:])
		if err != nil || power < -128 || power > 128 {
			return "", false
		}
	}
	value, ok := new(big.Rat).SetString(spelling)
	if !ok {
		return "", false
	}
	return value.RatString(), true
}
