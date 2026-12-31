//go:build ignore

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/reviewoutput"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func shape(t reflect.Type) map[string]any {
	return shapeFor(t, false)
}

func shapeFor(t reflect.Type, native bool) map[string]any {
	if t == reflect.TypeFor[config.ProviderKind]() {
		return map[string]any{"type": "string", "enum": []config.ProviderKind{
			config.ProviderUnspecified, config.ProviderOpenAI, config.ProviderAnthropic, config.ProviderOpenRouter,
			config.ProviderXiaomiMiMo, config.ProviderDeepSeek, config.ProviderGroq,
			config.ProviderOllama, config.ProviderOpenAICompatible,
		}}
	}
	if t == reflect.TypeFor[time.Time]() {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return map[string]any{}
	}
	if t.Kind() == reflect.Pointer {
		return map[string]any{"anyOf": []any{shapeFor(t.Elem(), native), map[string]any{"type": "null"}}}
	}
	switch t.Kind() {
	case reflect.Struct:
		properties := map[string]any{}
		required := []string{}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			tag := f.Tag.Get("json")
			parts := strings.Split(tag, ",")
			name := parts[0]
			if name == "-" || !f.IsExported() {
				continue
			}
			if name == "" {
				name = f.Name
			}
			properties[name] = shapeFor(f.Type, native)
			if len(parts) < 2 || parts[1] != "omitempty" {
				required = append(required, name)
			}
		}
		schema := map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
		switch t {
		case reflect.TypeFor[staticanalysis.Result]():
			schema["dependentRequired"] = map[string][]string{"policy": {"policySha256"}, "policySha256": {"policy"}}
			schema["if"] = map[string]any{
				"required": []string{"policyApplied"}, "properties": map[string]any{"policyApplied": map[string]any{"const": true}},
			}
			schema["then"] = map[string]any{"required": []string{"policy", "policySha256"}}
		case reflect.TypeFor[staticanalysis.Policy]():
			properties["minDuplicateStringLength"] = map[string]any{
				"type":                 []string{"object", "null"},
				"additionalProperties": map[string]any{"type": "integer", "minimum": 0, "maximum": 1<<31 - 1},
			}
		case reflect.TypeFor[staticanalysis.Publication]():
			properties["suppressionReason"] = map[string]any{"type": "string", "minLength": 1}
			schema["if"] = map[string]any{"properties": map[string]any{"inlineEligible": map[string]any{"const": false}}}
			schema["then"] = map[string]any{"required": []string{"suppressionReason"}}
			schema["else"] = map[string]any{"not": map[string]any{"required": []string{"suppressionReason"}}}
		case reflect.TypeFor[engine.ExecutionArchive](), reflect.TypeFor[engine.BundleArchive]():
			properties["reviewStatus"] = map[string]any{"enum": []string{"complete", "partial", "failed", "unknown"}}
		}
		if native {
			nativeConstraints(t, properties)
		}
		return schema
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int64:
		return map[string]any{"type": "integer"}
	case reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Map:
		return map[string]any{"type": []string{"object", "null"}, "additionalProperties": shapeFor(t.Elem(), native)}
	case reflect.Slice:
		if native {
			if t.Elem() == reflect.TypeFor[reviewoutput.Finding]() {
				return map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/Finding"}}
			}
			return map[string]any{"type": "array", "items": shapeFor(t.Elem(), true)}
		}
		return map[string]any{"type": []string{"array", "null"}, "items": shape(t.Elem())}
	default:
		panic("unsupported schema type: " + t.String())
	}
}

func nativeConstraints(t reflect.Type, properties map[string]any) {
	switch t {
	case reflect.TypeFor[reviewoutput.Result]():
		properties["kind"] = map[string]any{"const": reviewoutput.Kind}
		properties["mode"] = map[string]any{"enum": []string{"static", "ai", "all"}}
		for _, source := range []string{"static", "ai", "security"} {
			array := properties[source+"Findings"].(map[string]any)
			items := array["items"].(map[string]any)
			items["properties"] = map[string]any{"source": map[string]any{"const": source}}
		}
	case reflect.TypeFor[reviewoutput.Finding]():
		properties["source"] = map[string]any{"enum": []string{"static", "ai", "security"}}
		properties["severity"] = map[string]any{"enum": []any{"info", "warning", "error", "critical", nil}}
		properties["confidence"] = map[string]any{"type": []string{"number", "null"}, "minimum": 0, "maximum": 1}
	case reflect.TypeFor[reviewoutput.Position]():
		properties["revision"] = map[string]any{"enum": []any{"base", "head", nil}}
	case reflect.TypeFor[reviewoutput.Range]():
		for _, field := range []string{"startLine", "startColumn", "endLine", "endColumn"} {
			properties[field] = map[string]any{"type": []string{"integer", "null"}, "minimum": 1}
		}
	case reflect.TypeFor[reviewoutput.SecurityCoverage]():
		properties["status"] = map[string]any{"enum": []string{"complete", "partial", "skipped", "failed", "timeout"}}
		for _, field := range []string{"checkedCount", "skippedCount"} {
			properties[field] = map[string]any{"type": []string{"integer", "null"}, "minimum": 0}
		}
	}
}

func main() {
	types := map[string]reflect.Type{"review-execution-archive": reflect.TypeFor[engine.ExecutionArchive](), "review-document": reflect.TypeFor[engine.Document](), "review-snapshot": reflect.TypeFor[engine.Snapshot](), "review-plan": reflect.TypeFor[engine.Plan](), "review-result": reflect.TypeFor[reviewoutput.Result](), "config": reflect.TypeFor[config.Config](), "marina-prepared-batch-v3": reflect.TypeFor[review.PreparedBatch](), "marina-batch-result-v3": reflect.TypeFor[review.BatchResult](), "review-artifact-bundle-v2": reflect.TypeFor[engine.ArtifactBundle](), "review-plan-v2": reflect.TypeFor[engine.BundlePlan](), "review-prepared-batch-v2": reflect.TypeFor[engine.BundlePreparedBatch](), "review-execution-archive-v2": reflect.TypeFor[engine.BundleArchive](), "review-content-reference": reflect.TypeFor[runstore.ContentRef]()}
	types["bundle-static-report"] = reflect.TypeFor[staticanalysis.Result]()
	types["bundle-ai-result"] = reflect.TypeFor[engine.Result]()
	types["static-bundle-archive-v2"] = reflect.TypeFor[engine.StaticBundleArchive]()
	for name, t := range types {
		native := name == "review-result"
		schema := shapeFor(t, native)
		if native {
			schema["$defs"] = map[string]any{"Finding": shapeFor(reflect.TypeFor[reviewoutput.Finding](), true)}
		}
		if name == "config" {
			profiles := schema["properties"].(map[string]any)["profiles"].(map[string]any)
			profile := profiles["additionalProperties"].(map[string]any)
			profile["required"] = []string{"baseUrl", "model"}
		}
		schema["$schema"] = "https://json-schema.org/draft/2020-12/schema"
		schema["title"] = name
		if properties, ok := schema["properties"].(map[string]any); ok {
			if _, has := properties["schemaVersion"]; has {
				switch {
				case name == "review-plan":
					properties["schemaVersion"] = map[string]any{"enum": []int{engine.AIPlanVersion, engine.StaticPlanVersion}}
					properties["static"] = shape(reflect.TypeFor[engine.StaticStage]())
					schema["if"] = map[string]any{"properties": map[string]any{"schemaVersion": map[string]any{"const": engine.StaticPlanVersion}}}
					requiresStatic := map[string]any{"required": []string{"static"}}
					schema["then"] = requiresStatic
					schema["else"] = map[string]any{"not": requiresStatic}
				case strings.HasSuffix(name, "-v2"):
					properties["schemaVersion"] = map[string]any{"const": 2}
				default:
					properties["schemaVersion"] = map[string]any{"const": 1}
				}
			}
		}
		data, err := json.MarshalIndent(schema, "", "  ")
		if err != nil {
			panic(err)
		}
		if err = os.MkdirAll("schemas", 0755); err != nil {
			panic(err)
		}
		if err = os.WriteFile(filepath.Join("schemas", name+".schema.json"), append(data, '\n'), 0644); err != nil {
			panic(err)
		}
	}
}
