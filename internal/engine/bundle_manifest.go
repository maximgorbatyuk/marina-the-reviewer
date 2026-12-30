package engine

// Entry keys are persisted in bundle manifests and must survive diagnostic and command changes.
const (
	EntryArchive  = "archive"
	EntryPlan     = "plan"
	EntryResult   = "result"
	EntrySnapshot = "snapshot"
	EntryStatic   = "static"
	EntryDocument = "document"
)

// The CLI must use the same artifact names as the bundle reader and writer.
const (
	bundleKind         = "ReviewArtifactBundle"
	BundleManifestFile = "bundle.json"
	PlanFileName       = "plan.json"
	DocumentKind       = "ReviewDocument"
	SnapshotKind       = "ReviewSnapshot"
)

func validBundleManifest(manifest ArtifactBundle) bool {
	if manifest.SchemaVersion != ReviewArtifactBundleVersion || manifest.Kind != bundleKind ||
		manifest.Compatibility != Contract() {
		return false
	}
	return manifest.Entries != nil && !manifest.StartedAt.IsZero() &&
		manifest.DeadlineSeconds >= 1 && manifest.DeadlineSeconds <= 86400
}
