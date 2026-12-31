package staticanalysis

import "slices"

// StringDuplicateGroup collects the available Head locations for one repeated value.
type StringDuplicateGroup struct {
	Language    Language
	Severity    Severity
	Occurrences int
	Locations   []RelatedLocation
}

// HasStringDuplicateGroup identifies a finding with enough information for measurement grouping.
func (finding Finding) HasStringDuplicateGroup() bool {
	return finding.RuleID == DuplicateStringLiterals && finding.Head != nil &&
		(finding.StringDuplicateAnchor != nil || len(finding.Related) != 0)
}

func (finding Finding) stringDuplicateGroupAnchor() RelatedLocation {
	if finding.StringDuplicateAnchor != nil {
		return *finding.StringDuplicateAnchor
	}
	return finding.Related[0]
}

func (finding *Finding) retainStringDuplicateAnchor(anchor RelatedLocation) {
	finding.StringDuplicateAnchor = nil
	if len(finding.Related) == 0 || finding.Related[0] != anchor {
		finding.StringDuplicateAnchor = &anchor
	}
}

// StringDuplicateGroups uses the common companion location to group repeated values.
func (r Result) StringDuplicateGroups() []StringDuplicateGroup {
	return r.stringDuplicateGroups(false)
}

// LegacyStringDuplicateGroups returns the measurements from reports without publication decisions.
func (r Result) LegacyStringDuplicateGroups() []StringDuplicateGroup {
	return r.stringDuplicateGroups(true)
}

func (r Result) stringDuplicateGroups(legacy bool) []StringDuplicateGroup {
	type groupKey struct {
		language Language
		anchor   RelatedLocation
	}
	index := map[groupKey]int{}
	var groups []StringDuplicateGroup
	for _, finding := range r.Findings {
		if !finding.HasStringDuplicateGroup() || legacy && finding.Publication != nil {
			continue
		}
		key := groupKey{finding.Language, finding.stringDuplicateGroupAnchor()}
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
