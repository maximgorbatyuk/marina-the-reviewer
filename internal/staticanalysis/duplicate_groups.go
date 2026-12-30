package staticanalysis

import "slices"

// StringDuplicateGroup collects the available Head locations for one repeated value.
type StringDuplicateGroup struct {
	Language    Language
	Severity    Severity
	Occurrences int
	Locations   []RelatedLocation
}

// HasStringDuplicateGroup identifies a finding with enough information for grouping.
func (finding Finding) HasStringDuplicateGroup() bool {
	return finding.RuleID == DuplicateStringLiterals && finding.Head != nil && len(finding.Related) != 0
}

// StringDuplicateGroups uses the common companion location to group repeated values.
func (r Result) StringDuplicateGroups() []StringDuplicateGroup {
	type groupKey struct {
		language Language
		anchor   RelatedLocation
	}
	index := map[groupKey]int{}
	var groups []StringDuplicateGroup
	for _, finding := range r.Findings {
		if !finding.HasStringDuplicateGroup() {
			continue
		}
		key := groupKey{finding.Language, finding.Related[0]}
		i, found := index[key]
		if !found {
			i = len(groups)
			index[key] = i
			groups = append(groups, StringDuplicateGroup{finding.Language, finding.Severity, *finding.Head, []RelatedLocation{key.anchor}})
		}
		groups[i].Locations = append(groups[i].Locations, RelatedLocation{Path: finding.Path, Range: finding.Range})
	}
	for i := range groups {
		slices.SortFunc(groups[i].Locations, compareRelatedLocations)
		groups[i].Locations = slices.Compact(groups[i].Locations)
	}
	return groups
}
