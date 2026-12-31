package staticanalysis

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xo/transit"
)

func syntaxNodeKind(node transit.Node) string {
	if node == (transit.Node{}) {
		return ""
	}
	return node.Kind()
}

type treeMetricSite struct {
	functionMetrics
	start, end, bodyStart, bodyEnd int
	branches                       branchEvidence
	semantic                       semanticEvidence
	duplicateShape                 string
	callChain                      branchSpan
	branchRegion                   bool
}

func newBranchRegion(owner, name, kind, parent string, span branchSpan, branches branchEvidence) treeMetricSite {
	return treeMetricSite{
		functionMetrics: functionMetrics{owner: owner, name: name, signature: kind, parent: parent},
		start:           span.start, end: span.end, bodyStart: span.start, bodyEnd: span.end,
		branches: branches, branchRegion: true,
	}
}

type metricToken struct {
	start, end int
	spelling   string
}

type metricPositionPoint struct {
	offset       int
	line, column *int
}

func assignMetricPositions(ctx context.Context, source string, points []metricPositionPoint) error {
	slices.SortFunc(points, func(a, b metricPositionPoint) int { return cmp.Compare(a.offset, b.offset) })
	line, column, offset := 1, 1, 0
	for _, point := range points {
		if err := ctx.Err(); err != nil {
			return err
		}
		span := source[offset:point.offset]
		if lastNewline := strings.LastIndexByte(span, '\n'); lastNewline >= 0 {
			line += strings.Count(span, "\n")
			column = 1 + utf8.RuneCountInString(span[lastNewline+1:])
		} else {
			column += utf8.RuneCountInString(span)
		}
		offset = point.offset
		*point.line, *point.column = line, column
	}
	return ctx.Err()
}

func finishTreeMetrics(ctx context.Context, source, scope string, sites []treeMetricSite, tokens []metricToken) (sourceMetrics, error) {
	const maxFunctionsPerSource = 32768
	if tokens == nil || len(sites) > maxFunctionsPerSource {
		return sourceMetrics{reason: "structural_budget_limit"}, ctx.Err()
	}
	points := make([]metricPositionPoint, 0, 2*len(sites))
	bodies := metricSpanHashes{pending: make([]metricHashSpan, 0, len(sites)), nested: "nested body"}
	branches := branchBuilder{ctx: ctx, source: source, tokens: tokens}
	for i := range sites {
		if err := ctx.Err(); err != nil {
			return sourceMetrics{}, err
		}
		site := &sites[i]
		if site.start < 0 || site.end <= site.start || site.end > len(source) {
			return sourceMetrics{reason: "invalid_syntax_range"}, ctx.Err()
		}
		points = append(points, metricPositionPoint{site.start, &site.position.StartLine, &site.position.StartColumn},
			metricPositionPoint{site.end, &site.position.EndLine, &site.position.EndColumn})
		if site.branchRegion {
			branches.assign(site.branches, &site.functionMetrics, &points)
			if site.signature != "program" && len(site.branchIssues) != 0 {
				site.fingerprint = branches.key(branchSpan{site.start, site.end})
			}
			continue
		}
		if site.bodyReason == "" {
			if site.start > site.bodyStart || site.bodyStart >= site.bodyEnd || site.bodyEnd > site.end {
				return sourceMetrics{reason: "invalid_syntax_range"}, ctx.Err()
			}
			bodies.pending = append(bodies.pending, metricHashSpan{site.bodyStart, site.bodyEnd, &site.fingerprint})
			branches.assign(site.branches, &site.functionMetrics, &points)
			addSemanticSite(len(source), &site.semantic, &site.functionMetrics, &points)
			site.duplicateBody = branchSpan{site.bodyStart, site.bodyEnd}
			site.functionMetrics.duplicateShape = site.duplicateShape
			setCallChainPositions(site, &points)
		}
	}
	if err := assignMetricPositions(ctx, source, points); err != nil {
		return sourceMetrics{}, err
	}
	bodies.sort()
	var lines []int
	line, offset := 1, 0
	for _, token := range tokens {
		if err := ctx.Err(); err != nil {
			return sourceMetrics{}, err
		}
		if token.start < offset || token.end <= token.start || token.end > len(source) {
			return sourceMetrics{reason: "invalid_syntax_range"}, nil
		}
		line += strings.Count(source[offset:token.start], "\n")
		raw := source[token.start:token.end]
		for fragment := range strings.SplitSeq(raw, "\n") {
			if strings.TrimSpace(fragment) != "" {
				lines = markCodeLine(lines, line)
			}
			line++
		}
		line--
		offset = token.end
		spelling := raw
		if token.spelling != "" {
			spelling = token.spelling
		}
		bodies.closeAt(token.start)
		bodies.writeAt(token.start, strconv.Itoa(len(spelling)), spelling, 0)
	}
	bodies.closeAt(len(source))
	if len(bodies.pending) != 0 {
		return sourceMetrics{reason: "invalid_syntax_range"}, ctx.Err()
	}
	result := sourceMetrics{packageName: scope, codeLines: len(lines), complete: true, duplicateContent: source}
	if len(tokens) <= maxDuplicateTokensPerFile {
		result.duplicateTokens = tokens
	} else {
		result.duplicateTokenLimited = true
	}
	for _, site := range sites {
		if err := ctx.Err(); err != nil {
			return sourceMetrics{}, err
		}
		if site.branchRegion {
			result.branchRegions = append(result.branchRegions, site.functionMetrics)
			continue
		}
		low, _ := slices.BinarySearch(lines, site.position.StartLine)
		high, _ := slices.BinarySearch(lines, site.position.EndLine+1)
		if site.position.EndColumn == 1 && site.position.EndLine > site.position.StartLine {
			high, _ = slices.BinarySearch(lines, site.position.EndLine)
		}
		if site.bodyReason == "" {
			if site.values == nil {
				site.values = map[RuleID]int{}
			}
			site.values[MaxFunctionLines] = high - low
		}
		result.functions = append(result.functions, site.functionMetrics)
	}
	return result, ctx.Err()
}
