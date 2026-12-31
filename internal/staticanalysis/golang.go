package staticanalysis

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const maxGoSourceBytes = 4 << 20

type goMetricSite struct {
	functionMetrics
	node            ast.Node
	typ             *ast.FuncType
	body            *ast.BlockStmt
	packageScope    bool
	signatureFields [3][]goSignatureField
	semantic        semanticEvidence
}

type goMetricFile struct {
	source   *review.SourceSnapshot
	file     *ast.File
	physical *token.File
	proof    goErrorProof
	tokens   []metricToken
}

func parseGoMetrics(ctx context.Context, source *review.SourceSnapshot) (sourceMetrics, error) {
	if err := ctx.Err(); err != nil {
		return sourceMetrics{}, err
	}
	if source == nil || len(source.Content) > maxGoSourceBytes {
		return sourceMetrics{}, nil
	}
	fset := token.NewFileSet()
	file, err := parseGoFile(fset, source)
	if ctx.Err() != nil {
		return sourceMetrics{}, ctx.Err()
	}
	if err != nil {
		return sourceMetrics{}, nil
	}
	names := goPackageNames(ctx, file)
	proof := newGoErrorProof(ctx, file, fset, names)
	unit := goMetricFile{source: source, file: file, physical: fset.File(file.Pos()), proof: proof}
	return unit.measureParsed(ctx, names)
}

func parseGoFile(fset *token.FileSet, source *review.SourceSnapshot) (*ast.File, error) {
	return parser.ParseFile(fset, source.Path, source.Content,
		parser.SkipObjectResolution|parser.AllErrors|parser.ParseComments)
}

func (unit goMetricFile) measureParsed(ctx context.Context, packageNames map[string]bool) (sourceMetrics, error) {
	sites, err := goMetricSites(ctx, unit.file)
	if err != nil {
		return sourceMetrics{}, err
	}
	lines, tokens, err := scanGoMetrics(ctx, unit.source.Content, unit.physical, sites)
	if err != nil {
		return sourceMetrics{}, err
	}
	unit.tokens = tokens
	return unit.measure(ctx, sites, lines, packageNames)
}

func (unit goMetricFile) measure(ctx context.Context, sites []goMetricSite, lines []int,
	packageNames map[string]bool) (sourceMetrics, error) {
	bindings, err := unit.collectBindings(ctx, sites)
	if err != nil {
		return sourceMetrics{}, err
	}
	result := sourceMetrics{
		packageName: unit.file.Name.Name, codeLines: len(lines), complete: true,
		duplicateContent: unit.source.Content, goNames: packageNames,
	}
	if err := unit.collectFile(ctx, bindings, &result); err != nil {
		return sourceMetrics{}, err
	}
	if err := unit.collectFunctions(ctx, sites, lines, &result); err != nil {
		return sourceMetrics{}, err
	}
	return result, ctx.Err()
}

func (unit goMetricFile) collectBindings(ctx context.Context, sites []goMetricSite) (*goBindings, error) {
	bindings := unit.newGoBindings(ctx)
	for i := range sites {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		site := &sites[i]
		site.semantic = unit.proof.collect(ctx, site, unit.physical)
		bindings.collect(site, &site.semantic)
		limitConditionalGoBuiltins(&site.semantic, unit.proof.conditionalNames)
	}
	return bindings, assignGoRanges(ctx, unit.source.Content, unit.physical, sites, unit.tokens)
}

func (unit goMetricFile) collectFile(ctx context.Context, bindings *goBindings, result *sourceMetrics) error {
	if len(unit.tokens) <= maxDuplicateTokensPerFile {
		result.duplicateTokens = unit.tokens
		result.duplicateBoundaries = goDuplicateBoundaries(ctx, unit.file, unit.physical, unit.tokens)
		result.duplicateBlockExcluded = []branchSpan{{unit.physical.Offset(unit.file.Package), unit.physical.Offset(unit.file.Name.End())}}
		for _, declaration := range unit.file.Decls {
			if nonExecutable, ok := declaration.(*ast.GenDecl); ok &&
				(nonExecutable.Tok == token.IMPORT || nonExecutable.Tok == token.TYPE || nonExecutable.Tok == token.CONST) {
				result.duplicateBlockExcluded = append(result.duplicateBlockExcluded,
					branchSpan{unit.physical.Offset(nonExecutable.Pos()), unit.physical.Offset(nonExecutable.End())})
			}
		}
	} else {
		result.duplicateTokenLimited = true
	}
	result.duplicateLiterals, result.duplicateLiteralReason = goDuplicateLiterals(
		ctx, unit.file, unit.physical, unit.source.Content,
	)
	result.style = goStyleEvidence(ctx, unit.file, unit.physical, unit.source, unit.proof.info)
	result.goErrorResults = unit.proof.errorResults(ctx, unit.file)
	preamble := unit.source.Content[:unit.physical.Offset(unit.file.Package)]
	result.goConstrained = goConstrainedSource(unit.source.Path, preamble)
	fileEvidence := unit.proof.collectPackage(ctx, unit.file, unit.physical)
	bindings.imports(unit.file, &fileEvidence)
	var err error
	result.semanticIssues, result.semanticReasons, err = finishSemanticEvidence(ctx, unit.source.Content, fileEvidence)
	if err != nil {
		return err
	}
	result.types, result.typeAliases = goTypeParts(ctx, unit.physical, unit.file, unit.proof)
	if result.goConstrained {
		for i := range result.types {
			result.types[i].reasons = map[RuleID]string{}
			for _, id := range typeRuleIDs() {
				result.types[i].reasons[id] = "go_build_constraint_unresolved"
			}
		}
	}
	return finishTypeParts(ctx, unit.source.Content, result.types)
}

func (unit goMetricFile) collectFunctions(ctx context.Context, sites []goMetricSite, lines []int,
	result *sourceMetrics) error {
	packageTypes := goFileTypes(unit.file)
	chains := make([]branchSpan, 0, len(sites))
	for _, site := range sites {
		var visibleTypes map[string]bool
		if site.packageScope {
			// A nested literal can capture a binding that shadows a package type.
			visibleTypes = packageTypes
		}
		flow, err := measureGoFlow(ctx, site, visibleTypes)
		if err != nil {
			return err
		}
		low, _ := slices.BinarySearch(lines, site.position.StartLine)
		high, _ := slices.BinarySearch(lines, site.position.EndLine+1)
		site.signature = goSignature(site.signatureFields)
		site.values = map[RuleID]int{
			MaxFunctionLines: high - low, MaxParameters: goParameterCount(site.typ.Params),
			MaxCyclomaticComplexity: flow.complexity, MaxNestingDepth: flow.nesting,
			MaxBooleanOperators: flow.booleanOperators,
		}
		flow.structure.addValues(site.values)
		chains = append(chains, flow.structure.chainSpan)
		site.duplicateBody = branchSpan{unit.physical.Offset(site.body.Pos()), unit.physical.Offset(site.body.End())}
		site.duplicateShape = site.fingerprint
		site.goBooleanParams = goBooleanParameters(site.typ, site.node, unit.proof)
		result.functions = append(result.functions, site.functionMetrics)
	}
	var points []metricPositionPoint
	for i, span := range chains {
		if span.valid() {
			position := &result.functions[i].callChainRange
			points = append(points,
				metricPositionPoint{unit.physical.Offset(token.Pos(span.start)), &position.StartLine, &position.StartColumn},
				metricPositionPoint{unit.physical.Offset(token.Pos(span.end)), &position.EndLine, &position.EndColumn})
		}
	}
	return assignMetricPositions(ctx, unit.source.Content, points)
}

type goMetricScope struct {
	name           string
	literalDepth   int
	insideFunction bool
}

func goMetricSites(ctx context.Context, file *ast.File) ([]goMetricSite, error) {
	var sites []goMetricSite
	targets := map[*ast.FuncLit]string{}
	scopes := []goMetricScope{{}}
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			scopes = scopes[:len(scopes)-1]
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		scope := scopes[len(scopes)-1]
		switch n := node.(type) {
		case *ast.FuncDecl:
			if n.Body == nil {
				return false
			}
			indexGoAssignments(ctx, targets, n.Body)
			owner := goMetricReceiver(n.Recv)
			sites = append(sites, goMetricSite{
				functionMetrics: functionMetrics{owner: owner, name: n.Name.Name},
				node:            n, typ: n.Type, body: n.Body, packageScope: true,
			})
			scope = goMetricScope{name: n.Name.Name, insideFunction: true}
			if owner != "" {
				scope.name = owner + "." + scope.name
			}
		case *ast.FuncLit:
			indexGoAssignments(ctx, targets, n.Body)
			parent := scope.name
			if scope.literalDepth > 0 {
				parent += "/literal" + strconv.Itoa(scope.literalDepth)
			}
			sites = append(sites, goMetricSite{
				functionMetrics: functionMetrics{name: "func literal", parent: parent, closure: true},
				node:            n, typ: n.Type, body: n.Body, packageScope: !scope.insideFunction,
			})
			sites[len(sites)-1].goAssignment = targets[n]
			scope.insideFunction = true
			scope.literalDepth++
		case *ast.ValueSpec:
			if !scope.insideFunction && len(n.Names) == 1 {
				scope.name = n.Names[0].Name
			}
		}
		scopes = append(scopes, scope)
		return true
	})
	return sites, ctx.Err()
}

func goMetricReceiver(fields *ast.FieldList) string {
	if fields == nil || len(fields.List) == 0 {
		return ""
	}
	receiver := ast.Unparen(fields.List[0].Type)
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = ast.Unparen(pointer.X)
	}
	switch indexed := receiver.(type) {
	case *ast.IndexExpr:
		receiver = indexed.X
	case *ast.IndexListExpr:
		receiver = indexed.X
	}
	if name, ok := receiver.(*ast.Ident); ok {
		return name.Name
	}
	return ""
}

func assignGoRanges(ctx context.Context, source string, file *token.File, sites []goMetricSite, tokens []metricToken) error {
	points := make([]metricPositionPoint, 0, 2*len(sites))
	builder := branchBuilder{ctx: ctx, source: source, tokens: tokens, limited: len(tokens) > maxBranchTokensPerFile}
	collector := goBranchCollector{ctx: ctx, file: file, remaining: maxBranchTokensPerFile, keys: &builder}
	for i := range sites {
		site := &sites[i]
		points = append(points, metricPositionPoint{file.Offset(site.node.Pos()), &site.position.StartLine, &site.position.StartColumn},
			metricPositionPoint{file.Offset(site.node.End()), &site.position.EndLine, &site.position.EndColumn})
		if !builder.limited {
			builder.assign(collector.collect(site), &site.functionMetrics, &points)
		} else {
			builder.assign(branchEvidence{limited: true}, &site.functionMetrics, &points)
		}
		addSemanticSite(len(source), &site.semantic, &site.functionMetrics, &points)
	}
	return assignMetricPositions(ctx, source, points)
}
