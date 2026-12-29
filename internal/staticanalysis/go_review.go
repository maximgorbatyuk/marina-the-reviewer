package staticanalysis

import (
	"context"
	"slices"
	"strings"
)

type goFileResult struct {
	findings     []Finding
	fileReason   string
	symbolReason string
}

func (s Selection) analyzeGo(ctx context.Context, policy Policy) (map[string]goFileResult, error) {
	results := map[string]goFileResult{}
	ids := goMetricRuleIDs()
	symbolsEnabled := slices.ContainsFunc(ids, func(id RuleID) bool { return id != MaxFileLines && policy.Rule(Go, id).Enabled })
	if !policy.Rule(Go, MaxFileLines).Enabled && !symbolsEnabled {
		return results, nil
	}
	for _, selected := range s.files {
		if selected.coverage.Language == Go && selected.coverage.Status == "checked" {
			results[selected.coverage.Path] = goFileResult{}
		}
	}
	if len(results) == 0 {
		return results, nil
	}
	var before, after []goAnalyzedFile
	base := map[string]goSourceMetrics{}
	for i := range s.snapshot.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file := &s.snapshot.Files[i]
		// A binary or unavailable Head does not make the regular Base unmeasurable.
		if source := file.Base; source != nil && !file.BaseIsSymlink && DetectLanguage(source.Path) == Go &&
			(!file.IsLFS || !strings.HasPrefix(source.Content, "version https://git-lfs.github.com/spec/v1\n")) {
			if _, exists := base[source.Path]; !exists {
				parsed, err := parseGoMetrics(ctx, source)
				if err != nil {
					return nil, err
				}
				base[source.Path] = parsed
				before = append(before, goAnalyzedFile{path: source.Path, metrics: parsed})
			}
		}
	}
	headPaths := map[string]bool{}
	for i := range s.snapshot.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file := &s.snapshot.Files[i]
		if file.Operation == "D" || DetectLanguage(file.NewPath) != Go {
			continue
		}
		headPaths[file.NewPath] = true
		entry := goAnalyzedFile{path: file.NewPath}
		if file.Operation != "A" && file.Operation != "C" {
			entry.predecessor = file.OldPath
			entry.baseUnavailable = !base[file.OldPath].complete
		}
		if file.Head == nil || file.HeadIsSymlink || file.IsBinary || file.IsLFS || file.IsSubmodule {
			// A surviving path with opaque content cannot prove an old declaration disappeared.
			after = append(after, entry)
			continue
		}
		parsed, exists := base[file.NewPath]
		if !exists || file.Base == nil || file.Base.Path != file.Head.Path || file.Base.Content != file.Head.Content {
			var err error
			parsed, err = parseGoMetrics(ctx, file.Head)
			if err != nil {
				return nil, err
			}
		}
		entry.metrics = parsed
		result, selected := results[file.NewPath]
		if selected {
			var reason string
			switch {
			case !parsed.complete:
				reason = "go_syntax_incomplete"
			case entry.baseUnavailable:
				reason = "go_base_unavailable"
			default:
				entry.report = true
				var previous *int
				if entry.predecessor != "" {
					value := base[entry.predecessor].codeLines
					previous = &value
				}
				if finding, ok := goMetricFinding(MaxFileLines, policy.Rule(Go, MaxFileLines), textLineRange(1, 1, 1), previous, parsed.codeLines); ok {
					result.findings = append(result.findings, finding)
				}
			}
			result.fileReason, result.symbolReason = reason, reason
			results[file.NewPath] = result
		}
		after = append(after, entry)
	}
	if !symbolsEnabled {
		return results, nil
	}
	for _, file := range s.snapshot.Files {
		if file.Operation == "C" && !headPaths[file.OldPath] && base[file.OldPath].complete {
			// A copy leaves its source behind, even if that source was omitted from the context.
			after = append(after, goAnalyzedFile{path: file.OldPath, predecessor: file.OldPath, metrics: base[file.OldPath]})
			headPaths[file.OldPath] = true
		}
	}
	matches, err := matchGoFunctions(ctx, before, after)
	if err != nil {
		return nil, err
	}
	for _, match := range matches {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result := results[match.file]
		if match.ambiguous {
			result.symbolReason = "go_symbol_comparison_limited"
			results[match.file] = result
			continue
		}
		for _, id := range ids {
			value, measured := match.function.values[id]
			if !measured {
				continue
			}
			var previous *int
			if match.before != nil {
				old, measured := match.before.values[id]
				if !measured {
					result.symbolReason = "go_symbol_comparison_limited"
					continue
				}
				previous = &old
			}
			finding, ok := goMetricFinding(id, policy.Rule(Go, id), match.function.position, previous, value)
			if !ok {
				continue
			}
			if len(result.findings) == maxAnalyzerFindingsPerFile {
				result.symbolReason = "go_finding_limit"
				break
			}
			finding.DeclaringType, finding.Symbol = match.function.owner, match.function.name
			result.findings = append(result.findings, finding)
		}
		results[match.file] = result
	}
	return results, ctx.Err()
}

var goMetricLabels = map[RuleID]string{
	MaxFileLines: "Code lines in the file", MaxFunctionLines: "Code lines in the function", MaxCyclomaticComplexity: "Cyclomatic complexity",
	MaxNestingDepth: "Control-flow nesting depth", MaxParameters: "Input parameters", MaxBooleanOperators: "Boolean operators in an expression",
}

func goMetricFinding(id RuleID, rule RuleSettings, position Range, base *int, head int) (Finding, bool) {
	if !rule.Enabled || head <= rule.Threshold || base != nil && head <= *base {
		return Finding{}, false
	}
	return measuredFinding(id, rule, position, goMetricLabels[id]+" exceeds the configured maximum", head, base), true
}
