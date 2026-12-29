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
	for _, finding := range report.Findings {
		if finding.Path != path {
			path, owner, symbol = finding.Path, "", ""
			fmt.Fprintf(out, "\n%s\n", safeText(path))
		}
		if finding.DeclaringType != owner || finding.Symbol != symbol {
			owner, symbol = finding.DeclaringType, finding.Symbol
			if name := strings.TrimPrefix(owner+"."+symbol, "."); name != "" {
				fmt.Fprintf(out, "  %s\n", safeText(name))
			}
		}
		fmt.Fprintf(out, "  %d:%d  %s  %s\n  %s\n", finding.Range.StartLine, finding.Range.StartColumn, safeText(string(finding.Severity)), safeText(string(finding.RuleID)), safeReviewText(finding.Message))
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
	for _, file := range report.Coverage {
		if file.Reason != "" {
			fmt.Fprintf(out, "\nCoverage: %s — %s\n", safeText(file.Path), staticCoverageText(file.Reason))
		}
		for _, rule := range file.Rules {
			if rule.Reason != "" && rule.Reason != file.Reason {
				fmt.Fprintf(out, "  %s — %s\n", safeText(string(rule.RuleID)), staticCoverageText(rule.Reason))
			}
		}
	}
}

func staticCoverageText(reason string) string {
	return safeText(strings.ReplaceAll(reason, "_", " "))
}
