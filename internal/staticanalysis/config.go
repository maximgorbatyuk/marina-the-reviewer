package staticanalysis

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
	"golang.org/x/sys/unix"
)

const (
	configDirectory = ".marinadoreview"
	configName      = "config.toml"
	maxConfigBytes  = 64 << 10
)

// LoadPolicy applies the single configuration file in the invocation directory.
func LoadPolicy(cwd string) (Policy, error) {
	if !filepath.IsAbs(cwd) {
		return Policy{}, errors.New("local configuration requires an absolute working directory")
	}
	directory := filepath.Join(cwd, configDirectory)
	data, err := readConfig(directory)
	if err == nil {
		var policy Policy
		policy, err = parsePolicy(data)
		if err == nil {
			return policy, nil
		}
	}
	return Policy{}, fmt.Errorf("%q: %w", filepath.Join(directory, configName), err)
}

func readConfig(directory string) ([]byte, error) {
	dir, err := unix.Open(directory, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("configuration directory could not be opened without following symbolic links")
	}
	defer func() { _ = unix.Close(dir) }()

	var entry unix.Stat_t
	err = unix.Fstatat(dir, configName, &entry, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("configuration file could not be inspected")
	}
	if entry.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, errors.New("configuration must be a regular file")
	}
	// Pin the directory and reject a symlink or blocking special file swapped in after inspection.
	fd, err := unix.Openat(dir, configName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, errors.New("configuration file could not be opened without following symbolic links")
	}
	file := os.NewFile(uintptr(fd), configName)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("configuration must be a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(file, maxConfigBytes+1))
	if err != nil {
		return nil, errors.New("configuration file could not be read")
	}
	if len(data) > maxConfigBytes {
		return nil, errors.New("configuration file exceeds 64 KiB")
	}
	return data, nil
}

type configProblem struct {
	keys   []string
	reason string
}

func parsePolicy(data []byte) (Policy, error) {
	var fields map[string]any
	if err := toml.Unmarshal(data, &fields); err != nil {
		var decodeError *toml.DecodeError
		if errors.As(err, &decodeError) {
			line, column := decodeError.Position()
			return Policy{}, fmt.Errorf("invalid TOML at line %d, column %d", line, column)
		}
		return Policy{}, errors.New("invalid TOML")
	}
	base := defaultRules()
	languages, hasLanguages := fields["languages"]
	delete(fields, "languages")
	options := map[string]any{}
	for _, key := range []string{"allowed_magic_numbers", "include_generated", "include_vendor", "exclude_path_prefixes"} {
		if value, exists := fields[key]; exists {
			options[key] = value
			delete(fields, key)
		}
	}
	minimum, problem := readDuplicateStringLength(fields, nil)
	if problem != nil {
		return Policy{}, policyProblem(data, problem)
	}
	if problem := applyRuleFields(base, fields, nil); problem != nil {
		return Policy{}, policyProblem(data, problem)
	}
	policy := policyFromRules(base)
	if minimum != nil {
		for language := range policy.MinDuplicateStringLength {
			policy.MinDuplicateStringLength[language] = *minimum
		}
	}
	if problem := applyStyleOptions(&policy, options); problem != nil {
		return Policy{}, policyProblem(data, problem)
	}
	if !hasLanguages {
		return policy, nil
	}
	if problem := applyLanguageFields(&policy, languages); problem != nil {
		return Policy{}, policyProblem(data, problem)
	}
	return policy, nil
}

func applyLanguageFields(policy *Policy, value any) *configProblem {
	languages, ok := value.(map[string]any)
	if !ok {
		return &configProblem{[]string{"languages"}, "languages must be a table"}
	}
	for _, key := range slices.Sorted(maps.Keys(languages)) {
		scope := []string{"languages", key}
		language := Language(key)
		if !IsSupportedLanguage(language) {
			return &configProblem{scope, "unknown configuration language"}
		}
		fields, ok := languages[key].(map[string]any)
		if !ok {
			return &configProblem{scope, "language settings must be a table"}
		}
		if value, exists := fields["allowed_magic_numbers"]; exists {
			numbers, problem := readAllowedMagicNumbers(value, append(scope, "allowed_magic_numbers"))
			if problem != nil {
				return problem
			}
			policy.setAllowedMagicNumbers(language, numbers)
			delete(fields, "allowed_magic_numbers")
		}
		minimum, problem := readDuplicateStringLength(fields, scope)
		if problem != nil {
			return problem
		}
		if minimum != nil {
			policy.MinDuplicateStringLength[language] = *minimum
		}
		if problem := applyRuleFields(policy.Rules[language], fields, scope); problem != nil {
			return problem
		}
	}
	return nil
}

func readDuplicateStringLength(fields map[string]any, scope []string) (*int, *configProblem) {
	const key = "min_duplicate_string_length"
	value, exists := fields[key]
	if !exists {
		return nil, nil
	}
	delete(fields, key)
	length, ok := value.(int64)
	if !ok || length < 0 || length > maximumRuleThreshold {
		return nil, &configProblem{slices.Concat(scope, []string{key}),
			fmt.Sprintf("minimum duplicate string length must be an integer from 0 to %d", maximumRuleThreshold)}
	}
	return new(int(length)), nil
}

func applyRuleFields(settings map[RuleID]RuleSettings, fields map[string]any, scope []string) *configProblem {
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		value := fields[key]
		location := slices.Concat(scope, []string{key})
		if key == "enabled" || key == "severity" {
			if problem := applySettingsTable(settings, key, value, location); problem != nil {
				return problem
			}
			continue
		}
		rule, exists := ruleByKey(key)
		if !exists {
			return &configProblem{location, "unknown configuration key"}
		}
		if rule.bound == "" {
			return &configProblem{location, "rule has no numeric threshold"}
		}
		threshold, ok := value.(int64)
		if !ok || !rule.validThreshold(threshold) {
			return &configProblem{location, fmt.Sprintf("threshold must be an integer from %d to %d", rule.minimum, rule.maximum)}
		}
		current := settings[rule.id]
		current.Threshold = int(threshold)
		settings[rule.id] = current
	}
	return nil
}

func applySettingsTable(settings map[RuleID]RuleSettings, field string, value any, location []string) *configProblem {
	fields, ok := value.(map[string]any)
	if !ok {
		return &configProblem{location, field + " must be a table"}
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		rule, exists := ruleByKey(key)
		if !exists {
			return &configProblem{slices.Concat(location, []string{key}), "unknown rule key"}
		}
		current := settings[rule.id]
		switch field {
		case "enabled":
			enabled, ok := fields[key].(bool)
			if !ok {
				return &configProblem{slices.Concat(location, []string{key}), "enabled setting must be a boolean"}
			}
			current.Enabled = enabled
		case "severity":
			level, ok := fields[key].(string)
			if !ok || !validSeverity(Severity(level)) {
				return &configProblem{slices.Concat(location, []string{key}), "severity must be info, warning, error or critical"}
			}
			current.Severity = Severity(level)
		}
		settings[rule.id] = current
	}
	return nil
}

func policyProblem(data []byte, problem *configProblem) error {
	// The raw key may contain a credential, so diagnostics name its position instead.
	return fmt.Errorf("%s at line %d", problem.reason, configKeyLine(data, problem.keys))
}

func configKeyLine(data []byte, keys []string) int {
	var parser unstable.Parser
	parser.Reset(data)
	var table []string
	for parser.NextExpression() {
		expression := parser.Expression()
		switch expression.Kind {
		case unstable.Table, unstable.ArrayTable:
			if location, ok := configKeyRange(expression, keys); ok {
				return parser.Shape(location).Start.Line
			}
			table = table[:0]
			for key := expression.Key(); key.Next(); {
				table = append(table, string(key.Node().Data))
			}
		case unstable.KeyValue:
			if len(table) < len(keys) && slices.Equal(table, keys[:len(table)]) {
				if location, ok := configKeyRange(expression, keys[len(table):]); ok {
					return parser.Shape(location).Start.Line
				}
			}
		}
	}
	return 1
}

func configKeyRange(expression *unstable.Node, keys []string) (unstable.Range, bool) {
	for part := expression.Key(); part.Next(); {
		key := part.Node()
		if string(key.Data) != keys[0] {
			return unstable.Range{}, false
		}
		keys = keys[1:]
		if len(keys) == 0 {
			return key.Raw, true
		}
	}
	if expression.Kind == unstable.KeyValue && expression.Value().Kind == unstable.InlineTable {
		for child := expression.Value().Children(); child.Next(); {
			if location, ok := configKeyRange(child.Node(), keys); ok {
				return location, true
			}
		}
	}
	return unstable.Range{}, false
}

// ConfigExample returns a ready-to-copy TOML file based on the rule registry.
func ConfigExample() string {
	var example strings.Builder
	example.WriteString("# Save as .marinadoreview/config.toml in the directory where review starts.\n")
	example.WriteString("# Omitted settings use the defaults below. Maximum values are allowed at the boundary.\n\n")
	_, _ = fmt.Fprintf(&example, "# min_duplicate_string_length = %d  # Decoded characters. Use 0 for no minimum.\n", defaultDuplicateStringLength)
	example.WriteString("# allowed_magic_numbers = [-1, 0, 1]\n")
	example.WriteString("# include_generated = false\n")
	example.WriteString("# include_vendor = false\n")
	example.WriteString("# exclude_path_prefixes = []\n\n")
	for _, rule := range ruleDefinitions {
		key := rule.key()
		_, _ = fmt.Fprintf(&example, "# %s\n", rule.description)
		if rule.bound != "" {
			_, _ = fmt.Fprintf(&example, "# %s = %d\n", key, rule.defaultValue.Threshold)
		}
		_, _ = fmt.Fprintf(&example, "# enabled.%s = %t\n", key, rule.defaultValue.Enabled)
		_, _ = fmt.Fprintf(&example, "# severity.%s = %q\n\n", key, rule.defaultValue.Severity)
	}
	example.WriteString("# To override settings for one language, add a table such as [languages.go].\n")
	return example.String()
}
