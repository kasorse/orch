package antigravity

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/execution"
)

// The agy versions the call of specs/antigravity/SPEC.md §1 was verified on: a minimum and the
// next minor as the exclusive upper bound (SPEC §1.8). agy updates itself, so this range check of
// the fail-fast chain (MVP.md §41) is what stops an unverified version. Raising the minimum or
// crossing a minor needs a green live suite on that version.
var (
	verifiedMin          = [3]int{1, 5, 30}
	verifiedMaxExclusive = [3]int{1, 6, 0}
)

const (
	versionTimeout = 10 * time.Second
	maxVersionLen  = 64
)

var versionRe = regexp.MustCompile(`^(?:agy\s+)?v?(\d+)\.(\d+)\.(\d+)(\s|$)`)

// parseVersion reads "1.5.30"; a pre-release suffix, empty or other output cannot be parsed.
func parseVersion(firstLine string) ([3]int, bool) {
	m := versionRe.FindStringSubmatch(firstLine)
	if m == nil {
		return [3]int{}, false
	}
	var v [3]int
	for i := range v {
		n, err := strconv.Atoi(m[i+1])
		if err != nil {
			return [3]int{}, false
		}
		v[i] = n
	}
	return v, true
}

func less(a, b [3]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func inVerifiedRange(v [3]int) bool {
	return !less(v, verifiedMin) && less(v, verifiedMaxExclusive)
}

func (c *Client) VerifiedRange() string {
	return fmt.Sprintf(">=%d.%d.%d <%d.%d.%d",
		verifiedMin[0], verifiedMin[1], verifiedMin[2],
		verifiedMaxExclusive[0], verifiedMaxExclusive[1], verifiedMaxExclusive[2])
}

// CLIVersion runs `agy --version` under the environment of a call. An error means the CLI could
// not be run; a version outside the verified range, or one that cannot be parsed, is verified ==
// false with a nil error.
func (c *Client) CLIVersion(ctx context.Context) (string, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	res, err := c.Executor.Run(ctx, execution.Spec{
		Executable: executable,
		Args:       []string{"--version"},
		Env:        execution.ScrubbedEnv(),
	})
	if err != nil {
		return "", false, fmt.Errorf("%s --version: %w", executable, err)
	}
	if res.ExitCode != 0 {
		return "", false, fmt.Errorf("%s --version exited with code %d", executable, res.ExitCode)
	}
	line, _, _ := strings.Cut(strings.TrimSpace(res.Stdout), "\n")
	line = strings.TrimSpace(line)
	if len(line) > maxVersionLen {
		line = line[:maxVersionLen]
	}
	v, ok := parseVersion(line)
	return line, ok && inVerifiedRange(v), nil
}

// SignedIn runs `agy login --status` (SPEC §1.8): exit 0 is signed in, any other exit code is
// not. An error means the CLI could not be run. Only the doctor asks: a run does not, and a call
// without a sign-in fails on its own.
func (c *Client) SignedIn(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, versionTimeout)
	defer cancel()
	res, err := c.Executor.Run(ctx, execution.Spec{
		Executable: executable,
		Args:       []string{"login", "--status"},
		Env:        execution.ScrubbedEnv(),
	})
	if err != nil {
		return false, fmt.Errorf("%s login --status: %w", executable, err)
	}
	return res.ExitCode == 0, nil
}
