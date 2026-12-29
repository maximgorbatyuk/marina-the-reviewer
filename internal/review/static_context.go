package review

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxStaticContextBytes   = 8 << 20
	maxStaticContextSource  = 4 << 20
	maxStaticContextEntries = 4096
	maxStaticTreeBytes      = 16 << 20
	maxStaticTreeEntries    = 65536
	staticContextBudget     = "static_context_budget"
	staticContextSourceSize = "static_context_source_limit"
	staticContextMissing    = "static_context_unavailable"
	staticContextSymlink    = "static_context_symlink"
	staticContextSubmodule  = "static_context_submodule"
	staticContextBinary     = "static_context_binary"
	staticContextLFS        = "static_context_lfs"
	staticLFSPointer        = "version https://git-lfs.github.com/spec/v1\n"
)

// StaticContext supplements the pinned snapshot with static-only evidence.
type StaticContext struct {
	Sources        []SourceSnapshot      `json:"sources"`
	Missing        []StaticContextGap    `json:"missing"`
	ProjectMarkers []StaticProjectMarker `json:"projectMarkers,omitempty"`
	ManifestSha256 string                `json:"manifestSha256"`
}

// StaticContextRecord retains source identities and limitations for saved review stages.
type StaticContextRecord struct {
	Sources        []StaticContextSource `json:"sources"`
	Missing        []StaticContextGap    `json:"missing"`
	ProjectMarkers []StaticProjectMarker `json:"projectMarkers,omitempty"`
	ManifestSha256 string                `json:"manifestSha256"`
}

// StaticContextSource identifies a supplemental object without storing its contents.
type StaticContextSource struct {
	Path      string   `json:"path"`
	Revision  Revision `json:"revision"`
	CommitSha string   `json:"commitSha"`
	Sha256    string   `json:"sha256"`
}

// StaticContextGap explains why additional evidence is unavailable on one revision.
type StaticContextGap struct {
	Revision Revision `json:"revision"`
	Path     string   `json:"path,omitempty"`
	Reason   string   `json:"reason"`
}

// StaticProjectMarker identifies a repository project boundary without loading its contents.
type StaticProjectMarker struct {
	Revision Revision `json:"revision"`
	Path     string   `json:"path"`
}

type staticTreeEntry struct {
	object, mode string
	size         int
}

type staticTree struct {
	entries map[string]staticTreeEntry
	markers []string
	reason  string
}

type staticContextMember struct {
	path, object string
	revision     Revision
}

// PrepareStaticContext reads bounded unchanged objects separately from the AI snapshot.
func PrepareStaticContext(ctx context.Context, snapshot Snapshot, suffixes []string, omitPath func(string) bool) (StaticContext, error) {
	if err := ctx.Err(); err != nil {
		return StaticContext{}, err
	}
	if !pinnedStaticContextSnapshot(snapshot) {
		return StaticContext{}, errors.New("static context requires a pinned snapshot")
	}
	result := StaticContext{Sources: []SourceSnapshot{}, Missing: []StaticContextGap{}}
	var trees [2]staticTree
	if len(suffixes) != 0 {
		for rev, sha := range [2]string{snapshot.BaseSha, snapshot.HeadSha} {
			trees[rev] = readStaticTree(ctx, snapshot.Repository, sha, suffixes, omitPath)
			if err := ctx.Err(); err != nil {
				return StaticContext{}, err
			}
			if reason := trees[rev].reason; reason != "" {
				result.Missing = append(result.Missing, StaticContextGap{Revision: Revision(rev), Reason: reason})
			}
			for _, marker := range trees[rev].markers {
				result.ProjectMarkers = append(result.ProjectMarkers, StaticProjectMarker{Revision: Revision(rev), Path: marker})
			}
		}
	}
	if err := result.collect(ctx, snapshot, trees); err != nil {
		return StaticContext{}, err
	}
	slices.SortFunc(result.Sources, func(a, b SourceSnapshot) int {
		return compareStaticPath(a.Revision, a.Path, b.Revision, b.Path)
	})
	slices.SortFunc(result.Missing, compareStaticContextGap)
	result.Missing = slices.Compact(result.Missing)
	manifest, err := result.Record().manifest(ctx, snapshot)
	if err != nil {
		return StaticContext{}, err
	}
	result.ManifestSha256 = manifest
	return result, ctx.Err()
}

func (result *StaticContext) collect(ctx context.Context, snapshot Snapshot, trees [2]staticTree) error {
	occupied := staticContextOccupied(snapshot)
	names := map[string]bool{}
	for _, tree := range trees {
		for p := range tree.entries {
			names[p] = true
		}
	}
	var members []staticContextMember
	sizes := map[string]int{}
	used := 0
	paths := slices.Collect(maps.Keys(names))
	directories := staticChangedDirectories(snapshot)
	slices.SortFunc(paths, func(a, b string) int {
		// Neighboring declarations take priority when a large repository exhausts the source budget.
		if nearA, nearB := directories[path.Dir(a)], directories[path.Dir(b)]; nearA != nearB {
			if nearA {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	for _, p := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		base, baseExists := trees[Base].entries[p]
		head, headExists := trees[Head].entries[p]
		uncovered := [2]bool{baseExists && !occupied[Base][p], headExists && !occupied[Head][p]}
		count := 0
		for _, wanted := range uncovered {
			if wanted {
				count++
			}
		}
		if count == 0 {
			continue
		}
		var reason string
		switch {
		case !baseExists || !headExists || base != head:
			reason = staticContextMissing
		case base.mode == "120000":
			reason = staticContextSymlink
		case base.mode == "160000":
			reason = staticContextSubmodule
		case base.size < 0 || base.mode != "100644" && base.mode != "100755":
			reason = staticContextMissing
		case base.size > maxStaticContextSource:
			reason = staticContextSourceSize
		case used+count*base.size > maxStaticContextBytes || len(members)+count > maxStaticContextEntries:
			reason = staticContextBudget
		}
		for rev, wanted := range uncovered {
			if !wanted {
				continue
			}
			if reason != "" {
				result.addGap(Revision(rev), p, reason)
				continue
			}
			members = append(members, staticContextMember{p, base.object, Revision(rev)})
		}
		if reason == "" {
			used += count * base.size
			sizes[base.object] = base.size
		}
	}
	if len(members) == 0 {
		return nil
	}
	blobs := readStaticBlobs(ctx, snapshot.Repository, sizes)
	for _, member := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
		blob, ok := blobs[member.object]
		if !ok || blob.reason != "" {
			reason := blob.reason
			if !ok {
				reason = staticContextMissing
			}
			result.addGap(member.revision, member.path, reason)
			continue
		}
		commit := snapshot.BaseSha
		if member.revision == Head {
			commit = snapshot.HeadSha
		}
		result.Sources = append(result.Sources, SourceSnapshot{Path: member.path, Revision: member.revision, CommitSha: commit,
			Sha256: blob.hash, Content: blob.content})
	}
	return ctx.Err()
}

func staticChangedDirectories(snapshot Snapshot) map[string]bool {
	directories := map[string]bool{}
	for _, file := range snapshot.Files {
		if file.Operation != "context" {
			directories[path.Dir(file.OldPath)] = true
			directories[path.Dir(file.NewPath)] = true
		}
	}
	return directories
}

func (result *StaticContext) addGap(revision Revision, p, reason string) {
	if len(result.Missing) >= maxStaticContextEntries {
		p, reason = "", staticContextBudget
		if len(result.Missing) >= maxStaticContextEntries+2 || slices.Contains(result.Missing[maxStaticContextEntries:], StaticContextGap{revision, p, reason}) {
			return
		}
	}
	result.Missing = append(result.Missing, StaticContextGap{revision, p, reason})
}

func staticContextOccupied(snapshot Snapshot) [2]map[string]bool {
	occupied := [2]map[string]bool{make(map[string]bool, len(snapshot.Files)), make(map[string]bool, len(snapshot.Files))}
	for _, file := range snapshot.Files {
		if file.Base != nil || file.Operation != "A" && file.Operation != "context" {
			occupied[Base][file.OldPath] = true
		}
		if file.Head != nil || file.Operation != "D" && file.Operation != "context" {
			occupied[Head][file.NewPath] = true
		}
	}
	return occupied
}

func readStaticTree(ctx context.Context, repo, commit string, suffixes []string, omitPath func(string) bool) staticTree {
	data, limited, err := staticGitOutput(ctx, repo, "", maxStaticTreeBytes, "ls-tree", "-rlz", "--full-tree", commit)
	tree := staticTree{entries: map[string]staticTreeEntry{}}
	if err != nil {
		tree.reason = staticContextMissing
		return tree
	}
	if limited {
		tree.reason = staticContextBudget
		data = data[:bytes.LastIndexByte(data, 0)+1]
	}
	normalized := make([]string, len(suffixes))
	for i, suffix := range suffixes {
		normalized[i] = strings.ToLower(suffix)
	}
	entries := 0
	for entry := range bytes.SplitSeq(data, []byte{0}) {
		if ctx.Err() != nil || len(entry) == 0 {
			break
		}
		if entries == maxStaticTreeEntries {
			tree.reason = staticContextBudget
			break
		}
		entries++
		meta, rawPath, found := bytes.Cut(entry, []byte{'\t'})
		if !found {
			tree.reason = staticContextMissing
			continue
		}
		p := string(rawPath)
		if omitPath != nil && omitPath(p) {
			continue
		}
		marker := staticProjectMarker(p)
		lower := strings.ToLower(p)
		source := !marker && slices.ContainsFunc(normalized, func(suffix string) bool { return suffix != "" && strings.HasSuffix(lower, suffix) })
		if !marker && !source {
			continue
		}
		fields := strings.Fields(string(meta))
		if len(fields) != 4 || !validStaticContextPath(p) || !staticObjectID(fields[2]) {
			tree.reason = staticContextMissing
			continue
		}
		if marker {
			switch {
			case fields[0] != "100644" && fields[0] != "100755":
				tree.reason = staticContextMissing
			case len(tree.markers) >= maxStaticContextEntries:
				tree.reason = staticContextBudget
			default:
				tree.markers = append(tree.markers, p)
			}
		}
		if source {
			size, err := strconv.Atoi(fields[3])
			if err != nil || fields[1] != "blob" {
				size = -1
			}
			tree.entries[p] = staticTreeEntry{fields[2], fields[0], size}
		}
	}
	slices.Sort(tree.markers)
	return tree
}

type staticBlob struct {
	content, hash, reason string
}

func readStaticBlobs(ctx context.Context, repo string, objects map[string]int) map[string]staticBlob {
	ids := slices.Sorted(maps.Keys(objects))
	input := strings.Join(ids, "\n") + "\n"
	data, limited, err := staticGitOutput(ctx, repo, input, maxStaticContextBytes+len(ids)*128, "cat-file", "--batch")
	if err != nil || limited {
		return nil
	}
	blobs := make(map[string]staticBlob, len(ids))
	for _, object := range ids {
		if ctx.Err() != nil {
			return nil
		}
		header, tail, found := bytes.Cut(data, []byte{'\n'})
		if !found {
			return blobs
		}
		fields := strings.Fields(string(header))
		if len(fields) == 2 && fields[0] == object && fields[1] == "missing" {
			data = tail
			continue
		}
		size := objects[object]
		if len(fields) != 3 || fields[0] != object || fields[1] != "blob" || fields[2] != strconv.Itoa(size) || len(tail) <= size || tail[size] != '\n' {
			return blobs
		}
		body := tail[:size]
		switch {
		case !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0:
			blobs[object] = staticBlob{reason: staticContextBinary}
		case bytes.HasPrefix(body, []byte(staticLFSPointer)):
			blobs[object] = staticBlob{reason: staticContextLFS}
		default:
			content := string(body)
			blobs[object] = staticBlob{content: content, hash: Hash(content)}
		}
		data = tail[size+1:]
	}
	return blobs
}

func staticGitOutput(ctx context.Context, repo, input string, limit int, args ...string) ([]byte, bool, error) {
	commandCtx, stop := context.WithCancel(ctx)
	defer stop()
	command := gitReadCommand(commandCtx, repo, args...)
	if input != "" {
		command.Stdin = strings.NewReader(input)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := command.Start(); err != nil {
		_ = stdout.Close()
		return nil, false, err
	}
	data, readErr := io.ReadAll(io.LimitReader(stdout, int64(limit)+1))
	if len(data) > limit || readErr != nil {
		stop()
	}
	waitErr := command.Wait()
	if len(data) > limit {
		return data[:limit], true, nil
	}
	if readErr != nil {
		return nil, false, readErr
	}
	return data, false, waitErr
}

func staticObjectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func pinnedStaticContextSnapshot(snapshot Snapshot) bool {
	return staticObjectID(snapshot.BaseSha) && staticObjectID(snapshot.StartSha) && staticObjectID(snapshot.HeadSha) &&
		len(snapshot.ManifestSha256) == 64 && staticObjectID(snapshot.ManifestSha256)
}

func validStaticContextPath(p string) bool {
	return p != "" && p != "." && p != ".." && !path.IsAbs(p) && path.Clean(p) == p &&
		!strings.HasPrefix(p, "../") && !strings.ContainsRune(p, 0) && utf8.ValidString(p)
}

func staticProjectMarker(p string) bool {
	name := strings.ToLower(path.Base(p))
	switch name {
	case "cargo.toml", "pom.xml", "build.gradle", "build.gradle.kts", "go.mod":
		return true
	}
	return strings.HasSuffix(name, ".csproj")
}

func compareStaticPath(a Revision, pathA string, b Revision, pathB string) int {
	return cmp.Or(cmp.Compare(a, b), cmp.Compare(pathA, pathB))
}

func compareStaticContextGap(a, b StaticContextGap) int {
	return cmp.Or(compareStaticPath(a.Revision, a.Path, b.Revision, b.Path), cmp.Compare(a.Reason, b.Reason))
}

// Record preserves the selected object identities in an independently verifiable form.
func (result StaticContext) Record() StaticContextRecord {
	sources := make([]StaticContextSource, len(result.Sources))
	for i, source := range result.Sources {
		sources[i] = StaticContextSource{Path: source.Path, Revision: source.Revision, CommitSha: source.CommitSha, Sha256: source.Sha256}
	}
	return StaticContextRecord{Sources: sources, Missing: slices.Clone(result.Missing),
		ProjectMarkers: slices.Clone(result.ProjectMarkers), ManifestSha256: result.ManifestSha256}
}

func (record StaticContextRecord) manifest(ctx context.Context, snapshot Snapshot) (string, error) {
	encoded, err := contextJSON(ctx, struct {
		Snapshot, Base, Start, Head string
		Sources                     []StaticContextSource
		Missing                     []StaticContextGap
		Projects                    []StaticProjectMarker
	}{snapshot.ManifestSha256, snapshot.BaseSha, snapshot.StartSha, snapshot.HeadSha, record.Sources, record.Missing, record.ProjectMarkers})
	if err != nil {
		return "", err
	}
	return contextHash(ctx, encoded)
}

// Validate checks bounds and provenance before supplemental sources can influence analysis.
func (result StaticContext) Validate(ctx context.Context, snapshot Snapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validStaticContextCounts(len(result.Sources), len(result.Missing), len(result.ProjectMarkers)) {
		return errors.New("static context exceeds source limits")
	}
	if err := result.Record().Validate(ctx, snapshot); err != nil {
		return err
	}
	used := 0
	for _, source := range result.Sources {
		if err := ctx.Err(); err != nil {
			return err
		}
		used += len(source.Content)
		if used > maxStaticContextBytes || len(source.Content) > maxStaticContextSource {
			return errors.New("static context exceeds source limits")
		}
		hash, err := contextHash(ctx, source.Content)
		if err != nil {
			return err
		}
		if source.Sha256 != hash || !utf8.ValidString(source.Content) || strings.ContainsRune(source.Content, 0) || strings.HasPrefix(source.Content, staticLFSPointer) {
			return errors.New("static context source content does not match its identity")
		}
	}
	return ctx.Err()
}

func validStaticContextCounts(sources, gaps, markers int) bool {
	return sources <= maxStaticContextEntries && gaps <= maxStaticContextEntries+2 && markers <= 2*maxStaticContextEntries
}

// Validate binds a saved context record to the original pinned snapshot identity.
func (record StaticContextRecord) Validate(ctx context.Context, snapshot Snapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !pinnedStaticContextSnapshot(snapshot) {
		return errors.New("static context requires a pinned snapshot")
	}
	if !validStaticContextCounts(len(record.Sources), len(record.Missing), len(record.ProjectMarkers)) {
		return errors.New("static context exceeds source limits")
	}
	occupied := staticContextOccupied(snapshot)
	for i, source := range record.Sources {
		if err := ctx.Err(); err != nil {
			return err
		}
		if source.Revision != Base && source.Revision != Head || !validStaticContextPath(source.Path) || occupied[source.Revision][source.Path] {
			return errors.New("static context contains an invalid source location")
		}
		if i > 0 && compareStaticPath(record.Sources[i-1].Revision, record.Sources[i-1].Path, source.Revision, source.Path) >= 0 {
			return errors.New("static context contains unordered or duplicate sources")
		}
		commit := snapshot.BaseSha
		if source.Revision == Head {
			commit = snapshot.HeadSha
		}
		if source.CommitSha != commit || len(source.Sha256) != 64 || !staticObjectID(source.Sha256) {
			return errors.New("static context source identity does not match its revision")
		}
		occupied[source.Revision][source.Path] = true
	}
	for i, gap := range record.Missing {
		if gap.Revision != Base && gap.Revision != Head || gap.Path != "" && (!validStaticContextPath(gap.Path) || occupied[gap.Revision][gap.Path]) ||
			i > 0 && compareStaticContextGap(record.Missing[i-1], gap) >= 0 {
			return errors.New("static context contains an invalid gap")
		}
		switch gap.Reason {
		case staticContextBudget, staticContextMissing:
		case staticContextSourceSize, staticContextSymlink, staticContextSubmodule, staticContextBinary, staticContextLFS:
			if gap.Path == "" {
				return errors.New("static context gap requires a source location")
			}
		default:
			return errors.New("static context contains an invalid gap reason")
		}
	}
	for i, marker := range record.ProjectMarkers {
		if marker.Revision != Base && marker.Revision != Head || !validStaticContextPath(marker.Path) || !staticProjectMarker(marker.Path) ||
			i > 0 && compareStaticPath(record.ProjectMarkers[i-1].Revision, record.ProjectMarkers[i-1].Path, marker.Revision, marker.Path) >= 0 {
			return errors.New("static context contains an invalid project marker")
		}
	}
	manifest, err := record.manifest(ctx, snapshot)
	if err != nil {
		return err
	}
	if record.ManifestSha256 == "" || record.ManifestSha256 != manifest {
		return errors.New("static context manifest does not match its pinned source")
	}
	return ctx.Err()
}
