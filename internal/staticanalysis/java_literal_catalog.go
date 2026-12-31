package staticanalysis

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/xo/transit"
)

type javaLiteralCatalog struct {
	methods     map[string]branchSpan
	operations  map[javaLiteralOperation]int
	created     map[javaLiteralReference][]javaLiteralOperation
	inputs      map[javaLiteralOperation]map[javaLiteralInput]bool
	configGates map[javaLiteralReference]bool
	configTests map[javaLiteralReference]string
	testOwners  map[string]bool
	fields      map[javaLiteralReference]bool
	clients     map[string]string
	decoders    map[string]string
}

const javaFeignClient = "org.springframework.cloud.openfeign.FeignClient"
const javaFeignDecoder = "feign.codec.ErrorDecoder"

type javaLiteralOperation struct {
	owner, name string
	arguments   int
}

type javaLiteralReference struct{ owner, name string }

var javaConfigKey = regexp.MustCompile(`^([\p{L}_$][\p{L}\p{N}_$.]*)#([\p{L}_$][\p{L}\p{N}_$]*)\(([\p{L}\p{N}_$.,\[\] ]*)\)$`)

func parseJavaConfigKey(quoted string) (string, bool) {
	value, ok := javaStringLiteral(quoted)
	if !ok || len(value) > 512 {
		return "", false
	}
	parts := javaConfigKey.FindStringSubmatch(value)
	if parts == nil {
		return "", false
	}
	params := strings.ReplaceAll(parts[3], " ", "")
	return parts[1] + "#" + parts[2] + "(" + params + ")", true
}

func (catalog *javaLiteralCatalog) recordFeignType(s javaLiteralSyntax, node transit.Node, owner string) {
	for _, modifier := range javaScenarioChildren(node) {
		if modifier.Kind() != "modifiers" || node.Kind() != "interface_declaration" {
			continue
		}
		for _, annotation := range javaScenarioChildren(modifier) {
			name := s.field(annotation, "name")
			if shortJavaName(name) == "FeignClient" {
				if catalog.clients == nil {
					catalog.clients = make(map[string]string)
				}
				catalog.clients[owner] = name
			}
		}
	}
	interfaces := javaScenarioChild(node, "interfaces")
	for _, list := range javaScenarioChildren(interfaces) {
		for _, typ := range javaScenarioChildren(list) {
			name := s.text(typ)
			if shortJavaName(name) == "ErrorDecoder" {
				if catalog.decoders == nil {
					catalog.decoders = make(map[string]string)
				}
				catalog.decoders[owner] = name
			}
		}
	}
}

func (catalog *javaLiteralCatalog) record(s javaLiteralSyntax, node transit.Node, kind, owner string) {
	if owner == "" {
		return
	}
	switch kind {
	case "method_declaration":
		catalog.method(s, node, owner)
	case "field_declaration", "constant_declaration":
		if catalog.fields == nil {
			catalog.fields = make(map[javaLiteralReference]bool)
		}
		for declaration := range node.ChildrenByFieldName("declarator") {
			if name := s.field(declaration, "name"); name != "" {
				catalog.fields[javaLiteralReference{owner, name}] = true
			}
		}
	case "object_creation_expression":
		if name := s.field(node, "type"); name != "" {
			if catalog.created == nil {
				catalog.created = make(map[javaLiteralReference][]javaLiteralOperation)
			}
			if callable := javaLiteralEnclosingMethod(node); callable != (transit.Node{}) {
				ref := javaLiteralReference{owner, name}
				catalog.created[ref] = append(catalog.created[ref], s.controllingCalls(node, callable, owner)...)
			}
		}
	case "method_invocation":
		catalog.configKeyUse(s, node, owner)
	}
}

func (catalog *javaLiteralCatalog) method(s javaLiteralSyntax, node transit.Node, owner string) {
	if s.testMethod(node) {
		if catalog.testOwners == nil {
			catalog.testOwners = make(map[string]bool)
		}
		catalog.testOwners[owner] = true
	}
	params, hasParams := node.ChildByFieldName("parameters")
	name := s.field(node, "name")
	if !hasParams || name == "" {
		return
	}
	if catalog.operations == nil {
		catalog.operations = make(map[javaLiteralOperation]int)
	}
	catalog.operations[javaLiteralOperation{owner, name, len(javaScenarioChildren(params))}]++
	if catalog.clients[owner] == "" {
		return
	}
	signature := s.configSignature(node)
	if signature == "" {
		return
	}
	identifier, _ := node.ChildByFieldName("name")
	if catalog.methods == nil {
		catalog.methods = make(map[string]branchSpan)
	}
	key := owner + "#" + signature
	if _, exists := catalog.methods[key]; exists {
		catalog.methods[key] = branchSpan{}
		return
	}
	catalog.methods[key] = branchSpan{identifier.StartByte(), identifier.EndByte()}
}

func (s javaLiteralSyntax) configSignature(callable transit.Node) string {
	var types []string
	for _, param := range javaScenarioChildren(javaScenarioChild(callable, "parameters")) {
		typ := s.field(param, "type")
		if typ == "" || strings.ContainsAny(typ, "<>") {
			return ""
		}
		types = append(types, shortJavaName(typ)+s.field(param, "dimensions"))
	}
	if name := s.field(callable, "name"); name != "" {
		return fmt.Sprintf("%s(%s)", name, strings.Join(types, ","))
	}
	return ""
}

func (catalog *javaLiteralCatalog) configKeyUse(s javaLiteralSyntax, node transit.Node, owner string) {
	args, ok := node.ChildByFieldName("arguments")
	if !ok {
		return
	}
	receiver, _ := node.ChildByFieldName("object")
	name := s.field(node, "name")
	switch {
	case name == "decode":
		for arg := range args.NamedChildren() {
			if !javaComment(arg.Kind()) {
				if arg.Kind() == "identifier" {
					field := s.text(arg)
					if callable := javaLiteralEnclosingMethod(node); callable != (transit.Node{}) && !s.localBinding(callable, arg) {
						target := s.decodeReceiver(callable, receiver, owner)
						if target != "" {
							if catalog.configTests == nil {
								catalog.configTests = make(map[javaLiteralReference]string)
							}
							key := javaLiteralReference{owner, field}
							if previous, exists := catalog.configTests[key]; exists && previous != target {
								target = ""
							}
							catalog.configTests[key] = target
						}
					}
				}
				break
			}
		}
	case javaLiteralKind(receiver) == "identifier" && (name == "equals" || name == "contains"):
		first := javaLiteralCall{args: args}.argument(0)
		if args.NamedChildCount() == 1 && javaLiteralKind(first) == "identifier" {
			if catalog.configGates == nil {
				catalog.configGates = make(map[javaLiteralReference]bool)
			}
			catalog.configGates[javaLiteralReference{owner, s.text(receiver)}] = true
		}
	}
}
