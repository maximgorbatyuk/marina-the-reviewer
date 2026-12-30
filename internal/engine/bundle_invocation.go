package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

// BundleInvocationFile is the canonical bundle metadata filename.
const BundleInvocationFile = "invocation.json"

// LegacyBundleAIInvocationFile is read only when migrating older combined bundles.
const LegacyBundleAIInvocationFile = "ai-invocation.json"

// StaticInvocationBytes describes the pinned local stage and its committed report.
func (b *BundleStore) StaticInvocationBytes() []byte {
	m := b.Manifest
	data, _ := json.Marshal(struct {
		Version          int                  `json:"version"`
		Mode             ReviewMode           `json:"mode"`
		RepositorySha256 string               `json:"repositorySha256"`
		BaseSha          string               `json:"baseSha"`
		StartSha         string               `json:"startSha"`
		HeadSha          string               `json:"headSha"`
		StaticDigest     string               `json:"staticDigest"`
		ResourcePolicy   BundleResourcePolicy `json:"resourcePolicy"`
	}{1, m.Mode, m.RepositorySHA256, m.BaseSha, m.StartSha, m.HeadSha, m.StaticDigest, m.ResourcePolicy})
	return data
}

func (b *BundleStore) legacyStaticInvocationHash() string {
	m := b.Manifest
	data, _ := json.Marshal(struct {
		Mode                                        ReviewMode
		Repository, Base, Start, Head, StaticDigest string
		Policy                                      BundleResourcePolicy
	}{m.Mode, m.RepositorySHA256, m.BaseSha, m.StartSha, m.HeadSha, m.StaticDigest, m.ResourcePolicy})
	return review.Hash("static-bundle-v1\n" + string(data))
}

// InvocationBytesContext verifies the invocation for offline use, including pre-0.4.1 bundles.
func (b *BundleStore) InvocationBytesContext(ctx context.Context) ([]byte, error) {
	m := b.Manifest
	legacyStatic := m.Mode != "" && m.InvocationSha256 == b.legacyStaticInvocationHash()
	expected := m.InvocationSha256
	if legacyStatic {
		if m.AIInvocationSHA256 == "" {
			expected = review.Hash(string(b.StaticInvocationBytes()))
		} else {
			expected = m.AIInvocationSHA256
		}
	}
	data, err := b.readInvocation(ctx, BundleInvocationFile)
	if errors.Is(err, os.ErrNotExist) && legacyStatic {
		if m.AIInvocationSHA256 == "" {
			return b.StaticInvocationBytes(), nil
		}
		data, err = b.readInvocation(ctx, LegacyBundleAIInvocationFile)
	}
	// Older public exports omitted the AI fingerprint, which cannot be recovered offline.
	if errors.Is(err, os.ErrNotExist) && m.Exporter != nil && (legacyStatic || m.Mode == "") {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if review.Hash(string(data)) != expected {
		return nil, errors.New("saved invocation input does not match its bundle")
	}
	return data, nil
}

func (b *BundleStore) readInvocation(ctx context.Context, name string) ([]byte, error) {
	return runstore.ReadPrivateContext(ctx, filepath.Join(b.Directory, name), runstore.MaximumDocumentBytes)
}
