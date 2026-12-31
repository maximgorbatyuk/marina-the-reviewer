package staticanalysis

import (
	"cmp"
	"context"
	"slices"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

// Publication records which diagnostics have enough evidence for an inline recommendation.
type Publication struct {
	InlineEligible    bool   `json:"inlineEligible"`
	SuppressionReason string `json:"suppressionReason,omitempty"`
}

func (s Selection) finalizePublication(ctx context.Context, findings []Finding) error {
	if len(findings) == 0 {
		return ctx.Err()
	}
	changed := make(map[string][]int)
	for _, f := range s.files {
		for _, line := range f.file.ChangedLines {
			if err := ctx.Err(); err != nil {
				return err
			}
			if line.Revision == review.Head {
				changed[f.file.NewPath] = append(changed[f.file.NewPath], line.Line)
			}
		}
	}
	type causeKey struct {
		language Language
		cause    string
	}
	groups := map[causeKey][]int{}
	for i := range findings {
		if err := ctx.Err(); err != nil {
			return err
		}
		f := &findings[i]
		cause := f.publicationCause
		f.publicationCause = ""
		explicit := f.Publication != nil
		if explicit && !f.Publication.InlineEligible {
			if f.Publication.SuppressionReason == "" {
				f.Publication = &Publication{SuppressionReason: "unverified_evidence"}
			}
			continue
		}
		if !explicit && diagnosticOnlyRule(f.RuleID) {
			f.Publication = &Publication{SuppressionReason: "low_actionability"}
			continue
		}
		if !validPublicationRange(f.Range) {
			f.Publication = &Publication{SuppressionReason: "unverified_evidence"}
			continue
		}
		if _, ok := slices.BinarySearch(changed[f.Path], f.Range.StartLine); !ok {
			f.Publication = &Publication{SuppressionReason: "unchanged_target"}
			continue
		}
		if !explicit {
			message, eligible := publicationMessages[f.RuleID]
			if !eligible {
				f.Publication = &Publication{SuppressionReason: "unverified_evidence"}
				continue
			}
			f.Message = message
		}
		f.Publication = &Publication{InlineEligible: true}
		if cause != "" {
			key := causeKey{f.Language, cause}
			groups[key] = append(groups[key], i)
		}
	}
	for _, group := range groups {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(group) < 2 {
			continue
		}
		mergePublicationGroup(findings, group)
	}
	suppressLiteralsInSharedExtraction(findings)
	return ctx.Err()
}

func suppressLiteralsInSharedExtraction(findings []Finding) {
	extractions := make(map[string][]int)
	for i, finding := range findings {
		if finding.Publication.InlineEligible && len(finding.publicationExtraction) != 0 {
			extractions[finding.Path] = append(extractions[finding.Path], i)
		}
	}
	for i := range findings {
		finding := &findings[i]
		if finding.RuleID != DuplicateStringLiterals || !finding.Publication.InlineEligible {
			continue
		}
		locations := append(slices.Clone(finding.Related), RelatedLocation{finding.Path, finding.Range})
		for _, index := range extractions[finding.Path] {
			if extractionRemovesLiteralRepetition(findings[index].publicationExtraction, locations) {
				mergePublicationEvidence(findings, index, []int{i})
				break
			}
		}
	}
	for i := range findings {
		findings[i].publicationExtraction = nil
	}
}

func extractionRemovesLiteralRepetition(extraction, occurrences []RelatedLocation) bool {
	if len(occurrences) < 2 {
		return false
	}
	used := make(map[int]bool, len(occurrences))
	for _, occurrence := range occurrences {
		i := slices.IndexFunc(extraction, func(region RelatedLocation) bool {
			return occurrence.Path == region.Path && containsPublicationRange(region.Range, occurrence.Range)
		})
		if i < 0 || used[i] {
			return false
		}
		used[i] = true
	}
	return true
}

func containsPublicationRange(outer, inner Range) bool {
	start := cmp.Or(cmp.Compare(outer.StartLine, inner.StartLine), cmp.Compare(outer.StartColumn, inner.StartColumn))
	end := cmp.Or(cmp.Compare(outer.EndLine, inner.EndLine), cmp.Compare(outer.EndColumn, inner.EndColumn))
	return start <= 0 && end >= 0
}

func validPublicationRange(r Range) bool {
	return r.StartLine > 0 && r.StartColumn > 0 && r.EndColumn > 0 &&
		(r.EndLine > r.StartLine || r.EndLine == r.StartLine && r.EndColumn > r.StartColumn)
}

func mergePublicationGroup(findings []Finding, group []int) {
	representative := slices.MinFunc(group, func(a, b int) int {
		return comparePublicationCandidates(findings[a], findings[b])
	})
	mergePublicationEvidence(findings, representative, group)
}

func mergePublicationEvidence(findings []Finding, representative int, group []int) {
	primary := findings[representative]
	anchor := RelatedLocation{primary.Path, primary.Range}
	related := slices.Clone(primary.Related)
	for _, i := range group {
		if i == representative {
			continue
		}
		f := &findings[i]
		f.Publication = &Publication{SuppressionReason: "duplicate_cause"}
		related = append(related, RelatedLocation{f.Path, f.Range})
		related = append(related, f.Related...)
		if len(primary.publicationExtraction) != 0 && len(f.publicationExtraction) != 0 {
			primary.publicationExtraction = append(primary.publicationExtraction, f.publicationExtraction...)
		}
	}
	related = slices.DeleteFunc(related, func(location RelatedLocation) bool { return location == anchor })
	slices.SortFunc(related, compareRelatedLocations)
	findings[representative].Related = slices.Compact(related)
	slices.SortFunc(primary.publicationExtraction, compareRelatedLocations)
	findings[representative].publicationExtraction = slices.Compact(primary.publicationExtraction)
	if primary.HasStringDuplicateGroup() {
		findings[representative].retainStringDuplicateAnchor(primary.stringDuplicateGroupAnchor())
	}
}

func comparePublicationCandidates(a, b Finding) int {
	priority := func(id RuleID) int {
		if id == DuplicateConditions {
			return 0
		}
		return 1
	}
	width := func(r Range) int {
		if r.EndLine == r.StartLine {
			return r.EndColumn - r.StartColumn
		}
		return 0
	}
	return cmp.Or(
		cmp.Compare(priority(a.RuleID), priority(b.RuleID)),
		cmp.Compare(a.Range.EndLine-a.Range.StartLine, b.Range.EndLine-b.Range.StartLine),
		cmp.Compare(width(a.Range), width(b.Range)),
		compareRelatedLocations(RelatedLocation{a.Path, a.Range}, RelatedLocation{b.Path, b.Range}),
		cmp.Compare(a.RuleID, b.RuleID),
		slices.CompareFunc(a.Related, b.Related, compareRelatedLocations),
		cmp.Compare(a.DeclaringType, b.DeclaringType),
		cmp.Compare(a.Symbol, b.Symbol),
		cmp.Compare(a.Message, b.Message),
	)
}

func diagnosticOnlyRule(rule RuleID) bool {
	switch rule {
	case MaxLineLength, TrailingWhitespace, MaxConsecutiveBlankLines, MissingFinalNewline,
		MaxFileLines, MaxFunctionLines, MaxCyclomaticComplexity, MaxNestingDepth, MaxParameters,
		MaxBooleanOperators, MaxCognitiveComplexity, MaxNestedLoops, MaxLocalVariables,
		MaxSwitchCases, MaxBooleanParameters, MaxMethodsPerType, MaxFieldsPerType,
		MaxDependenciesPerType, MaxReferencedTypes, NamingConvention, MagicNumber, TodoFixme:
		return true
	default:
		return false
	}
}

var publicationMessages = map[RuleID]string{
	DuplicateConditions:        "В этой цепочке добавилась проверка, которая повторяет условие выше. До новой ветки нельзя дойти с истинным условием. Удалите повторную ветку или задайте для неё условие, которое действительно различает случаи.",
	IdenticalBranches:          "Добавленная ветка выполняет те же действия, что и связанная с ней ветка. Если оба условия ведут к одному результату, объедините их и оставьте общий блок действий в одном месте.",
	DuplicateSwitchCases:       "Добавленная ветка выбора повторяет действия связанной ветки. Если варианты должны вести себя одинаково, объедините метки и оставьте один блок действий.",
	EmptyCatch:                 "Новый обработчик оставляет перехваченное исключение без обработки. Если выполнение должно продолжаться, задайте здесь явное действие для этого случая. Если ошибка должна дойти до вызывающего кода, сохраните её при возврате или повторном выбросе.",
	EmptyConditionalBlock:      "Добавленная ветка пуста. Если при этом условии ничего делать не требуется, уберите пустой блок и сохраните вычисление условия, когда оно имеет побочные эффекты.",
	UnreachableCode:            "До добавленной инструкции выполнение не доходит. Удалите её, если она лишняя, или перенесите нужное действие на путь, который выполняется.",
	SelfAssignment:             "Присваивание записывает то же значение обратно в ту же переменную. Уберите лишнее присваивание или проверьте, что справа указан нужный источник.",
	IgnoredError:               "В новом вызове результат ошибки остаётся без обработки. Проверьте возвращённую ошибку и передайте её вызывающему коду или обработайте здесь по контракту вызова.",
	UnusedVariable:             "Новое объявление не используется. Уберите переменную и сохраните вычисление инициализатора, если оно нужно для побочных эффектов.",
	UnusedImport:               "Добавленный импорт нигде не используется. Удалите его, если он не нужен для выполнения инициализации.",
	RedundantBooleanComparison: "Добавленное сравнение с логическим литералом дублирует значение булева выражения. Используйте само выражение или его отрицание.",
	UnnecessaryElse:            "Предыдущая ветка завершает выполнение до нового блока `else`. Перенесите его содержимое после условия, сохранив область видимости локальных переменных.",
}
