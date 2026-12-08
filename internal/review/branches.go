package review

import (
	"context"
	"fmt"
	"strings"
)

// Branch pins a named Git reference to the commit shown to the user.
type Branch struct {
	Name, Ref, SHA string
	Current        bool
}

// ListReviewBranches returns local and known remote branches pinned to their commits.
func ListReviewBranches(ctx context.Context, dir string) (string, []Branch, error) {
	rootBytes, err := gitRead(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", nil, fmt.Errorf("%s: not a Git working tree: %w", dir, err)
	}
	root := strings.TrimSuffix(string(rootBytes), "\n")
	refs, err := gitRead(ctx, root, "for-each-ref", "--format=%(refname)%00%(objectname)%00%(symref)", "refs/heads/", "refs/remotes/")
	if err != nil {
		return "", nil, err
	}
	currentBytes, _ := gitRead(ctx, root, "symbolic-ref", "-q", "HEAD")
	current := strings.TrimSpace(string(currentBytes))
	branches := []Branch{}
	if current == "" {
		sha, e := gitRead(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
		if e == nil {
			branches = append(branches, Branch{Name: "HEAD (detached)", Ref: "HEAD", SHA: strings.TrimSpace(string(sha)), Current: true})
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(string(refs)), "\n") {
		parts := strings.Split(line, "\x00")
		if len(parts) != 3 || parts[2] != "" {
			continue
		}
		name := strings.TrimPrefix(parts[0], "refs/heads/")
		if strings.HasPrefix(parts[0], "refs/remotes/") {
			name = strings.TrimPrefix(parts[0], "refs/remotes/") + " (remote)"
		}
		branches = append(branches, Branch{Name: name, Ref: parts[0], SHA: parts[1], Current: parts[0] == current})
	}
	return root, branches, nil
}
