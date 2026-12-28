package ai

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

// SchemaViolationItem identifies a single array item containing every schema violation.
func SchemaViolationItem(err error) (string, int, bool) {
	var root *jsonschema.ValidationError
	if !errors.As(err, &root) {
		return "", 0, false
	}
	var itemPath []string
	var withinItem func(*jsonschema.ValidationError) bool
	withinItem = func(failure *jsonschema.ValidationError) bool {
		if len(failure.Causes) == 0 {
			path := failure.InstanceLocation
			if len(path) < 2 {
				return false
			}
			if itemPath == nil {
				itemPath = path[:2]
			}
			return slices.Equal(itemPath, path[:2])
		}
		for _, cause := range failure.Causes {
			if !withinItem(cause) {
				return false
			}
		}
		return true
	}
	if !withinItem(root) {
		return "", 0, false
	}
	index, err := strconv.Atoi(itemPath[1])
	return itemPath[0], index, err == nil && index >= 0
}

func summarizeValidation(root *jsonschema.ValidationError, schema *jsonschema.Schema) string {
	const maximumIssues = 8
	const summaryBudget = 1056
	groups := map[string]string{}
	var collect func(*jsonschema.ValidationError)
	collect = func(failure *jsonschema.ValidationError) {
		if len(failure.Causes) != 0 {
			for _, child := range failure.Causes {
				collect(child)
			}
			return
		}
		path, shape := schemaInstancePath(schema, failure.InstanceLocation)
		constraint := validationConstraint(failure.ErrorKind)
		message := path + " " + constraint
		key := shape + " " + constraint
		if previous := groups[key]; previous == "" || message < previous {
			groups[key] = message
		}
	}
	collect(root)
	issues := make([]string, 0, len(groups))
	for _, message := range groups {
		issues = append(issues, message)
	}
	slices.Sort(issues)
	size := 0
	for i, issue := range issues {
		size += len(issue) + 2
		if i == maximumIssues || size > summaryBudget {
			issues = append(issues[:i], fmt.Sprintf("%d more violation patterns", len(issues)-i))
			break
		}
	}
	return strings.Join(issues, "; ")
}

// Unknown instance keys may contain source text or secrets.
func schemaInstancePath(schema *jsonschema.Schema, location []string) (string, string) {
	var path, shape strings.Builder
	escape := strings.NewReplacer("~", "~0", "/", "~1")
	for _, token := range location {
		child, item := schemaChild(schema, token)
		if child == nil || path.Len()+len(token) > 92 {
			break
		}
		schema = child
		segment := escape.Replace(token)
		path.WriteString("/" + segment)
		if item {
			segment = "*"
		}
		shape.WriteString("/" + segment)
	}
	if path.Len() == 0 {
		return "<root>", "<root>"
	}
	return path.String(), shape.String()
}

func schemaChild(schema *jsonschema.Schema, token string) (*jsonschema.Schema, bool) {
	for depth := 0; schema != nil && depth < 16; depth++ {
		if child := schema.Properties[token]; child != nil && strconv.Quote(token) == `"`+token+`"` {
			return child, false
		}
		if index, err := strconv.Atoi(token); err == nil && index >= 0 && strconv.Itoa(index) == token {
			if index < len(schema.PrefixItems) {
				return schema.PrefixItems[index], true
			}
			if schema.Items2020 != nil {
				return schema.Items2020, true
			}
			if items, ok := schema.Items.(*jsonschema.Schema); ok {
				return items, true
			}
			if items, ok := schema.Items.([]*jsonschema.Schema); ok && index < len(items) {
				return items[index], true
			}
		}
		schema = schema.Ref
	}
	return nil, false
}

func validationConstraint(failure jsonschema.ErrorKind) string {
	switch k := failure.(type) {
	case *kind.Required:
		keys := slices.Clone(k.Missing)
		slices.Sort(keys)
		expected := strings.Join(keys, ", ")
		if len(expected) <= 96 && strconv.Quote(expected) == `"`+expected+`"` {
			return "required (missing " + expected + ")"
		}
		return fmt.Sprintf("required (%d missing properties)", len(keys))
	case *kind.AdditionalProperties:
		return fmt.Sprintf("additionalProperties (expected no extra properties, found %d)", len(k.Properties))
	case *kind.Type:
		return "type (expected " + strings.Join(k.Want, " or ") + ")"
	case *kind.MinLength:
		return fmt.Sprintf("minLength (expected at least %d)", k.Want)
	case *kind.MaxLength:
		return fmt.Sprintf("maxLength (expected at most %d)", k.Want)
	case *kind.MinItems:
		return fmt.Sprintf("minItems (expected at least %d)", k.Want)
	case *kind.MaxItems:
		return fmt.Sprintf("maxItems (expected at most %d)", k.Want)
	case *kind.Minimum:
		value, _ := k.Want.Float64()
		return fmt.Sprintf("minimum (expected at least %g)", value)
	case *kind.Maximum:
		value, _ := k.Want.Float64()
		return fmt.Sprintf("maximum (expected at most %g)", value)
	default:
		keywords := failure.KeywordPath()
		if len(keywords) == 0 {
			return "schema constraint"
		}
		return keywords[0]
	}
}
