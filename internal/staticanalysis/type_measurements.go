package staticanalysis

import (
	"cmp"
	"context"
	"slices"
	"strings"
)

const unresolvedReference = "referenced_type_unresolved"

type typeMeasures struct {
	values map[RuleID]int
	limits map[RuleID]string
}

type typeReferences struct {
	owner                    typeIdentity
	index                    *typeSourceIndex
	dependencies, references map[typeIdentity]bool
	reasons                  map[RuleID]string
}

func (index typeSourceIndex) measurements(ctx context.Context, identity typeIdentity,
	group *indexedType) typeMeasures {
	values, reasons := map[RuleID]int{}, map[RuleID]string{}
	methods := map[string]bool{}
	refs := typeReferences{
		owner: identity, index: &index, reasons: reasons,
		dependencies: map[typeIdentity]bool{}, references: map[typeIdentity]bool{},
	}
	if reason := group.declarationLimit(identity); reason != "" {
		for _, id := range typeRuleIDs() {
			reasons[id] = reason
		}
		return typeMeasures{values, reasons}
	}
	for _, location := range group.parts {
		if ctx.Err() != nil {
			break
		}
		for id, reason := range location.reasons {
			reasons[id] = preferredLimitation(reasons[id], reason)
		}
		values[MaxFieldsPerType] += location.fields
		for _, name := range location.methods {
			methods[name] = true
		}
		refs.collect(ctx, location)
	}
	values[MaxMethodsPerType] = len(methods)
	values[MaxDependenciesPerType], values[MaxReferencedTypes] = len(refs.dependencies), len(refs.references)
	refs.applyContextLimits(group)
	return typeMeasures{values, reasons}
}

func (group *indexedType) declarationLimit(identity typeIdentity) string {
	if strings.HasPrefix(identity.scope, "\x00") {
		return "type_project_ambiguous"
	}
	if group.declarations == 0 || group.declarations > 1 && !group.allPartial {
		return "type_declaration_unavailable"
	}
	return ""
}

func (refs typeReferences) applyContextLimits(group *indexedType) {
	index, identity, reasons := refs.index, refs.owner, refs.reasons
	if (index.language == Go || index.language == Rust || group.allPartial) &&
		index.couldHaveMoreParts(identity, group.parts[0]) {
		for _, id := range typeRuleIDs() {
			reasons[id] = "type_context_incomplete"
		}
	}
	if index.language == Rust && index.rustLimits[identity.scope] {
		for _, id := range []RuleID{MaxMethodsPerType, MaxDependenciesPerType, MaxReferencedTypes} {
			reasons[id] = "rust_module_resolution_limited"
		}
	}
}

func (refs typeReferences) collect(ctx context.Context, location typeLocation) {
	source := refs.index.files[location.file]
	for _, pending := range location.goAllocationTypes {
		if ctx.Err() != nil {
			return
		}
		if refs.index.goShadowed[typeIdentity{refs.owner.scope, pending.builtin}] {
			continue
		}
		target, known := refs.index.resolve(source, refs.owner.name, pending.name, 0)
		if known {
			refs.add(refs.references, target)
			continue
		}
		if strings.Contains(pending.name, ".") || goImportedTypePath(pending.name) != "" {
			refs.unresolved(MaxReferencedTypes, source, pending.name)
		}
	}
	refs.collectNames(ctx, source, MaxDependenciesPerType, location.dependencies, refs.dependencies)
	refs.collectNames(ctx, source, MaxReferencedTypes, location.references, refs.references)
}

func (refs typeReferences) collectNames(ctx context.Context, source analyzedSource,
	id RuleID, names []string, seen map[typeIdentity]bool) {
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		target, known := refs.index.resolve(source, refs.owner.name, name, 0)
		if !known {
			refs.unresolved(id, source, name)
			continue
		}
		refs.add(seen, target)
	}
}

func (refs typeReferences) add(seen map[typeIdentity]bool, target typeIdentity) {
	if target.name != "" && target != refs.owner {
		seen[target] = true
	}
}

func (refs typeReferences) unresolved(id RuleID, source analyzedSource, name string) {
	reason := unresolvedReference
	if refs.index.language == Go {
		reason = refs.index.unresolvedGoReference(source, name)
	}
	refs.reasons[id] = preferredLimitation(refs.reasons[id], reason)
}

func (index typeSourceIndex) compare(ctx context.Context, base typeSourceIndex, policy Policy, results map[string]structuralFileResult) {
	keys := make([]typeIdentity, 0, len(index.types))
	for identity := range index.types {
		keys = append(keys, identity)
	}
	slices.SortFunc(keys, func(a, b typeIdentity) int { return cmp.Or(cmp.Compare(a.scope, b.scope), cmp.Compare(a.name, b.name)) })
	for _, identity := range keys {
		if ctx.Err() != nil {
			return
		}
		index.compareType(ctx, base, policy, results, identity)
	}
}

func (group *indexedType) anchor(index typeSourceIndex) *typeLocation {
	var anchor *typeLocation
	for i := range group.parts {
		location := &group.parts[i]
		if location.report && (anchor == nil || location.anchorPriority(index) > anchor.anchorPriority(index)) {
			anchor = location
		}
	}
	return anchor
}

func (index typeSourceIndex) previousMeasurements(ctx context.Context, base typeSourceIndex,
	identity typeIdentity, anchor typeLocation) typeMeasures {
	if predecessor := index.files[anchor.file].predecessor; predecessor != "" && identity.scope == anchor.file {
		identity.scope = predecessor
	}
	if previous := base.types[identity]; previous != nil {
		return base.measurements(ctx, identity, previous)
	}
	if !base.couldHaveMoreParts(identity, anchor) {
		return typeMeasures{}
	}
	reasons := map[RuleID]string{}
	for _, id := range typeRuleIDs() {
		reasons[id] = "type_base_context_incomplete"
	}
	return typeMeasures{limits: reasons}
}

func (index typeSourceIndex) compareType(ctx context.Context, base typeSourceIndex, policy Policy,
	results map[string]structuralFileResult, identity typeIdentity) {
	group := index.types[identity]
	anchor := group.anchor(index)
	if anchor == nil {
		return
	}
	current := index.measurements(ctx, identity, group)
	old := index.previousMeasurements(ctx, base, identity, *anchor)
	for _, id := range typeRuleIDs() {
		setting := policy.Rule(index.language, id)
		if !setting.Enabled {
			continue
		}
		reason := preferredLimitation(current.limits[id], old.limits[id])
		if reason != "" {
			limitTypeParts(results, group, id, reason)
			// External Head references give a lower bound. Growth still needs a known Base.
			if !evidenceLimited(reason) || old.limits[id] != "" {
				continue
			}
		}
		finding, ok := structuralMetricFinding(id, setting, anchor.position, old.previous(id), current.values[id])
		if !ok || anchor.position == (Range{}) {
			continue
		}
		finding.DeclaringType = identity.name
		result := results[anchor.file]
		result.addTypeFinding(finding, group, anchor)
		results[anchor.file] = result
	}
}

func (old typeMeasures) previous(id RuleID) *int {
	if old.values == nil {
		return nil
	}
	value := old.values[id]
	return &value
}

func (result *structuralFileResult) addTypeFinding(finding Finding, group *indexedType, anchor *typeLocation) {
	if len(result.findings) >= maxAnalyzerFindingsPerFile {
		for _, limited := range typeRuleIDs() {
			result.limitRule(limited, "type_finding_limit")
		}
		return
	}
	for _, other := range group.parts {
		if other.typePart != anchor.typePart && other.position != (Range{}) && len(finding.Related) < 32 {
			finding.Related = append(finding.Related, RelatedLocation{Path: other.file, Range: other.position})
		}
	}
	slices.SortFunc(finding.Related, compareRelatedLocations)
	result.findings = append(result.findings, finding)
}

func (location typeLocation) anchorPriority(index typeSourceIndex) int {
	priority := 0
	if !location.extension {
		priority++
	}
	end := location.position.EndLine
	if location.position.EndColumn == 1 {
		end--
	}
	for _, hunk := range index.files[location.file].hunks {
		line := hunkTextOffset(hunk.NewStart, hunk.NewCount) + 1
		if line > end || line+hunk.NewCount <= location.position.StartLine {
			continue
		}
		if hunkAddsTypeLine(hunk.Lines, line, location.position.StartLine, end) {
			return priority + 2
		}
	}
	return priority
}

func hunkAddsTypeLine(rows []string, line, start, end int) bool {
	for _, row := range rows {
		if line > end {
			return false
		}
		if row == "" || row[0] == '-' || row[0] == '\\' {
			continue
		}
		if row[0] == '+' && line >= start {
			return true
		}
		line++
	}
	return false
}

func limitTypeParts(results map[string]structuralFileResult, group *indexedType, id RuleID, reason string) {
	for _, location := range group.parts {
		if location.report {
			result := results[location.file]
			result.limitRule(id, reason)
			results[location.file] = result
		}
	}
}
