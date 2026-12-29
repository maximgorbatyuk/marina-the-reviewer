package staticanalysis

import (
	"cmp"
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const maxGoSourceBytes = 4 << 20

type goSourceMetrics struct {
	packageName string
	codeLines   int
	functions   []goFunctionMetrics
	complete    bool
}

type goFunctionMetrics struct {
	owner, name, signature, fingerprint, parent string
	closure                                     bool
	position                                    Range
	values                                      map[RuleID]int
}

type goMetricSite struct {
	goFunctionMetrics
	node            ast.Node
	typ             *ast.FuncType
	body            *ast.BlockStmt
	signatureFields [3][]goSignatureField
}

func parseGoMetrics(ctx context.Context, source *review.SourceSnapshot) (goSourceMetrics, error) {
	if err := ctx.Err(); err != nil {
		return goSourceMetrics{}, err
	}
	if source == nil || len(source.Content) > maxGoSourceBytes {
		return goSourceMetrics{}, nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, source.Path, source.Content, parser.SkipObjectResolution|parser.AllErrors)
	if ctx.Err() != nil {
		return goSourceMetrics{}, ctx.Err()
	}
	if err != nil {
		return goSourceMetrics{}, nil
	}
	sites, err := goMetricSites(ctx, file)
	if err != nil {
		return goSourceMetrics{}, err
	}
	physical := fset.File(file.Pos())
	lines, err := scanGoMetrics(ctx, source.Content, physical, sites)
	if err != nil {
		return goSourceMetrics{}, err
	}
	if err := assignGoRanges(ctx, source.Content, physical, sites); err != nil {
		return goSourceMetrics{}, err
	}
	result := goSourceMetrics{packageName: file.Name.Name, codeLines: len(lines), complete: true}
	for _, site := range sites {
		flow, err := measureGoFlow(ctx, site.body)
		if err != nil {
			return goSourceMetrics{}, err
		}
		low, _ := slices.BinarySearch(lines, site.position.StartLine)
		high, _ := slices.BinarySearch(lines, site.position.EndLine+1)
		site.signature = goSignature(site.signatureFields)
		site.values = map[RuleID]int{
			MaxFunctionLines: high - low, MaxParameters: goParameterCount(site.typ.Params),
			MaxCyclomaticComplexity: flow.complexity, MaxNestingDepth: flow.nesting, MaxBooleanOperators: flow.booleanOperators,
		}
		result.functions = append(result.functions, site.goFunctionMetrics)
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
			sites = append(sites, goMetricSite{goFunctionMetrics: goFunctionMetrics{owner: owner, name: n.Name.Name}, node: n, typ: n.Type, body: n.Body})
			scope = goMetricScope{name: n.Name.Name, insideFunction: true}
			if owner != "" {
				scope.name = owner + "." + scope.name
			}
		case *ast.FuncLit:
			parent := scope.name
			if scope.literalDepth > 0 {
				parent += "/literal" + strconv.Itoa(scope.literalDepth)
			}
			sites = append(sites, goMetricSite{goFunctionMetrics: goFunctionMetrics{name: "func literal", parent: parent, closure: true}, node: n, typ: n.Type, body: n.Body})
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

func assignGoRanges(ctx context.Context, source string, file *token.File, sites []goMetricSite) error {
	type point struct {
		offset, site int
		end          bool
	}
	points := make([]point, 0, 2*len(sites))
	for i, site := range sites {
		points = append(points, point{file.Offset(site.node.Pos()), i, false}, point{file.Offset(site.node.End()), i, true})
	}
	slices.SortFunc(points, func(a, b point) int { return cmp.Compare(a.offset, b.offset) })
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
		position := &sites[point.site].position
		if point.end {
			position.EndLine, position.EndColumn = line, column
		} else {
			position.StartLine, position.StartColumn = line, column
		}
	}
	return ctx.Err()
}
