package staticanalysis

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type javaLiteralPublicationIndex struct {
	signatures      map[string]RelatedLocation
	signatureFields map[javaLiteralConfigField]string
	decoders        map[string]bool
}

type javaLiteralConfigField struct{ path, owner, field string }

func indexJavaLiteralPublication(ctx context.Context, files []*duplicateFile) javaLiteralPublicationIndex {
	index := javaLiteralPublicationIndex{
		signatures: make(map[string]RelatedLocation), signatureFields: make(map[javaLiteralConfigField]string),
		decoders: make(map[string]bool),
	}
	for _, file := range files {
		if ctx.Err() != nil {
			return index
		}
		if file.source.language != Java || file.literalOnly {
			continue
		}
		metrics := file.source.metrics
		catalog := metrics.javaLiteralCatalog
		for owner, typ := range catalog.decoders {
			if javaExactType(metrics, typ, javaFeignDecoder) {
				index.decoders[javaQualifiedName(metrics.packageName, owner)] = true
			}
		}
		for key, span := range catalog.methods {
			owner, sig, _ := strings.Cut(key, "#")
			if !javaExactType(metrics, catalog.clients[owner], javaFeignClient) {
				continue
			}
			qualified := javaQualifiedName(metrics.packageName, owner)
			names := []string{qualified}
			if short := shortJavaName(owner); short != qualified {
				names = append(names, short)
			}
			for _, name := range names {
				key := name + "#" + sig
				if _, exists := index.signatures[key]; exists || !span.valid() {
					index.signatures[key] = RelatedLocation{}
				} else {
					index.signatures[key] = RelatedLocation{file.source.path, file.position(span)}
				}
			}
		}
		for _, literal := range file.source.metrics.duplicateLiterals {
			site := literal.java
			if site.role == javaLiteralSignatureField && site.field != "" && site.relation != "" &&
				javaExactType(metrics, catalog.decoders[site.owner], javaFeignDecoder) {
				key := javaLiteralConfigField{file.source.path, site.owner, site.field}
				if _, exists := index.signatureFields[key]; exists {
					index.signatureFields[key] = ""
				} else {
					index.signatureFields[key] = site.relation
				}
			}
		}
	}
	return index
}

func javaExactType(metrics sourceMetrics, name, qualified string) bool {
	return name == qualified || metrics.typeAliases[name] == qualified
}

func javaResolvedLiteralType(metrics sourceMetrics, name string) string {
	if imported := metrics.typeAliases[name]; imported != "" {
		return imported
	}
	if strings.Contains(name, ".") {
		return name
	}
	return javaQualifiedName(metrics.packageName, name)
}

const (
	javaRunnerMessage          = "В связанных тестах повторяется сборка runner для HTTP-клиента. Вынесите конфигурацию и свойство адреса в общий локальный метод."
	javaRunnerURLMessage       = "В связанных тестах runner собирается с одной конфигурацией HTTP-клиента и тем же способом подстановки порта и маршрута тестового сервера. Вынесите сборку runner целиком в общий локальный метод."
	javaSchemaReadMessage      = "Два пути разбора одного ответа читают одно и то же поле. Задайте имя поля в одном месте или разберите его общим типом, чтобы проверки не разошлись."
	javaMapReadsMessage        = "Два метода читают один ключ из общей карты. Задайте имя ключа в одном месте, чтобы обращения менялись согласованно."
	javaSchemaMapMessage       = "Этот ключ связывает чтение ответа с формированием ошибки. Если имя поля должно совпадать с обеих сторон, задайте его в одном месте и сохраните независимое ожидание в тесте."
	javaMapReadWriteMessage    = "Чтение и запись обращаются к одному ключу этой карты. Задайте имя ключа в одном месте, чтобы при изменении оба обращения сохранили согласованность."
	javaSchemaExceptionMessage = "Декодер читает поле ответа, а связанный класс исключения формирует поле с тем же ключом. Если контракт требует совпадения, задайте общий ключ для декодера и исключения. Сохраните в тесте независимое ожидание имени поля."
	javaMapFallbackMessage     = "Связанные ветки записывают один и тот же резервный код в одно поле. Объедините запись после выбора ветки или задайте ключ один раз, чтобы обработчики не разошлись."
	javaErrorDetailMessage     = "В двух местах для одного случая строится ошибка с одинаковым статусом, кодом и полями ответа. Вынесите построение общей части ошибки и передавайте сообщение для каждого случая."
	javaQueryParameterMessage  = "Декодер ищет параметр запроса, который передаёт связанный метод HTTP-клиента. Задайте имя параметра в одном месте, чтобы при переименовании декодер продолжил распознавать этот запрос."
)

func (index javaLiteralPublicationIndex) proposals(ctx context.Context, group *duplicateGroup, reasons []string, budget *duplicateBudget) []literalProposal {
	if len(group.after) == 0 || group.after[0].file.source.language != Java {
		return nil
	}
	proposals, seen := make([]literalProposal, 0, 4), make(map[string]int)
	add := func(cause, message string, priority, a, b int) {
		position, ok := seen[cause]
		if !ok {
			position = len(proposals)
			seen[cause] = position
			proposals = append(proposals, literalProposal{cause: cause, message: message, priority: priority})
		}
		proposal := &proposals[position]
		proposal.anchors = append(proposal.anchors, a, b)
		if message == javaQueryParameterMessage {
			for _, i := range []int{a, b} {
				if group.after[i].literal.java.role == javaLiteralQueryRead {
					proposal.preferred = append(proposal.preferred, i)
				}
			}
		}
	}
	var fresh, peers []int
	for i, occurrence := range group.after {
		if ctx.Err() != nil {
			return nil
		}
		if javaLiteralPairRole(occurrence.literal.java.role) && !occurrence.file.literalOnly {
			peers = append(peers, i)
			if reasons[i] == "" {
				fresh = append(fresh, i)
			}
		}
	}
	for _, i := range fresh {
		for _, j := range peers {
			if i == j || reasons[j] == "" && i > j {
				continue
			}
			if !budget.take() {
				return nil
			}
			first, second := group.after[min(i, j)], group.after[max(i, j)]
			if cause, message, priority := index.pair(first, second); cause != "" {
				add(cause, message, priority, i, j)
			}
		}
	}
	proposals = append(proposals, index.reflectionProposals(group, reasons)...)
	proposals = append(proposals, index.signatureProposals(group)...)
	proposals = append(proposals, index.operationProposals(group, budget)...)
	return proposals
}

func javaLiteralPairRole(role javaLiteralRole) bool {
	switch role {
	case javaLiteralRead, javaLiteralWrite, javaLiteralResponseKey, javaLiteralErrorDetail,
		javaLiteralRunnerProperty, javaLiteralQueryRead, javaLiteralQueryParameter:
		return true
	}
	return false
}

func (index javaLiteralPublicationIndex) pair(left, right duplicateOccurrence) (string, string, int) {
	a, b := left.literal.java, right.literal.java
	if a.role > b.role {
		left, right, a, b = right, left, b, a
	}
	sameOwner := left.file == right.file && a.owner == b.owner
	owner := left.file.source.path + "\x00" + a.owner
	value := review.Hash(left.literal.value)
	if a.role == javaLiteralRunnerProperty && b.role == a.role && sameOwner &&
		javaLiteralIsTest(left) && javaLiteralIsTest(right) && a.member != b.member &&
		a.relation != "" && a.relation == b.relation && a.payload != "" && a.payload == b.payload {
		message := javaRunnerMessage
		if a.runnerURL && b.runnerURL {
			message = javaRunnerURLMessage
		}
		return "runner/" + owner + "/" + a.relation, message, 6
	}
	if javaLiteralIsTest(left) || javaLiteralIsTest(right) {
		return "", "", 0
	}
	switch {
	case a.role == javaLiteralRead && b.role == javaLiteralRead && sameOwner && a.member != b.member &&
		a.operation == b.operation:
		source, message := javaSharedReader(left.file.source.metrics.javaLiteralCatalog, a, b)
		if source != "" {
			return "schema/read/" + owner + "/" + source + "/" + value, message, 8
		}
	case a.role == javaLiteralRead && b.role == javaLiteralResponseKey && a.operation == "path" &&
		a.relation != "" && javaLiteralResponseFlow(left, right, sameOwner):
		message := javaSchemaMapMessage
		if !sameOwner {
			message = javaSchemaExceptionMessage
		}
		return "schema/response/" + owner + "/" + a.member + "/" + a.field + "/" + javaLiteralErrorType(right) + "/" + value, message, 9
	case a.role == javaLiteralRead && b.role == javaLiteralWrite && a.operation == "get" && b.operation == "put" &&
		sameOwner && javaSameLiteralBinding(left, right):
		return fmt.Sprintf("map/read_write/%s/%d/%v/%s", owner, left.callable().start, a.binding, value), javaMapReadWriteMessage, 9
	case a.role == javaLiteralWrite && b.role == javaLiteralWrite && sameOwner && a.member == b.member &&
		a.operation == "put" && b.operation == "put" && javaSameLiteralBinding(left, right) &&
		a.payload != "" && a.payload == b.payload && a.region != "" && b.region != "" && a.region != b.region:
		return fmt.Sprintf("schema/fallback/%s/%d/%v/%s", owner, left.callable().start, a.binding, value), javaMapFallbackMessage, 8
	case a.role == javaLiteralErrorDetail && b.role == javaLiteralErrorDetail && a.field != "" && a.field == b.field &&
		javaLiteralErrorType(left) == javaLiteralErrorType(right) &&
		a.payload != "" && a.payload == b.payload && (a.member != b.member || !sameOwner):
		return "error/detail/" + a.payload, javaErrorDetailMessage, 10
	case a.role == javaLiteralQueryRead && b.role == javaLiteralQueryParameter && index.queryParameter(left, right):
		return "query/parameter/" + owner + "/" + value, javaQueryParameterMessage, 10
	}
	return "", "", 0
}

func javaSameLiteralBinding(left, right duplicateOccurrence) bool {
	if left.callable() == nil || left.callable() != right.callable() {
		return false
	}
	a, b := left.literal.java, right.literal.java
	return a.binding.name != "" && a.binding == b.binding &&
		(a.binding.declaration != 0 || left.file.source.metrics.javaLiteralCatalog.fields[javaLiteralReference{a.owner, a.binding.name}])
}

func javaSharedReader(catalog javaLiteralCatalog, a, b javaLiteralEvidence) (string, string) {
	switch a.operation {
	case "path":
		if a.relation != "" && a.relation == b.relation && a.field == b.field {
			if source := catalog.sharedReader(a.reader, b.reader); source != "" {
				return source + "/" + a.field, javaSchemaReadMessage
			}
		}
	case "get":
		return catalog.sharedReader(a.reader, b.reader), javaMapReadsMessage
	}
	return "", ""
}

func javaLiteralIsTest(o duplicateOccurrence) bool {
	site := o.literal.java
	return site.test || o.file.source.metrics.javaLiteralCatalog.testOwners[site.owner]
}

func javaLiteralResponseFlow(reader, writer duplicateOccurrence, sameOwner bool) bool {
	a, b := reader.literal.java, writer.literal.java
	read, write := reader.file.source.metrics, writer.file.source.metrics
	catalog := read.javaLiteralCatalog
	if a.reader.parameter < 0 && !catalog.fields[javaLiteralReference{a.owner, a.reader.source}] {
		return false
	}
	if sameOwner {
		return catalog.operations[a.reader.operation] == 1 && slices.Contains(b.guards, a.reader.operation)
	}
	if b.relation != "super" {
		return false
	}
	qualified := javaQualifiedName(write.packageName, b.owner)
	return catalog.guardedCreation(a.owner, qualified, a.reader.operation) ||
		catalog.guardedCreation(a.owner, b.owner, a.reader.operation) &&
			(read.packageName == write.packageName || read.typeAliases[b.owner] == qualified)
}

func javaLiteralErrorType(o duplicateOccurrence) string {
	site, metrics := o.literal.java, o.file.source.metrics
	typ, created := strings.CutPrefix(site.relation, "new:")
	if !created {
		return javaQualifiedName(metrics.packageName, site.owner)
	}
	return javaResolvedLiteralType(metrics, typ)
}

func (index javaLiteralPublicationIndex) queryParameter(from, to duplicateOccurrence) bool {
	a, b := from.literal.java, to.literal.java
	config := index.signatureFields[javaLiteralConfigField{from.file.source.path, a.owner, a.relation}]
	return config != "" && b.signature != "" && strings.HasSuffix(config, "#"+b.signature) &&
		index.signatures[config].Path == to.file.source.path
}
