package tui

import (
	"fmt"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func writeStaticReviewReport(out *strings.Builder, report staticanalysis.Result) {
	fmt.Fprintf(out, "\nStatic analysis\nStatus: %s\nChecked files: %d\n", safeText(string(report.Status)), report.CheckedFiles)
	if report.Reason != "" {
		fmt.Fprintf(out, "Coverage: %s\n", staticCoverageText(report.Reason))
	}
	if len(report.Findings) == 0 {
		out.WriteString("No static findings.\n")
	}
	var path, owner, symbol string
	var declarationLine, declarationColumn int
	for _, finding := range report.Findings {
		if finding.Publication == nil && finding.HasStringDuplicateGroup() {
			continue
		}
		if finding.Path != path {
			path, owner, symbol = finding.Path, "", ""
			declarationLine, declarationColumn = 0, 0
			fmt.Fprintf(out, "\n%s\n", safeText(path))
		}
		line, column := 0, 0
		if finding.Symbol != "" {
			position := finding.Range
			if finding.SymbolRange != nil {
				position = *finding.SymbolRange
			}
			line, column = position.StartLine, position.StartColumn
		}
		if finding.DeclaringType != owner || finding.Symbol != symbol || declarationLine != line || declarationColumn != column {
			owner, symbol = finding.DeclaringType, finding.Symbol
			declarationLine, declarationColumn = line, column
			if name := strings.TrimPrefix(owner+"."+symbol, "."); name != "" {
				fmt.Fprintf(out, "  %s\n", safeText(name))
			}
		}
		fmt.Fprintf(out, "  %d:%d  %s  %s\n", finding.Range.StartLine, finding.Range.StartColumn, safeText(string(finding.Severity)), safeText(string(finding.RuleID)))
		if finding.Publication == nil {
			fmt.Fprintf(out, "  %s\n", safeReviewText(finding.Message))
		} else if finding.Publication.InlineEligible {
			fmt.Fprintf(out, "  Recommendation: %s\n", safeReviewText(finding.Message))
		} else {
			fmt.Fprintf(out, "  Diagnostic: %s\n", safeText(finding.Publication.SuppressionReason))
		}
		for _, related := range finding.Related {
			fmt.Fprintf(out, "  Related %s:%d:%d\n", safeText(related.Path), related.Range.StartLine, related.Range.StartColumn)
		}
		if finding.Head != nil {
			out.WriteString("  ")
			if finding.Base != nil {
				fmt.Fprintf(out, "Base %d → ", *finding.Base)
			}
			fmt.Fprintf(out, "Head %d", *finding.Head)
			if finding.Delta != nil {
				fmt.Fprintf(out, " (%+d)", *finding.Delta)
			}
			if finding.Threshold != nil {
				fmt.Fprintf(out, "  %s %d", safeText(string(finding.Threshold.Kind)), finding.Threshold.Value)
			}
			out.WriteByte('\n')
		}
	}
	for _, group := range report.LegacyStringDuplicateGroups() {
		fmt.Fprintf(out, "\n  %s  DUPLICATE_STRING_LITERALS  %s  %d occurrences\n",
			safeText(string(group.Severity)), safeText(string(group.Language)), group.Occurrences)
		for _, location := range group.Locations {
			fmt.Fprintf(out, "  %s:%d:%d\n", safeText(location.Path), location.Range.StartLine, location.Range.StartColumn)
		}
	}
	for _, file := range report.Coverage {
		if file.Reason != "" {
			fmt.Fprintf(out, "\nCoverage: %s — %s\n", safeText(file.Path), staticCoverageText(file.Reason))
		}
		for _, rule := range file.Rules {
			if rule.Status == "not_applicable" || rule.Reason == "" {
				continue
			}
			if rule.EvidenceLimited {
				fmt.Fprintf(out, "  Limited evidence for %s in %s — %s\n", safeText(string(rule.RuleID)), safeText(file.Path), staticCoverageText(rule.Reason))
			} else {
				fmt.Fprintf(out, "  %s — %s\n", safeText(string(rule.RuleID)), staticCoverageText(rule.Reason))
			}
		}
	}
}

func staticCoverageText(reason string) string {
	return safeText(strings.ReplaceAll(reason, "_", " "))
}
