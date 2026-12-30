package reviewoutput

// Finding is the shared wire shape for findings from every review source.
type Finding struct {
	Source      string       `json:"source"`
	ID          *string      `json:"id"`
	RuleID      *string      `json:"ruleId"`
	Language    *string      `json:"language"`
	Severity    *string      `json:"severity"`
	Confidence  *float64     `json:"confidence"`
	Title       *string      `json:"title"`
	Message     *string      `json:"message"`
	Fingerprint *string      `json:"fingerprint"`
	Location    *Location    `json:"location"`
	Symbol      *Symbol      `json:"symbol"`
	Measurement *Measurement `json:"measurement"`
	Review      *Review      `json:"review"`
	Evidence    []Evidence   `json:"evidence"`
	Security    *Security    `json:"security"`
}

// Location separates the primary before and after anchors from related locations.
type Location struct {
	Path    *string    `json:"path"`
	Base    *Position  `json:"base"`
	Head    *Position  `json:"head"`
	Related []Position `json:"related"`
}

// Position identifies the side of a pinned diff when the source provides it.
type Position struct {
	Revision *string `json:"revision"`
	Path     *string `json:"path"`
	Range    *Range  `json:"range"`
}

// Range uses one-based coordinates and an exclusive end.
type Range struct {
	StartLine   *int `json:"startLine"`
	StartColumn *int `json:"startColumn"`
	EndLine     *int `json:"endLine"`
	EndColumn   *int `json:"endColumn"`
}

// Symbol adds declaration context separately from the finding position.
type Symbol struct {
	Name          *string `json:"name"`
	DeclaringType *string `json:"declaringType"`
	Range         *Range  `json:"range"`
}

// Measurement preserves known zero values when comparing revisions.
type Measurement struct {
	Base      *int       `json:"base"`
	Head      *int       `json:"head"`
	Delta     *int       `json:"delta"`
	Threshold *Threshold `json:"threshold"`
}

// Threshold can describe either a minimum or a maximum.
type Threshold struct {
	Kind  *string `json:"kind"`
	Value *int    `json:"value"`
}

// Review carries the original work identity and inline placement decision.
type Review struct {
	RunID                   *string `json:"runId"`
	PassID                  *string `json:"passId"`
	ChunkID                 *string `json:"chunkId"`
	InlineSuppressionReason *string `json:"inlineSuppressionReason"`
	Purpose                 *int    `json:"purpose"`
	InlineEligible          *bool   `json:"inlineEligible"`
}

// Evidence keeps accepted quotes and their positions independently available.
type Evidence struct {
	BlockID  *string   `json:"blockId"`
	Quote    *string   `json:"quote"`
	Position *Position `json:"position"`
}

// Security is reserved for findings from future security checks.
type Security struct {
	Category         *string    `json:"category"`
	Change           *string    `json:"change"`
	OriginalSeverity *string    `json:"originalSeverity"`
	Detectors        []string   `json:"detectors"`
	CWEIDs           []string   `json:"cweIds"`
	Advisories       []Advisory `json:"advisories"`
	Component        *Component `json:"component"`
	Artifact         *Artifact  `json:"artifact"`
}

// Component describes the software to which an advisory applies.
type Component struct {
	Ecosystem  *string `json:"ecosystem"`
	Name       *string `json:"name"`
	PURL       *string `json:"purl"`
	Version    *string `json:"version"`
	Provenance *string `json:"provenance"`
}

// Artifact identifies what was inspected for the finding.
type Artifact struct {
	Kind                *string `json:"kind"`
	Digest              *string `json:"digest"`
	Platform            *string `json:"platform"`
	Distribution        *string `json:"distribution"`
	DistributionVersion *string `json:"distributionVersion"`
}

// Advisory links the finding to a published advisory snapshot.
type Advisory struct {
	ID            *string  `json:"id"`
	Publisher     *string  `json:"publisher"`
	SnapshotID    *string  `json:"snapshotId"`
	Status        *string  `json:"status"`
	Type          *string  `json:"type"`
	AffectedRange *string  `json:"affectedRange"`
	FixedVersion  *string  `json:"fixedVersion"`
	Aliases       []string `json:"aliases"`
	Related       []string `json:"related"`
	Upstream      []string `json:"upstream"`
	Links         []string `json:"links"`
	Ratings       []Rating `json:"ratings"`
	KEV           *KEV     `json:"kev"`
}

// Rating retains the publisher and scoring method for an advisory score.
type Rating struct {
	Source  *string  `json:"source"`
	Version *string  `json:"version"`
	Vector  *string  `json:"vector"`
	Score   *float64 `json:"score"`
}

// KEV captures the known-exploitation status at the recorded snapshot.
type KEV struct {
	Listed       *bool   `json:"listed"`
	ListedAt     *string `json:"listedAt"`
	SnapshotDate *string `json:"snapshotDate"`
}
