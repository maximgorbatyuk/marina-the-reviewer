package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"iter"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dobbo-ca/gositter"
	"github.com/xo/transit"
)

type managedNode interface {
	Kind() string
}

type managedSyntax[N managedNode] struct {
	isNull   func(N) bool
	span     func(N) branchSpan
	field    func(N, string) N
	named    func(N) iter.Seq[N]
	children func(N) iter.Seq[N]
}

func (syntax managedSyntax[N]) kind(node N) string {
	if syntax.isNull(node) {
		return ""
	}
	return node.Kind()
}

func javaSemanticNull(node transit.Node) bool {
	return node == (transit.Node{})
}

var javaSemanticSyntax = managedSyntax[transit.Node]{
	isNull: javaSemanticNull,
	span: func(n transit.Node) branchSpan {
		if n == (transit.Node{}) {
			return branchSpan{}
		}
		return javaBranchSpan(n)
	},
	field: func(n transit.Node, name string) transit.Node {
		if n == (transit.Node{}) {
			return n
		}
		child, _ := n.ChildByFieldName(name)
		return child
	},
	named: transit.Node.NamedChildren, children: transit.Node.Children,
}

var csharpSemanticSyntax = managedSyntax[gositter.Node]{
	isNull: gositter.Node.IsNull, span: csharpBranchSpan, field: gositter.Node.ChildByFieldName,
	named: func(n gositter.Node) iter.Seq[gositter.Node] { return slices.Values(n.NamedChildren(nil)) },
	children: func(n gositter.Node) iter.Seq[gositter.Node] {
		return slices.Values(n.Children(nil))
	},
}

type managedBinding struct {
	key                       string
	location                  branchSpan
	owner                     *managedCallable
	local, read, boolean      bool
	unknown, addressSensitive bool
	captureUncertain          bool
}

type managedScope struct {
	parent           *managedScope
	values           map[string]*managedBinding
	javaMethods      map[string]bool
	key              string
	captureUncertain bool
}

func (s *managedScope) lookup(name string) *managedBinding {
	for ; s != nil; s = s.parent {
		if binding := s.values[name]; binding != nil {
			return binding
		}
		if s.captureUncertain {
			return nil
		}
	}
	return nil
}

type managedPendingFact struct {
	rule         RuleID
	where        branchSpan
	key, message string
}

type managedCallable struct {
	evidence               *semanticEvidence
	flow                   []managedPendingFact
	labels                 bool
	possiblyExpressionTree bool
}

type managedImporter struct {
	alias, key string
	where      branchSpan
	javaStatic bool
}

type managedScanner[N managedNode] struct {
	ctx                context.Context
	source             []byte
	lang               Language
	syntax             managedSyntax[N]
	sites              map[int]*managedCallable
	file               semanticEvidence
	bindings           []*managedBinding
	imports            []managedImporter
	namesUsed          map[string]bool
	remaining          int
	fileBytes          int
	top                *managedCallable
	topScope           managedScope
	siteOffset         func(int) int
	script             bool
	javaPatterns       map[int]*managedBinding
	javaPatternOwners  map[int]*managedCallable
	javaStaticUses     map[string]bool
	javaStaticUnproved map[string]bool
}

func collectManagedSemantic[N managedNode](
	ctx context.Context, root N, source []byte, language Language, syntax managedSyntax[N],
	sites []treeMetricSite, relocate func(int) int, script bool,
) semanticEvidence {
	scan := managedScanner[N]{
		ctx: ctx, source: source, lang: language, syntax: syntax,
		sites: map[int]*managedCallable{}, namesUsed: map[string]bool{}, remaining: 1 << 19, fileBytes: 16 << 20,
		siteOffset: relocate, script: script,
	}
	scan.registerSemanticSites(sites)
	if language == Java {
		scan.javaStaticUses, scan.javaStaticUnproved = map[string]bool{}, map[string]bool{}
	}
	scan.walk(root, "", &managedScope{}, nil, managedWalk{}, 0)
	scan.recordUnusedBindings()
	scan.recordCallableFlow()

	if relocate != nil {
		scan.file.relocate(relocate)
	}
	return scan.file
}

func (s *managedScanner[N]) registerSemanticSites(sites []treeMetricSite) {
	for i := range sites {
		site := &sites[i]
		if site.branchRegion || site.bodyReason != "" {
			continue
		}
		callable := &managedCallable{evidence: &site.semantic}
		if site.name == "top-level statements" {
			s.top = callable
			if s.script {
				callable.evidence.limitRule(UnusedVariable, "csharp_script_variable_scope_unresolved")
			}
		}
		s.sites[site.start] = callable
	}
}

func (s *managedScanner[N]) recordUnusedBindings() {
	if s.remaining > 0 && s.ctx.Err() == nil {
		for start, owner := range s.javaPatternOwners {
			if s.javaPatterns[start] == nil {
				owner.evidence.limitRule(UnusedVariable, "java_pattern_scope_unresolved")
			}
		}
		for _, binding := range s.bindings {
			if s.script && binding.owner == s.top {
				continue
			}
			if binding.captureUncertain && !binding.read && binding.owner != nil {
				binding.owner.evidence.limitRule(UnusedVariable, "java_capture_member_unresolved")
			}
			if binding.local && !binding.read && !binding.unknown && binding.owner != nil {
				binding.owner.evidence.record(UnusedVariable, binding.location, binding.key,
					"This local variable is never read within its scope")
			}
		}
		importCounts := map[string]int{}
		for _, declaration := range s.imports {
			if declaration.javaStatic {
				importCounts[declaration.alias]++
			}
		}
		for _, declaration := range s.imports {
			short, attribute := strings.CutSuffix(declaration.alias, "Attribute")
			if s.lang == CSharp && attribute && s.namesUsed[short] {
				continue
			}
			used := s.namesUsed[declaration.alias]
			if declaration.javaStatic {
				used = s.javaStaticUses[declaration.alias]
				if s.javaStaticUnproved[declaration.alias] || used && importCounts[declaration.alias] > 1 {
					s.file.limitRule(UnusedImport, "java_static_import_member_unresolved")
					continue
				}
			}
			if !used {
				s.file.record(UnusedImport, declaration.where, declaration.key,
					"This explicit import is never referenced in this file")
			}
		}
	}
}

func (s *managedScanner[N]) recordCallableFlow() {
	for _, site := range s.sites {
		if site.labels {
			site.evidence.limitRule(UnreachableCode, "managed_label_flow_unresolved")
			site.evidence.limitRule(UnnecessaryElse, "managed_label_flow_unresolved")
		} else if s.remaining > 0 {
			for _, fact := range site.flow {
				site.evidence.record(fact.rule, fact.where, fact.key, fact.message)
			}
		}
		if s.remaining <= 0 {
			for _, rule := range []RuleID{UnreachableCode, SelfAssignment, UnusedVariable, RedundantBooleanComparison, UnnecessaryElse} {
				site.evidence.limitRule(rule, "managed_semantic_scan_limit")
			}
		}
		if s.siteOffset != nil {
			site.evidence.relocate(s.siteOffset)
		}
	}
	if s.remaining <= 0 {
		s.file.limitRule(UnusedImport, "managed_semantic_scan_limit")
	}
}

func (s *managedScanner[N]) text(node N) string {
	span := s.syntax.span(node)
	if span.start < 0 || span.end > len(s.source) || span.start >= span.end {
		return ""
	}
	return string(s.source[span.start:span.end])
}

func (s *managedScanner[N]) identifier(node N) string {
	name := s.text(node)
	if s.lang != CSharp {
		return name
	}
	name = strings.TrimPrefix(name, "@")
	if !strings.ContainsRune(name, '\\') && !strings.ContainsFunc(name, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) {
		return name
	}
	var normalized strings.Builder
	for len(name) != 0 {
		r, width := utf8.DecodeRuneInString(name)
		if r == '\\' {
			if len(name) < 2 {
				return ""
			}
			switch name[1] {
			case 'u':
				width = 6
			case 'U':
				width = 10
			default:
				return ""
			}
			if len(name) < width {
				return ""
			}
			value, err := strconv.ParseUint(name[2:width], 16, 32)
			r = rune(value)
			if err != nil || !utf8.ValidRune(r) {
				return ""
			}
		}
		if !unicode.Is(unicode.Cf, r) {
			normalized.WriteRune(r)
		}
		name = name[width:]
	}
	return normalized.String()
}

func (s *managedScanner[N]) same(left, right N) bool {
	return s.syntax.kind(left) != "" && s.syntax.kind(right) != "" && s.syntax.span(left) == s.syntax.span(right)
}

func (s *managedScanner[N]) fingerprint(node N) string {
	hash := sha256.New()
	var write func(N)
	write = func(current N) {
		if s.remaining <= 0 || s.ctx.Err() != nil {
			return
		}
		s.remaining--
		kind := s.syntax.kind(current)
		if kind == "" || kind == "comment" || javaComment(kind) {
			return
		}
		leaf := true
		for child := range s.syntax.children(current) {
			leaf = false
			write(child)
			if s.remaining <= 0 {
				return
			}
		}
		if leaf {
			spelling := s.text(current)
			s.fileBytes -= len(spelling)
			if s.fileBytes < 0 {
				s.remaining = 0
				return
			}
			_, _ = io.WriteString(hash, kind)
			_, _ = io.WriteString(hash, "\x00")
			_, _ = io.WriteString(hash, spelling)
			_, _ = io.WriteString(hash, "\x00")
		}
	}
	write(node)
	return hex.EncodeToString(hash.Sum(nil))
}

func (s *managedScanner[N]) bind(scope *managedScope, name N, owner *managedCallable, options managedWalk, unknown bool) {
	if s.syntax.kind(name) != "identifier" {
		return
	}
	spelling := s.identifier(name)
	if spelling == "" || spelling == "_" {
		return
	}
	if scope.values == nil {
		scope.values = map[string]*managedBinding{}
	}
	if old := scope.values[spelling]; old != nil {
		old.unknown, unknown = true, true
	}
	binding := &managedBinding{
		location: s.syntax.span(name), owner: owner, local: options.isLocal && !options.implicitRead,
		boolean: options.boolean, addressSensitive: options.addressSensitive,
		key: scope.key + "\x00" + options.branchContext + "\x00" + spelling, unknown: unknown,
	}
	scope.values[spelling] = binding
	s.bindings = append(s.bindings, binding)
}

func (s *managedScanner[N]) boolType(typ, declaration N) bool {
	if s.syntax.kind(s.syntax.field(declaration, "dimensions")) != "" {
		return false
	}
	if s.lang == Java {
		return s.syntax.kind(typ) == "boolean_type"
	}
	return s.syntax.kind(typ) == "predefined_type" && s.text(typ) == "bool"
}

func (s *managedScanner[N]) syntaxHas(node N, kinds ...string) bool {
	for child := range s.syntax.children(node) {
		if slices.Contains(kinds, s.syntax.kind(child)) {
			return true
		}
	}
	return false
}

func (s *managedScanner[N]) assignment(node N, scope *managedScope, owner *managedCallable, branchContext string) {
	if s.syntax.kind(s.syntax.field(node, "operator")) != "=" {
		return
	}
	left, right := s.syntax.field(node, "left"), s.syntax.field(node, "right")
	if s.syntax.kind(left) == "identifier" && s.syntax.kind(right) == "identifier" {
		name := s.identifier(left)
		if name == "" || name != s.identifier(right) || name == "_" {
			return
		}
		if binding := scope.lookup(name); binding != nil && !binding.unknown && !binding.addressSensitive {
			owner.evidence.record(SelfAssignment, s.syntax.span(node), binding.key+"\x00"+branchContext, "Both sides of this assignment resolve to the same local binding")
			return
		}
	} else if spelling := s.text(left); spelling == "" || spelling != s.text(right) {
		return
	}
	owner.evidence.limitRule(SelfAssignment, "managed_assignment_binding_unresolved")
}

func (s *managedScanner[N]) booleanComparison(node N, scope *managedScope, owner *managedCallable) {
	op := s.syntax.kind(s.syntax.field(node, "operator"))
	if op != "==" && op != "!=" {
		return
	}
	left, right := s.syntax.field(node, "left"), s.syntax.field(node, "right")
	if s.literalBoolean(left) {
		left, right = right, left
	}
	if !s.literalBoolean(right) || s.literalBoolean(left) {
		return
	}
	if owner.possiblyExpressionTree {
		owner.evidence.limitRule(RedundantBooleanComparison, "csharp_expression_tree_target_unresolved")
		return
	}
	for s.syntax.kind(left) == "parenthesized_expression" {
		var child N
		for item := range s.syntax.named(left) {
			if s.syntax.kind(item) != "comment" && !javaComment(s.syntax.kind(item)) {
				child = item
				break
			}
		}
		left = child
	}
	if s.syntax.kind(left) == "identifier" {
		if binding := scope.lookup(s.identifier(left)); binding != nil && binding.boolean && !binding.unknown && !binding.addressSensitive {
			owner.evidence.record(RedundantBooleanComparison, s.syntax.span(node), binding.key+op+s.text(right), "This comparison can be expressed directly using its proven primitive Boolean operand")
			return
		}
	}
	owner.evidence.limitRule(RedundantBooleanComparison, "managed_boolean_type_unresolved")
}

func (s *managedScanner[N]) literalBoolean(node N) bool {
	kind := s.syntax.kind(node)
	return kind == "true" || kind == "false" || kind == "boolean_literal"
}

func (s *managedScanner[N]) readImport(node N) {
	if s.lang == Java {
		static := s.syntaxHas(node, "static")
		if s.syntaxHas(node, "asterisk", "*") {
			reason := "java_wildcard_package_unresolved"
			if static {
				reason = "java_static_wildcard_members_unresolved"
			}
			s.file.limitRule(UnusedImport, reason)
			return
		}
		for child := range s.syntax.named(node) {
			if s.syntax.kind(child) == "scoped_identifier" {
				name := s.text(s.syntax.field(child, "name"))
				if name != "" {
					prefix := "import"
					if static {
						prefix = "import static"
					}
					s.imports = append(s.imports, managedImporter{
						alias: name, key: javaQualifiedName(prefix, s.fingerprint(child)),
						where: s.syntax.span(node), javaStatic: static,
					})
					return
				}
			}
		}
		s.file.limitRule(UnusedImport, "java_import_scope_unresolved")
		return
	}
	if s.script {
		s.file.limitRule(UnusedImport, "csharp_script_import_context_unresolved")
		return
	}
	s.markUsingReferences(node, s.syntax.field(node, "name"), 0)
	name := s.identifier(s.syntax.field(node, "name"))
	if name == "" || s.syntaxHas(node, "global", "static", "unsafe") {
		s.file.limitRule(UnusedImport, "csharp_import_scope_unresolved")
		return
	}
	s.imports = append(s.imports, managedImporter{alias: name, key: name + ":" + s.fingerprint(node), where: s.syntax.span(node)})
}

func (s *managedScanner[N]) markUsingReferences(node, declaration N, depth int) {
	if s.remaining <= 0 || depth > maxTreeDepth || s.ctx.Err() != nil || s.same(node, declaration) {
		return
	}
	s.remaining--
	if s.syntax.kind(node) == "identifier" {
		s.namesUsed[s.identifier(node)] = true
		return
	}
	for child := range s.syntax.named(node) {
		s.markUsingReferences(child, declaration, depth+1)
	}
}
