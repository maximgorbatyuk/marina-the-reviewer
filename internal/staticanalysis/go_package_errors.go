package staticanalysis

import (
	"context"
	"go/types"
	"maps"
	"slices"
)

type goErrorSignature struct {
	results                    []goErrorResult
	typeParameters, parameters int
	variadic                   bool
}

func goDeclaredErrorSignature(binding types.Object) (goErrorSignature, bool) {
	function, ok := binding.(*types.Func)
	if !ok {
		return goErrorSignature{}, false
	}
	signature := function.Signature()
	typeParameters := signature.TypeParams()
	if !goUnconstrainedTypeParameters(typeParameters) {
		return goErrorSignature{}, false
	}
	results := signature.Results()
	values := make([]goErrorResult, results.Len())
	for i := range values {
		values[i] = classifyGoErrorResult(results.At(i).Type())
	}
	return goErrorSignature{values, typeParameters.Len(), signature.Params().Len(), signature.Variadic()}, true
}

func goUnconstrainedTypeParameters(parameters *types.TypeParamList) bool {
	// Cross-file evidence has no type checker to validate narrower constraints.
	for i := range parameters.Len() {
		if !types.Identical(parameters.At(i).Constraint(), types.Universe.Lookup("any").Type()) {
			return false
		}
	}
	return true
}

func (signature goErrorSignature) matches(call *goDiscard) bool {
	if call.typeArguments != signature.typeParameters || call.width > 0 && call.width != len(signature.results) {
		return false
	}
	if call.typeArguments == 0 {
		return true
	}
	if call.spread {
		return signature.variadic && call.arguments == signature.parameters
	}
	if signature.variadic {
		return call.arguments >= signature.parameters-1
	}
	return call.arguments == signature.parameters
}

type goPackageErrorResult struct {
	signature goErrorSignature
	proven    bool
}

func indexGoPackageErrorResults(
	ctx context.Context, sources []analyzedSource,
) map[goPackageVariant]map[string]goPackageErrorResult {
	packages := map[goPackageVariant]map[string]goPackageErrorResult{}
	for _, source := range sources {
		if ctx.Err() != nil {
			break
		}
		for _, variant := range goSourceVariant(source).visibleIn() {
			signatures := packages[variant]
			if signatures == nil {
				signatures = map[string]goPackageErrorResult{}
				packages[variant] = signatures
			}
			addGoPackageErrorResults(signatures, source.metrics)
		}
	}
	return packages
}

func addGoPackageErrorResults(signatures map[string]goPackageErrorResult, metrics sourceMetrics) {
	for name := range metrics.goNames {
		values, available := metrics.goErrorResults[name]
		_, ambiguous := signatures[name]
		signatures[name] = goPackageErrorResult{values, available && !ambiguous && !metrics.goConstrained}
	}
}

func resolveGoPackageDiscards(ctx context.Context, sources []analyzedSource, modules map[string]string) {
	packages := indexGoPackageErrorResults(ctx, sources)
	for i := range sources {
		if ctx.Err() != nil {
			return
		}
		source := &sources[i]
		resolveGoSourceDiscards(&source.metrics, packages[goSourceVariant(*source)], modules)
	}
}

func resolveGoSourceDiscards(
	metrics *sourceMetrics, signatures map[string]goPackageErrorResult, modules map[string]string,
) {
	metrics.semanticIssues, metrics.semanticReasons = resolveGoDiscards(
		metrics.semanticIssues, metrics.semanticReasons, signatures, modules,
	)
	metrics.functions = slices.Clone(metrics.functions)
	for i := range metrics.functions {
		function := &metrics.functions[i]
		function.semanticIssues, function.ruleReasons = resolveGoDiscards(
			function.semanticIssues, function.ruleReasons, signatures, modules,
		)
	}
}

func resolveGoDiscards(
	issues []semanticIssue, reasons map[RuleID]string,
	signatures map[string]goPackageErrorResult, modules map[string]string,
) ([]semanticIssue, map[RuleID]string) {
	if !slices.ContainsFunc(issues, func(issue semanticIssue) bool {
		return issue.discard != nil && issue.discard.pending
	}) {
		return issues, reasons
	}
	updated := make([]semanticIssue, 0, len(issues))
	reason := ""
	for _, issue := range issues {
		resolved, keep, limitation := resolveGoDiscard(issue, signatures, modules)
		if keep {
			updated = append(updated, resolved)
		}
		reason = preferredLimitation(reason, limitation)
	}
	if reason == "" {
		return updated, reasons
	}
	reasons = maps.Clone(reasons)
	if reasons == nil {
		reasons = map[RuleID]string{}
	}
	reasons[IgnoredError] = preferredLimitation(reasons[IgnoredError], reason)
	return updated, reasons
}

func resolveGoDiscard(
	issue semanticIssue, signatures map[string]goPackageErrorResult, modules map[string]string,
) (semanticIssue, bool, string) {
	data := issue.discard
	if data == nil || !data.pending {
		return issue, true, ""
	}
	var signature goPackageErrorResult
	declared := false
	if !data.packageChecked {
		signature, declared = signatures[data.function]
	}
	if signature.proven && signature.signature.matches(data) {
		return resolveProvenPackageDiscard(issue, signature.signature.results)
	}
	if data.width == 0 && data.typeArguments == 0 && data.function != "" && !declared {
		return issue, true, ""
	}
	if goExternalOrigins(data.importPaths, modules) {
		return issue, true, externalGoErrorType
	}
	return issue, true, discardUnverified
}

func resolveProvenPackageDiscard(issue semanticIssue, results []goErrorResult) (semanticIssue, bool, string) {
	data := issue.discard
	resolved := goDiscard{call: data.call, width: data.width}
	reason := ""
	for slot, result := range results {
		if data.width != 0 && !slices.Contains(data.slots, slot) {
			continue
		}
		switch result {
		case goErrorResultProven:
			resolved.slots = append(resolved.slots, slot)
		case goErrorResultUnknown:
			reason = discardUnverified
		}
	}
	if len(resolved.slots) == 0 {
		return issue, reason != "", reason
	}
	issue.key, issue.discard = resolved.key(), &resolved
	return issue, true, reason
}
