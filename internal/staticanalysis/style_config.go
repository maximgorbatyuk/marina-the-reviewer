package staticanalysis

import (
	"errors"
	"math/big"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

const maxStyleOptionValues = 128

var defaultMagicNumbers = []string{"-1", "0", "1"}

func applyStyleOptions(policy *Policy, fields map[string]any) *configProblem {
	for _, key := range []string{"allowed_magic_numbers", "include_generated", "include_vendor", "exclude_path_prefixes"} {
		value, exists := fields[key]
		if !exists {
			continue
		}
		location := []string{key}
		switch key {
		case "allowed_magic_numbers":
			numbers, problem := readAllowedMagicNumbers(value, location)
			if problem != nil {
				return problem
			}
			for _, language := range SupportedLanguages() {
				policy.setAllowedMagicNumbers(language, numbers)
			}
		case "include_generated", "include_vendor":
			include, ok := value.(bool)
			if !ok {
				return &configProblem{location, "setting must be a boolean"}
			}
			if key == "include_generated" {
				policy.IncludeGenerated = include
			} else {
				policy.IncludeVendor = include
			}
		case "exclude_path_prefixes":
			prefixes, problem := readExcludePathPrefixes(value, location)
			if problem != nil {
				return problem
			}
			policy.ExcludePathPrefixes = prefixes
		}
	}
	return nil
}

func readAllowedMagicNumbers(value any, location []string) ([]string, *configProblem) {
	items, ok := value.([]any)
	if !ok || len(items) > maxStyleOptionValues {
		return nil, &configProblem{location, "number allowlist must be an array of at most 128 numbers"}
	}
	numbers := make([]string, 0, len(items))
	for _, item := range items {
		var text string
		switch item := item.(type) {
		case int64:
			text = strconv.FormatInt(item, 10)
		case float64:
			text = strconv.FormatFloat(item, 'g', -1, 64)
		}
		value, ok := styleNumberValue(text)
		if !ok {
			return nil, &configProblem{location, "number allowlist contains an unsupported number"}
		}
		numbers = append(numbers, value)
	}
	slices.Sort(numbers)
	return slices.Compact(numbers), nil
}

func (p *Policy) setAllowedMagicNumbers(language Language, numbers []string) {
	if slices.Equal(numbers, defaultMagicNumbers) {
		delete(p.AllowedMagicNumbers, language)
		if len(p.AllowedMagicNumbers) == 0 {
			p.AllowedMagicNumbers = nil
		}
		return
	}
	if p.AllowedMagicNumbers == nil {
		p.AllowedMagicNumbers = map[Language][]string{}
	}
	p.AllowedMagicNumbers[language] = slices.Clone(numbers)
}

func readExcludePathPrefixes(value any, location []string) ([]string, *configProblem) {
	items, ok := value.([]any)
	if !ok || len(items) > maxStyleOptionValues {
		return nil, &configProblem{location, "path exclusions must be an array of at most 128 relative paths"}
	}
	var prefixes []string
	for _, item := range items {
		prefix, ok := item.(string)
		if !ok || !validStylePathPrefix(prefix) {
			return nil, &configProblem{location, "path exclusions must use normalized repository-relative paths"}
		}
		prefixes = append(prefixes, prefix)
	}
	slices.Sort(prefixes)
	return slices.Compact(prefixes), nil
}

func validStylePathPrefix(value string) bool {
	return value != "" && value != "." && value != ".." && len(value) <= 256 &&
		!path.IsAbs(value) && !strings.HasPrefix(value, "../") && !strings.ContainsRune(value, '\\') &&
		strings.IndexFunc(value, unicode.IsControl) < 0 && value == path.Clean(value)
}

func (p Policy) validateStyleOptions() error {
	for language, numbers := range p.AllowedMagicNumbers {
		if !IsSupportedLanguage(language) || len(numbers) > maxStyleOptionValues || !canonicalStyleOptions(numbers) {
			return errors.New("static policy has an invalid number allowlist")
		}
		for _, number := range numbers {
			if len(number) > 512 || strings.ContainsAny(number, "eEpP") {
				return errors.New("static policy has an invalid allowed number")
			}
			value, ok := new(big.Rat).SetString(number)
			if !ok || number != value.RatString() {
				return errors.New("static policy has an invalid allowed number")
			}
		}
	}
	if len(p.ExcludePathPrefixes) > maxStyleOptionValues || !canonicalStyleOptions(p.ExcludePathPrefixes) {
		return errors.New("static policy has invalid path exclusions")
	}
	for _, prefix := range p.ExcludePathPrefixes {
		if !validStylePathPrefix(prefix) {
			return errors.New("static policy has an invalid path exclusion")
		}
	}
	return nil
}

func canonicalStyleOptions(values []string) bool {
	for i := 1; i < len(values); i++ {
		if values[i-1] >= values[i] {
			return false
		}
	}
	return true
}
