package antigravity

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/kasorse/orch/internal/projectctx"
)

// maxDenyRules bounds the expanded read deny list (SPEC §1.6): above it the call fails rather
// than drop a rule.
const maxDenyRules = 2000

var errTooManyDenyRules = errors.New("too many read deny rules")

// expandDenyRead turns the read deny list (provider.Request.DenyRead: patterns) into the exact
// paths agy's rules take (SPEC §1.6, D2, F12). It walks wd without following symlinks and
// skips .git. Tracked, untracked and ignored files all count, since a secret is usually
// ignored. Every file or directory the patterns cover, with projectctx's matching (a segment
// pattern at any depth, a path pattern anchored at the root, case-insensitive), is one absolute
// path; a matching directory is not entered.
func expandDenyRead(wd string, patterns []string) ([]string, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	denied := projectctx.DenyMatcher(patterns)
	var out []string
	err := filepath.WalkDir(wd, func(path string, d fs.DirEntry, err error) error {
		if path == wd {
			return err
		}
		if err != nil {
			// What cannot be listed by this user cannot be read by agy, run as the same user.
			return nil
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(wd, path)
		if err != nil {
			return err
		}
		if !denied(filepath.ToSlash(rel)) {
			return nil
		}
		out = append(out, path)
		if len(out) > maxDenyRules {
			return errTooManyDenyRules
		}
		if d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
	if errors.Is(err, errTooManyDenyRules) {
		return nil, fmt.Errorf("the read deny list covers more than %d files and directories of %s; agy takes exact paths only, so the call is refused rather than run with some dropped (narrow context.extra_deny or remove the files)", maxDenyRules, wd)
	}
	if err != nil {
		return nil, fmt.Errorf("expanding the read deny list over %s: %w", wd, err)
	}
	return out, nil
}
