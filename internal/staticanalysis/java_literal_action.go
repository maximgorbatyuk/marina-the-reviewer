package staticanalysis

import (
	"fmt"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const (
	javaReflectionMessage          = "Одно приватное поле этого тестового объекта адресуется по строковому имени в нескольких местах. Вынесите доступ к полю в один локальный метод, чтобы при переименовании изменить только одну точку."
	javaReflectionLifecycleMessage = "Тест читает, изменяет и восстанавливает одно приватное поле по строковому имени. Объедините настройку и восстановление в одном локальном помощнике, чтобы после сценария вернуть исходное состояние."
	javaSignatureTestMessage       = "Связанные тестовые сценарии вручную задают одну сигнатуру метода как вход декодера. Задайте тестовую сигнатуру один раз в этом классе, чтобы сценарии проверяли один метод."
	javaSignatureContractMessage   = "Декодер и тестовые вызовы вручную задают одну сигнатуру клиента. При изменении интерфейса ручные копии могут устареть вместе. Проверьте в контрактном тесте значение, которое Feign формирует из объявления связанного метода."
	javaOperationMessage           = "Один код действия передаётся связанным проверкам поиска и доступа. Задайте код в одном месте, чтобы при изменении операция сохранила одну классификацию в диагностике."
)

func (index javaLiteralPublicationIndex) reflectionProposals(group *duplicateGroup, reasons []string) []literalProposal {
	groups := map[string][]int{}
	for i, occurrence := range group.after {
		e := occurrence.literal.java
		if e.role == javaLiteralReflection && e.receiver != "" && javaLiteralIsTest(occurrence) && !occurrence.file.literalOnly {
			key := occurrence.file.source.path + "/" + e.owner + "/" + e.receiver + "/" + review.Hash(occurrence.literal.value)
			if fields := occurrence.file.source.metrics.javaLiteralCatalog.fields; e.localReceiver || !fields[javaLiteralReference{e.owner, e.field}] {
				callable := occurrence.callable()
				if callable == nil {
					continue
				}
				key += fmt.Sprintf("/%d", callable.start)
			}
			groups[key] = append(groups[key], i)
		}
	}
	var proposals []literalProposal
	for key, instances := range groups {
		cleanup, unchangedSetup, reads, writes := false, false, 0, 0
		memberWrites := map[string]int{}
		for _, i := range instances {
			e := group.after[i].literal.java
			cleanup = cleanup || e.cleanup
			unchangedSetup = unchangedSetup || e.setup && reasons[i] == "unchanged_target"
			if e.operation == "getField" {
				reads++
			} else {
				writes++
				if !e.setup {
					memberWrites[e.member]++
				}
			}
		}
		switch {
		case reads > 0 && writes > 1:
			if lifecycle := javaReflectionLifecycle(group, instances); len(lifecycle) != 0 {
				proposals = append(proposals, literalProposal{cause: "reflection/" + key,
					message: javaReflectionLifecycleMessage, anchors: lifecycle, priority: 10})
			}
		case !cleanup && len(memberWrites) >= 2:
			if unchangedSetup {
				instances = javaIndependentReflectionSetups(group, instances, memberWrites)
			}
			if len(instances) != 0 {
				proposals = append(proposals, literalProposal{cause: "reflection/" + key, message: javaReflectionMessage, anchors: instances, priority: 10})
			}
		}
	}
	return proposals
}

func javaIndependentReflectionSetups(group *duplicateGroup, instances []int, memberWrites map[string]int) []int {
	// Distinguish one setup per scenario from a sequence of state changes within a scenario.
	var evidence []int
	overrides := 0
	for _, i := range instances {
		e := group.after[i].literal.java
		if e.setup || memberWrites[e.member] == 1 {
			evidence = append(evidence, i)
			if !e.setup {
				overrides++
			}
		}
	}
	if overrides < 2 {
		return nil
	}
	return evidence
}

func javaReflectionLifecycle(group *duplicateGroup, instances []int) []int {
	for _, read := range instances {
		source := group.after[read]
		a := source.literal.java
		if a.operation != "getField" || a.payload == "" {
			continue
		}
		copies := []int{read}
		restored := false
		for _, write := range instances {
			target := group.after[write]
			b := target.literal.java
			if b.member != a.member || b.operation != "setField" || target.literal.span.start <= source.literal.span.start {
				continue
			}
			copies = append(copies, write)
			restored = restored || b.inFinally && b.payload == a.payload
		}
		if len(copies) > 2 && restored {
			return copies
		}
	}
	return nil
}

func (index javaLiteralPublicationIndex) signatureProposals(group *duplicateGroup) []literalProposal {
	type decoderSites struct {
		gates  []int
		copies []int
		tests  map[string][]int
	}
	byDecoder := make(map[string]*decoderSites)
	for i, occurrence := range group.after {
		e := occurrence.literal.java
		if index.signatures[e.relation].Path == "" || occurrence.file.literalOnly {
			continue
		}
		metrics := occurrence.file.source.metrics
		catalog := metrics.javaLiteralCatalog
		var decoder string
		gate := false
		switch e.role {
		case javaLiteralSignatureInput:
			decoder = e.decoder
		case javaLiteralSignatureField:
			ref := javaLiteralReference{e.owner, e.field}
			if javaLiteralIsTest(occurrence) {
				decoder = catalog.configTests[ref]
			} else if catalog.configGates[ref] {
				decoder, gate = e.owner, true
			}
		default:
			continue
		}
		if decoder == "" {
			continue
		}
		qualified := javaResolvedLiteralType(metrics, decoder)
		if !index.decoders[qualified] {
			continue
		}
		sites := byDecoder[qualified]
		if sites == nil {
			sites = &decoderSites{tests: make(map[string][]int)}
			byDecoder[qualified] = sites
		}
		if gate {
			sites.gates = append(sites.gates, i)
		} else {
			sites.copies = append(sites.copies, i)
			key := occurrence.file.source.path + "/" + e.owner
			sites.tests[key] = append(sites.tests[key], i)
		}
	}
	var proposals []literalProposal
	for decoder, sites := range byDecoder {
		if len(sites.gates) > 0 && len(sites.tests) >= 2 {
			signature := group.after[sites.gates[0]].literal.java.relation
			proposal := literalProposal{cause: "signature/contract/" + decoder + "/" + signature, message: javaSignatureContractMessage,
				anchors: sites.gates, participants: sites.copies, related: []RelatedLocation{index.signatures[signature]}, priority: 12}
			for _, i := range sites.copies {
				proposal.related = append(proposal.related, literalLocation(group.after[i]))
			}
			proposals = append(proposals, proposal)
		}
		for key, indices := range sites.tests {
			if len(indices) >= 2 {
				proposals = append(proposals, literalProposal{cause: "signature/test/" + key + "/" + decoder + "/" + group.after[indices[0]].literal.java.relation,
					message: javaSignatureTestMessage, anchors: indices, priority: 11})
			}
		}
	}
	return proposals
}

func (index javaLiteralPublicationIndex) operationProposals(group *duplicateGroup, budget *duplicateBudget) []literalProposal {
	var proposals []literalProposal
	for i, occurrence := range group.after {
		e := occurrence.literal.java
		if e.role != javaLiteralArgument || e.argument < 1 || e.receiver == "" || javaLiteralIsTest(occurrence) {
			continue
		}
		for j, other := range group.after {
			if !budget.take() {
				return nil
			}
			b := other.literal.java
			if i == j || e.owner == b.owner || b.role != javaLiteralArgument || e.argument != b.argument ||
				e.operation != b.operation || b.receiver != "" && e.receiver != b.receiver || javaLiteralIsTest(other) ||
				e.receiver != review.Hash(shortJavaName(b.owner)) ||
				other.file.source.metrics.javaLiteralCatalog.operations[javaLiteralOperation{b.owner, b.operation, b.arguments}] != 1 {
				continue
			}
			anchors := []int{i, j}
			for k, third := range group.after {
				if !budget.take() {
					return nil
				}
				c := third.literal.java
				if k != j && other.file == third.file && b.owner == c.owner && b.member == c.member &&
					c.role == javaLiteralArgument && c.operation != b.operation && c.argument >= 1 {
					anchors = append(anchors, k)
				}
			}
			if len(anchors) > 2 {
				proposals = append(proposals, literalProposal{
					cause:   fmt.Sprintf("operation/%s/%s/%d/%s", b.owner, b.operation, b.argument, review.Hash(occurrence.literal.value)),
					message: javaOperationMessage, anchors: anchors, priority: 9,
				})
			}
		}
	}
	return proposals
}
