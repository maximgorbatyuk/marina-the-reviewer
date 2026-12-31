package staticanalysis

import (
	"context"
	"fmt"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func classifyDuplicatePublication(ctx context.Context, finding *Finding, group *duplicateGroup, occurrence duplicateOccurrence) {
	if finding.RuleID == DuplicateMethods && occurrence.function.duplicateProxy != nil {
		classifyProxyDuplicates(ctx, finding, group, occurrence)
		return
	}
	if occurrence.file.source.language == Java {
		classifyJavaSharedCalls(ctx, finding, group, occurrence)
	}
}

func classifyProxyDuplicates(ctx context.Context, finding *Finding, group *duplicateGroup, occurrence duplicateOccurrence) {
	proxy := occurrence.function.duplicateProxy
	for _, peer := range group.after {
		if ctx.Err() != nil {
			return
		}
		if peer.file != occurrence.file || peer.start == occurrence.start || peer.function.duplicateProxy == nil {
			continue
		}
		other := peer.function.duplicateProxy
		if other.setup == proxy.setup && other.module != proxy.module {
			markDuplicateRecommendation(finding, otherLocation(peer), "jest_proxy:"+occurrence.file.source.path+":"+proxy.setup,
				"Две фабрики Jest создают одинаковый Proxy и одинаково обрабатывают отсутствующий экспорт. Вынесите настройку Proxy в общую локальную фабрику. Учтите порядок инициализации Jest при hoisting jest.mock. Регистрация может подняться выше объявления, а фабрика мока выполниться до инициализации общей переменной.")
			return
		}
	}
}

func otherLocation(occurrence duplicateOccurrence) RelatedLocation {
	return RelatedLocation{occurrence.file.source.path, occurrence.position}
}

func markDuplicateRecommendation(finding *Finding, peer RelatedLocation, cause, message string) {
	finding.Related = []RelatedLocation{peer}
	finding.Publication = &Publication{InlineEligible: true}
	finding.publicationCause = cause
	finding.Message = message
}

func classifyJavaSharedCalls(ctx context.Context, finding *Finding, group *duplicateGroup, occurrence duplicateOccurrence) {
	function, span := javaDuplicateCallPrefix(finding.RuleID, occurrence)
	if !span.valid() {
		return
	}
	extraction := []RelatedLocation{{occurrence.file.source.path, occurrence.file.position(span)}}
	var peers []RelatedLocation
	for _, peer := range group.after {
		if ctx.Err() != nil {
			return
		}
		if peer.file != occurrence.file || peer.start == occurrence.start {
			continue
		}
		other, otherSpan := javaDuplicateCallPrefix(finding.RuleID, peer)
		if otherSpan.valid() && function != other && function.owner == other.owner && function.javaSharedCalls.scope == other.javaSharedCalls.scope {
			peers = append(peers, otherLocation(peer))
			extraction = append(extraction, RelatedLocation{peer.file.source.path, peer.file.position(otherSpan)})
		}
	}
	if len(peers) == 0 {
		return
	}
	start, end := occurrence.file.tokenSpan(span)
	var tokens strings.Builder
	for i := start; i < end; i++ {
		token := occurrence.file.tokenLexeme(i)
		if ctx.Err() != nil {
			return
		}
		fmt.Fprintf(&tokens, "%d:%s", len(token.value), token.value)
	}
	cause := "java_calls:" + occurrence.file.source.path + ":" + function.javaSharedCalls.scope + ":" + review.Hash(tokens.String())
	markDuplicateRecommendation(finding, peers[0], cause,
		"В нескольких методах одного класса выполняется одинаковая последовательность вызовов. Вынесите её в общий метод класса, передайте нужные параметры и сохраните порядок вызовов в каждом месте.")
	finding.Related = peers
	finding.publicationExtraction = extraction
}

func javaDuplicateCallPrefix(rule RuleID, occurrence duplicateOccurrence) (*functionMetrics, branchSpan) {
	function := occurrence.function
	if function == nil {
		if callable := occurrence.callable(); callable != nil {
			function = callable.function
		}
	}
	if function == nil || function.owner == "" || !function.javaSharedCalls.prefix.valid() {
		return function, branchSpan{}
	}
	repeated := function.javaSharedCalls
	if rule == DuplicateMethods {
		if repeated.wholeBody {
			return function, repeated.prefix
		}
		return function, branchSpan{}
	}
	start, end := occurrence.file.tokenLexeme(occurrence.start).start, occurrence.file.tokenLexeme(occurrence.end-1).end
	if start != repeated.prefix.start || end > repeated.prefix.end {
		return function, branchSpan{}
	}
	return function, branchSpan{start, end}
}
