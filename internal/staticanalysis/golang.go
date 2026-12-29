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

func parseGoMetrics(ctx context.Context, source *review.SourceSnapshot) (sourceMetrics, error) {
	if err := ctx.Err(); err != nil {
		return sourceMetrics{}, err
	}
	if source == nil || len(source.Content) > maxGoSourceBytes {
		return sourceMetrics{}, nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, source.Path, source.Content, parser.SkipObjectResolution|parser.AllErrors|parser.ParseComments)
	if ctx.Err() != nil {
		return sourceMetrics{}, ctx.Err()
	}
	if err != nil {
		return sourceMetrics{}, nil
	}
	sites, err := goMetricSites(ctx, file)
	if err != nil {
		return sourceMetrics{}, err
	}
	physical := fset.File(file.Pos())
	lines, tokens, err := scanGoMetrics(ctx, source.Content, physical, sites)
	if err != nil {
		return sourceMetrics{}, err
	}
	typeProof := newGoErrorProof(ctx, file, fset)
	bindings := newGoBindings(ctx, typeProof.info, file, physical, source.Content, tokens)
	for i := range sites {
		if err := ctx.Err(); err != nil {
			return sourceMetrics{}, err
		}
		site := &sites[i]
		site.semantic = typeProof.collect(ctx, site, physical)
		bindings.collect(site, &site.semantic)
	}
	if err := assignGoRanges(ctx, source.Content, physical, sites, tokens); err != nil {
		return sourceMetrics{}, err
	}
	result := sourceMetrics{packageName: file.Name.Name, codeLines: len(lines), complete: true, duplicateContent: source.Content}
	if len(tokens) <= maxDuplicateTokensPerFile {
		result.duplicateTokens = tokens
		result.duplicateBoundaries = goDuplicateBoundaries(ctx, file, physical, tokens)
	} else {
		result.duplicateTokenLimited = true
	}
	result.duplicateLiterals, result.duplicateLiteralReason = goDuplicateLiterals(ctx, file, physical, source.Content)
	result.style = goStyleEvidence(ctx, file, physical, source, typeProof.info)
	result.goNames = goPackageNames(ctx, file)
	result.goErrorResults = typeProof.errorResults(ctx, file)
	result.goConstrained = goConstrainedSource(source.Path, source.Content[:physical.Offset(file.Package)])
	fileEvidence := typeProof.collectPackage(ctx, file, physical)
	bindings.imports(file, &fileEvidence)
	result.semanticIssues, result.semanticReasons, err = finishSemanticEvidence(ctx, source.Content, fileEvidence)
	if err != nil {
		return sourceMetrics{}, err
	}
	packageTypes := goFileTypes(file)
	result.types, result.typeAliases = goTypeParts(ctx, physical, file)
	if result.goConstrained {
		for i := range result.types {
			result.types[i].reasons = map[RuleID]string{}
			for _, id := range typeRuleIDs() {
				result.types[i].reasons[id] = "go_build_constraint_unresolved"
			}
		}
	}
	if err := finishTypeParts(ctx, source.Content, result.types); err != nil {
		return sourceMetrics{}, err
	}
	for _, site := range sites {
		var visibleTypes map[string]bool
		if site.packageScope {
			// A nested literal can capture a binding that shadows a package type.
			visibleTypes = packageTypes
		}
		flow, err := measureGoFlow(ctx, site, visibleTypes)
		if err != nil {
			return sourceMetrics{}, err
		}
		low, _ := slices.BinarySearch(lines, site.position.StartLine)
		high, _ := slices.BinarySearch(lines, site.position.EndLine+1)
		site.signature = goSignature(site.signatureFields)
		site.values = map[RuleID]int{
			MaxFunctionLines: high - low, MaxParameters: goParameterCount(site.typ.Params),
			MaxCyclomaticComplexity: flow.complexity, MaxNestingDepth: flow.nesting, MaxBooleanOperators: flow.booleanOperators,
		}
		flow.structure.addValues(site.values)
		site.duplicateBody = branchSpan{physical.Offset(site.body.Pos()), physical.Offset(site.body.End())}
		site.duplicateShape = site.fingerprint
		site.goBooleanParams = goBooleanParameters(site.typ, site.node)
		result.functions = append(result.functions, site.functionMetrics)
	}
	return result, ctx.Err()
}

type goMetricScope struct {
	name           string
	literalDepth   int
	insideFunction bool
}

func goMetricSites(ctx context.Context, file *ast.File) ([]goMetricSite, error) {
	var sites []goMetricSite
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
			parent := scope.name
			if scope.literalDepth > 0 {
				parent += "/literal" + strconv.Itoa(scope.literalDepth)
			}
			sites = append(sites, goMetricSite{
				functionMetrics: functionMetrics{name: "func literal", parent: parent, closure: true},
				node:            n, typ: n.Type, body: n.Body, packageScope: !scope.insideFunction,
			})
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
	collector := goBranchCollector{ctx: ctx, file: file, remaining: maxBranchTokensPerFile}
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
