package cli

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

//go:embed report.html
var reportHTML string

var htmlReportTemplate = template.Must(template.New("review").Parse(reportHTML))

type htmlReviewSource struct {
	snapshot  review.Snapshot
	startedAt time.Time
}

type htmlReview struct {
	Repository, Base, Head, Status string
	Files                          []htmlReviewFile
	Findings, Strengths            []htmlReviewComment
	OtherComments                  []htmlReviewComment
	Limitations                    []string
	Added, Removed                 int
	Details                        htmlReviewDetails
	HasAI                          bool
	Static                         *htmlStaticReview
}

type htmlStaticReview struct {
	Status, Reason, AINote     string
	CheckedFiles, FindingCount int
	UnplacedGroups             []htmlStaticGroup
	Limitations                []htmlStaticLimitation
	StringGroups               []staticanalysis.StringDuplicateGroup
}

type htmlStaticGroup struct {
	Path, Symbol string
	Findings     []htmlStaticFinding
}

type htmlStaticFinding struct {
	Rule, Severity, Symbol, Message, Measurement string
	Line, Column                                 int
	Related                                      []staticanalysis.RelatedLocation
	Publication                                  *staticanalysis.Publication
}

type htmlStaticLimitation struct {
	Path, Rule, Reason string
	EvidenceLimited    bool
}

type htmlReviewFile struct {
	ID, Path, PreviousPath, Operation, SkipReason, Metadata string
	Added, Removed, CommentCount                            int
	Hunks                                                   []htmlReviewHunk
	Comments                                                []htmlReviewComment
	StaticGroups                                            []htmlStaticGroup
}

type htmlReviewHunk struct {
	Header string
	Lines  []htmlReviewLine
}

type htmlReviewLine struct {
	OldLine, NewLine  int
	Style, Sign, Text string
	Comments          []htmlReviewComment
	StaticFindings    []htmlStaticFinding
}

type htmlReviewComment struct {
	ID, File, Title, Message, Label, Style string
	OldLine, NewLine                       *int
}

func (r htmlReview) CommentCount() int {
	return len(r.Findings) + len(r.Strengths)
}

func hasHTMLReview(status string) bool {
	return status == "complete" || status == "partial"
}

func showReviewHTML(ctx context.Context, snapshot review.Snapshot, result engine.Result, details engine.RunDetails, stage *engine.StaticStage, errOut io.Writer) int {
	page := newReviewHTML(snapshot, result, details, stage)
	writeCtx := ctx
	if stage != nil && stage.AIAllowed() {
		// The static report is complete even when the AI execution is interrupted.
		writeCtx = context.WithoutCancel(ctx)
		switch ctx.Err() {
		case context.Canceled:
			page.Status, page.Static.AINote = "canceled", "AI review was canceled."
		case context.DeadlineExceeded:
			page.Status, page.Static.AINote = "deadline_exceeded", "AI review deadline exceeded."
		}
	}
	path, err := writeReviewHTML(writeCtx, page)
	if err != nil {
		if code := contextExit(ctx, errOut); code != 0 {
			return code
		}
		_, _ = fmt.Fprintln(errOut, "HTML report could not be written:", err)
		return 5
	}
	_, _ = fmt.Fprintln(errOut, "HTML report:", path)
	if code := contextExit(ctx, errOut); code != 0 {
		return code
	}
	if err := openHTMLReview(ctx, path); err != nil {
		_, _ = fmt.Fprintln(errOut, "warning: could not open the HTML report in the default browser:", err)
	}
	return contextExit(ctx, errOut)
}

func writeReviewHTML(ctx context.Context, page htmlReview) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	dir, err := filepath.Abs("tmp")
	if err != nil {
		return "", err
	}
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("tmp must be a local directory")
	}
	pattern := fmt.Sprintf("%d_*_marinadoreview_report.html", time.Now().Unix())
	file, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	buffer := bufio.NewWriter(file)
	renderErr := htmlReportTemplate.Execute(buffer, page)
	if err := errors.Join(renderErr, buffer.Flush(), file.Close(), ctx.Err()); err != nil {
		_ = os.Remove(file.Name())
		return "", err
	}
	return file.Name(), nil
}

func openHTMLReview(ctx context.Context, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	// Some desktop openers stay attached to the browser until it closes.
	cmd := exec.CommandContext(context.WithoutCancel(ctx), opener, path)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func newHTMLReview(snapshot review.Snapshot, result engine.Result, details engine.RunDetails) htmlReview {
	return newReviewHTML(snapshot, result, details, nil)
}

func newReviewHTML(snapshot review.Snapshot, result engine.Result, details engine.RunDetails, stage *engine.StaticStage) htmlReview {
	page := htmlReview{
		Repository: filepath.Base(snapshot.Repository), Base: snapshot.BaseSha, Head: snapshot.HeadSha, Status: result.Status,
		Limitations: result.Result.Limitations,
		Details:     newHTMLReviewDetails(snapshot, result, details),
		HasAI:       stage == nil || result.Kind != "",
	}
	oldPaths, newPaths := map[string]int{}, map[string]int{}
	for _, source := range snapshot.Files {
		if source.Operation == "context" {
			continue
		}
		index := len(page.Files)
		if source.Operation != "A" {
			oldPaths[source.OldPath] = index
		}
		if source.Operation != "D" {
			newPaths[source.NewPath] = index
		}
		file := makeHTMLReviewFile(source, index+1)
		page.Added += file.Added
		page.Removed += file.Removed
		page.Files = append(page.Files, file)
	}
	if stage != nil {
		page.Static = htmlStaticReport(stage.Report, page.Files, newPaths)
		if stage.Mode == engine.ModeAll && !page.HasAI {
			if stage.Decision == engine.AIStopped {
				page.Static.AINote, page.Status = "AI review stopped by the static threshold.", "stopped"
				if stage.Report.Status == staticanalysis.Partial {
					page.Status = "partial"
				}
			} else {
				page.Static.AINote, page.Status = "AI review did not produce a result.", "failed"
			}
		} else if stage.Report.Status == staticanalysis.Partial && (page.Status == "" || page.Status == "complete") {
			page.Status = "partial"
		} else if page.Status == "" {
			page.Status = string(stage.Report.Status)
		}
	}
	place := func(comment htmlReviewComment) {
		index, ok := newPaths[comment.File]
		if !ok || comment.NewLine == nil && comment.OldLine != nil {
			if old, found := oldPaths[comment.File]; found {
				index, ok = old, true
			}
		}
		if ok {
			comment.File = ""
			page.Files[index].addComment(comment)
		} else {
			page.OtherComments = append(page.OtherComments, comment)
		}
	}
	severity := map[int]string{1: "Warning", 2: "Error", 3: "Critical"}
	for i, finding := range result.Result.Findings {
		label := severity[finding.Severity]
		if label == "" {
			label = "Finding"
		}
		comment := htmlReviewComment{ID: fmt.Sprintf("finding-%d", i+1), File: finding.FilePath, OldLine: finding.OldLine, NewLine: finding.NewLine,
			Title: finding.Title, Message: finding.Message, Label: label, Style: "finding"}
		place(comment)
		page.Findings = append(page.Findings, comment)
	}
	for i, strength := range result.Result.Strengths {
		comment := htmlReviewComment{ID: fmt.Sprintf("strength-%d", i+1), File: strength.FilePath, OldLine: strength.OldLine, NewLine: strength.NewLine,
			Title: strength.Title, Message: strength.Message, Label: "Strength", Style: "strength"}
		place(comment)
		page.Strengths = append(page.Strengths, comment)
	}
	return page
}

func htmlStaticReport(report staticanalysis.Result, files []htmlReviewFile, newPaths map[string]int) *htmlStaticReview {
	data := &htmlStaticReview{
		Status: string(report.Status), Reason: report.Reason, CheckedFiles: report.CheckedFiles, FindingCount: len(report.Findings),
	}
	type groupKey struct {
		path, owner, symbol string
		line, column        int
	}
	groups := map[groupKey]int{}
	data.StringGroups = report.LegacyStringDuplicateGroups()
	for _, finding := range report.Findings {
		if finding.Publication == nil && finding.HasStringDuplicateGroup() {
			if index, ok := newPaths[finding.Path]; ok {
				files[index].CommentCount++
			}
			continue
		}
		symbol := finding.Symbol
		if symbol == "" {
			symbol = finding.DeclaringType
		} else if finding.DeclaringType != "" {
			symbol = finding.DeclaringType + "." + symbol
		}
		card := htmlStaticFinding{
			Rule: string(finding.RuleID), Severity: string(finding.Severity), Line: finding.Range.StartLine, Column: finding.Range.StartColumn,
			Message: finding.Message, Measurement: htmlStaticMeasurement(finding), Related: finding.Related, Publication: finding.Publication,
		}
		target, groupPath := &data.UnplacedGroups, finding.Path
		if fileIndex, ok := newPaths[finding.Path]; ok {
			file := &files[fileIndex]
			if card.Publication == nil || card.Publication.InlineEligible {
				file.CommentCount++
				if file.SkipReason == "" && card.Line > 0 && finding.RuleID != staticanalysis.MaxFileLines {
					if line := file.findDiffLine(nil, &card.Line); line != nil {
						card.Symbol = symbol
						line.StaticFindings = append(line.StaticFindings, card)
						continue
					}
				}
			}
			target, groupPath = &file.StaticGroups, ""
		}
		key := groupKey{path: finding.Path, owner: finding.DeclaringType, symbol: finding.Symbol}
		if key.symbol != "" {
			position := finding.Range
			if finding.SymbolRange != nil {
				position = *finding.SymbolRange
			}
			key.line, key.column = position.StartLine, position.StartColumn
		}
		index, ok := groups[key]
		if !ok {
			index = len(*target)
			groups[key] = index
			*target = append(*target, htmlStaticGroup{Path: groupPath, Symbol: symbol})
		}
		group := &(*target)[index]
		group.Findings = append(group.Findings, card)
	}
	for _, file := range report.Coverage {
		if file.Reason != "" {
			data.Limitations = append(data.Limitations, htmlStaticLimitation{Path: file.Path, Reason: file.Reason})
		}
		for _, rule := range file.Rules {
			if rule.Reason != "" && rule.Status != "not_applicable" {
				data.Limitations = append(data.Limitations, htmlStaticLimitation{Path: file.Path,
					Rule: string(rule.RuleID), Reason: rule.Reason, EvidenceLimited: rule.EvidenceLimited})
			}
		}
	}
	return data
}

func htmlStaticMeasurement(f staticanalysis.Finding) string {
	if f.Head == nil {
		return ""
	}
	value := fmt.Sprintf("Head %d", *f.Head)
	if f.Base != nil {
		value = fmt.Sprintf("%d → %d", *f.Base, *f.Head)
		if f.Delta != nil {
			value += fmt.Sprintf(" (%+d)", *f.Delta)
		}
	}
	if f.Threshold != nil {
		value += fmt.Sprintf(" · %s %d", f.Threshold.Kind, f.Threshold.Value)
	}
	return value
}

func makeHTMLReviewFile(source review.FileSnapshot, index int) htmlReviewFile {
	operations := map[string]string{"A": "Added", "D": "Deleted", "R": "Renamed", "C": "Copied", "T": "Type changed"}
	file := htmlReviewFile{ID: fmt.Sprintf("file-%d", index), Path: source.NewPath, Operation: operations[source.Operation], SkipReason: source.SkipReason}
	switch source.Operation {
	case "D":
		file.Path = source.OldPath
	case "R", "C":
		file.PreviousPath = source.OldPath
	}
	if len(source.Hunks) == 0 {
		file.Metadata = source.Diff
	}
	for _, hunk := range source.Hunks {
		diff := htmlReviewHunk{
			Header: fmt.Sprintf("@@ -%d,%d +%d,%d @@", hunk.OldStart, hunk.OldCount, hunk.NewStart, hunk.NewCount),
			Lines:  make([]htmlReviewLine, 0, len(hunk.Lines)),
		}
		oldLine, newLine := hunk.OldStart, hunk.NewStart
		for _, text := range hunk.Lines {
			if len(text) == 0 {
				continue
			}
			line := htmlReviewLine{Sign: text[:1], Text: text[1:]}
			switch line.Sign {
			case "+":
				line.Style, line.NewLine = "added", newLine
				newLine++
				file.Added++
			case "-":
				line.Style, line.OldLine = "removed", oldLine
				oldLine++
				file.Removed++
			case " ":
				line.Style, line.OldLine, line.NewLine = "context", oldLine, newLine
				oldLine++
				newLine++
			default:
				continue
			}
			diff.Lines = append(diff.Lines, line)
		}
		file.Hunks = append(file.Hunks, diff)
	}
	return file
}

func (f *htmlReviewFile) addComment(comment htmlReviewComment) {
	f.CommentCount++
	if line := f.findDiffLine(comment.OldLine, comment.NewLine); line != nil {
		line.Comments = append(line.Comments, comment)
	} else {
		f.Comments = append(f.Comments, comment)
	}
}

func (f *htmlReviewFile) findDiffLine(oldLine, newLine *int) *htmlReviewLine {
	for _, hunk := range f.Hunks {
		for i := range hunk.Lines {
			line := &hunk.Lines[i]
			if newLine != nil && *newLine == line.NewLine ||
				newLine == nil && oldLine != nil && *oldLine == line.OldLine {
				return line
			}
		}
	}
	return nil
}
