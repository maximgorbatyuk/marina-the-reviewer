package staticanalysis

import (
	"context"
	"crypto/sha256"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const (
	maxCommentProbeBytes = 2048
	maxCommentProbes     = 48
	maxCommentBlockLines = 12
)

var possibleCommentedStatement = regexp.MustCompile(`^(?:(?:if|for|while|switch|match|catch)\b[^\n]*\{|(?:return|throw|break|continue)\b[^\n]*;|[\pL_][\pL\pN_.:]*\s*\([^\n]*\)\s*;?|[\pL_][\pL\pN_ .<>,\[\]*:]*\s*(?::=|=|\+=|-=|\*=|/=)\s*[^=])`)

type styleProbeCache struct {
	parsed map[string]bool
	left   int
}

func commentStyleCandidates(ctx context.Context, policy Policy, language Language, source analyzedSource, parse func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error), probes *styleProbeCache) ([]styleCandidate, map[RuleID]string, error) {
	content := source.metrics.duplicateContent
	comments := source.metrics.style.comments
	if !slices.IsSortedFunc(comments, compareStyleComments) {
		comments = slices.Clone(comments)
		slices.SortStableFunc(comments, compareStyleComments)
	}
	var candidates []styleCandidate
	reasons := map[RuleID]string{}
	scanTask := policy.Rule(language, TodoFixme).Enabled
	scanCode := policy.Rule(language, CommentedOutCode).Enabled
	if !scanTask && !scanCode {
		return nil, nil, nil
	}
	codeBlocked := make([]bool, len(comments))
	var fence byte
	for i, comment := range comments {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		if i == 0 || !adjacentStyleComments(content, comments[i-1], comment) {
			fence = 0
		}
		markers, limited, blocked := taskMarkers(ctx, content, comment, &fence, scanTask, maxStyleFactsPerFile-len(candidates))
		codeBlocked[i] = blocked
		candidates = append(candidates, markers...)
		if limited {
			reasons[TodoFixme] = "style_evidence_limit"
			scanTask = false
		}
	}
	if !scanCode {
		return candidates, reasons, ctx.Err()
	}
	bodies := styleBodyRanges(source.metrics.functions)
	for i := 0; i < len(comments); i++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		comment := comments[i]
		if codeBlocked[i] || !comment.span.valid() || comment.span.end > len(content) ||
			!styleInBody(bodies, comment.span) {
			continue
		}
		text := strings.TrimSpace(styleCommentText(content, comment))
		if len(text) > maxCommentProbeBytes || (!possibleCommentedStatement.MatchString(text) &&
			(language != Go || !possibleGoCommentedReturn(text))) {
			continue
		}
		end := i
		for {
			valid, limited, err := probes.parseComment(ctx, language, text, parse)
			if err != nil {
				return nil, nil, err
			}
			if limited {
				reasons[CommentedOutCode] = "commented_code_probe_limit"
				return candidates, reasons, nil
			}
			if valid {
				span := branchSpan{comment.span.start, comments[end].span.end}
				candidates = append(candidates, styleCandidate{id: CommentedOutCode, span: span, key: text, message: "Comment contains an inactive code statement."})
				i = end
				break
			}
			if end+1 == len(comments) || end-i+1 == maxCommentBlockLines ||
				codeBlocked[end+1] || !adjacentStyleComments(content, comments[end], comments[end+1]) {
				break
			}
			end++
			text += "\n" + strings.TrimSpace(styleCommentText(content, comments[end]))
			if len(text) > maxCommentProbeBytes {
				break
			}
		}
	}
	return candidates, reasons, ctx.Err()
}

func compareStyleComments(a, b styleComment) int { return a.span.start - b.span.start }

func adjacentStyleComments(content string, a, b styleComment) bool {
	if !a.span.valid() || !b.span.valid() || b.span.end > len(content) || a.span.end > b.span.start {
		return false
	}
	from, to := content[a.span.start:a.span.end], content[b.span.start:b.span.end]
	gap := content[a.span.end:b.span.start]
	return strings.HasPrefix(from, "//") && strings.HasPrefix(to, "//") &&
		strings.Count(gap, "\n") == 1 && strings.TrimSpace(gap) == ""
}

func styleCommentText(content string, comment styleComment) string {
	text := comment.text
	if text == "" {
		text = content[comment.span.start:comment.span.end]
	}
	if line, ok := strings.CutPrefix(text, "//"); ok {
		return strings.TrimLeft(line, "/!")
	}
	if block, ok := strings.CutPrefix(text, "/*"); ok {
		block = strings.TrimSuffix(block, "*/")
		lines := strings.Split(block, "\n")
		for i, line := range lines {
			lines[i] = strings.TrimPrefix(strings.TrimSpace(line), "*")
		}
		return strings.Join(lines, "\n")
	}
	return text
}

func taskMarkers(ctx context.Context, content string, comment styleComment, fence *byte, scan bool, remaining int) ([]styleCandidate, bool, bool) {
	if !comment.span.valid() || comment.span.end > len(content) {
		return nil, false, true
	}
	codeBlocked := *fence != 0 || comment.documentation || comment.todoOnly
	raw := content[comment.span.start:comment.span.end]
	text := firstDuplicateReason(comment.text, raw)
	if strings.HasPrefix(text, "//go:") || strings.HasPrefix(text, "//nolint:") || strings.HasPrefix(text, "//line ") {
		return nil, false, true
	}
	var candidates []styleCandidate
	limited := false
	offset := comment.span.start
	for line := range strings.SplitSeq(text, "\n") {
		prose := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "/*!"))
		if strings.HasPrefix(prose, "```") || strings.HasPrefix(prose, "~~~") {
			codeBlocked = true
			switch *fence {
			case 0:
				*fence = prose[0]
			case prose[0]:
				*fence = 0
			}
		} else if *fence == 0 && scan && !limited && (!comment.documentation || startsTaskMarker(prose)) {
			var markers []styleCandidate
			markers, limited = commentMarkerLine(ctx, line, offset, comment.span, text == raw, remaining-len(candidates))
			candidates = append(candidates, markers...)
			if ctx.Err() != nil {
				return candidates, limited, codeBlocked
			}
		}
		offset += len(line) + 1
	}
	return candidates, limited, codeBlocked
}

func startsTaskMarker(value string) bool {
	for _, marker := range [...]string{"TODO", "FIXME"} {
		if strings.HasPrefix(value, marker) && !styleIdentifierAfter(value, len(marker)) {
			return true
		}
	}
	return false
}

func possibleGoCommentedReturn(text string) bool {
	expression, ok := strings.CutPrefix(text, "return ")
	expression = strings.TrimSpace(expression)
	first, _ := utf8.DecodeRuneInString(expression)
	return ok && (unicode.IsNumber(first) || strings.ContainsAny(expression, "+-*/%<>=!&|^()[]{}\"'"))
}

func commentMarkerLine(ctx context.Context, line string, offset int, comment branchSpan, physical bool, remaining int) ([]styleCandidate, bool) {
	var candidates []styleCandidate
	reasonKey := ""
	var keys [2]string
	nextCheck := 0
	for i := 0; i < len(line); {
		if i >= nextCheck {
			if ctx.Err() != nil {
				return candidates, false
			}
			nextCheck = i + 4096
		}
		size := 0
		for index, marker := range [...]string{"TODO", "FIXME"} {
			if strings.HasPrefix(line[i:], marker) && !styleIdentifierBefore(line, i) && !styleIdentifierAfter(line, i+len(marker)) {
				if len(candidates) == remaining {
					return candidates, true
				}
				if reasonKey == "" {
					reasonKey = normalizedTaskLine(line)
				}
				if keys[index] == "" {
					keys[index] = marker + " " + reasonKey
				}
				span := comment
				if physical {
					span = branchSpan{offset + i, offset + i + len(marker)}
				}
				candidates = append(candidates, styleCandidate{id: TodoFixme, span: span, key: keys[index],
					message: marker + " marker in a source comment."})
				size = len(marker)
				break
			}
		}
		if size == 0 {
			_, size = utf8.DecodeRuneInString(line[i:])
		}
		i += size
	}
	return candidates, false
}

func normalizedTaskLine(line string) string {
	if len(line) <= maxCommentProbeBytes {
		return strings.Join(strings.Fields(line), " ")
	}
	digest := sha256.New()
	for field := range strings.FieldsSeq(line) {
		_, _ = io.WriteString(digest, field)
		_, _ = io.WriteString(digest, " ")
	}
	return string(digest.Sum(nil))
}

func styleIdentifierBefore(value string, end int) bool {
	r, _ := utf8.DecodeLastRuneInString(value[:end])
	return styleIdentifierCharacter(r)
}

func styleIdentifierAfter(value string, start int) bool {
	r, _ := utf8.DecodeRuneInString(value[start:])
	return styleIdentifierCharacter(r)
}

func styleIdentifierCharacter(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}

func (cache *styleProbeCache) parseComment(ctx context.Context, language Language, text string, parse func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error)) (bool, bool, error) {
	if seen, ok := cache.parsed[text]; ok {
		return seen, false, nil
	}
	if cache.left == 0 {
		return false, true, nil
	}
	cache.left--
	valid, err := parseCommentFragment(ctx, language, text, parse)
	if err == nil {
		cache.parsed[text] = valid
	}
	return valid, false, err
}

func parseCommentFragment(ctx context.Context, language Language, text string, parse func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error)) (bool, error) {
	if language == Go {
		file, err := parser.ParseFile(token.NewFileSet(), "probe.go", "package probe\nfunc probe() {\n"+text+"\n}", parser.SkipObjectResolution)
		if err != nil || len(file.Decls) != 1 {
			return false, ctx.Err()
		}
		function, ok := file.Decls[0].(*ast.FuncDecl)
		return ok && len(function.Body.List) != 0, ctx.Err()
	}
	var extension, prefix, suffix string
	switch language {
	case Java:
		extension, prefix, suffix = ".java", "class Probe { void probe() {\n", "\n} }"
	case CSharp:
		extension, prefix, suffix = ".cs", "class Probe { void ProbeMethod() {\n", "\n} }"
	case Rust:
		extension, prefix, suffix = ".rs", "fn probe() {\n", "\n}"
	case TypeScript:
		extension, prefix, suffix = ".mts", "function probe() {\n", "\n}"
	case JavaScript:
		extension, prefix, suffix = ".mjs", "function probe() {\n", "\n}"
	default:
		return false, nil
	}
	metrics, err := parse(ctx, &review.SourceSnapshot{Path: "probe" + extension, Content: prefix + text + suffix}, extension)
	return metrics.complete && len(metrics.functions) > 0, err
}
