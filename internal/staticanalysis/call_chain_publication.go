package staticanalysis

import "slices"

func setCallChainPositions(site *treeMetricSite, points *[]metricPositionPoint) {
	add := func(span branchSpan, position *Range) {
		if span.valid() && site.start <= span.start && span.end <= site.end {
			*points = append(*points,
				metricPositionPoint{span.start, &position.StartLine, &position.StartColumn},
				metricPositionPoint{span.end, &position.EndLine, &position.EndColumn})
		}
	}
	add(site.callChain, &site.callChainRange)
	for i := range site.javaMvcChains {
		evidence := &site.javaMvcChains[i]
		add(evidence.span, &evidence.position)
		for j := range evidence.matchers {
			matcher := &evidence.matchers[j]
			add(matcher.span, &matcher.position)
		}
	}
}

func refineCallChainFinding(finding *Finding, match functionMatch) {
	finding.Publication = &Publication{SuppressionReason: "low_actionability"}
	if match.function.callChainRange == (Range{}) {
		return
	}
	declaration := match.function.position
	finding.SymbolRange = &declaration
	finding.Range = match.function.callChainRange
	for _, evidence := range match.function.javaMvcChains {
		if evidence.position != finding.Range {
			continue
		}
		if match.before != nil && slices.ContainsFunc(match.before.javaMvcChains, func(previous javaMvcEvidence) bool {
			return previous.request == evidence.request && len(previous.matchers) >= len(evidence.matchers)
		}) {
			finding.Publication = &Publication{SuppressionReason: "unchanged_target"}
			return
		}
		if match.branchLines != nil && projectSymbolLine(match.branchLines, finding.Range.StartLine) > 0 {
			for _, matcher := range evidence.matchers {
				if projectSymbolLine(match.branchLines, matcher.position.StartLine) == 0 {
					finding.Range = matcher.position
					finding.Related = []RelatedLocation{{match.file, evidence.position}}
					break
				}
			}
		}
		finding.Publication = &Publication{InlineEligible: true}
		finding.Message = "Один запрос MockMvc проверяет и контракт ответа, и отсутствие входных значений сценария в его теле. Сгруппируйте проверки статуса и JSON отдельно от проверок отсутствия данных в двух наборах ResultMatcher. Примените оба набора к одному результату, сохранив один запрос и все проверки."
		return
	}
}
