package app

import (
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/report"
)

// decisionsReport compares the two complexity questions over every decision.json under
// the runs directory (TASKS.md T18, reduced). It needs no configuration: it reads only
// what runs wrote, and calls nothing.
func decisionsReport(stdout io.Writer) error {
	store := persistence.NewStore(runsBaseDir)
	ids, err := store.RunIDs()
	if err != nil {
		return err
	}
	var entries []report.Entry
	var unreadable []report.Unreadable
	for _, id := range ids {
		trace, at, err := store.LoadDecision(id)
		var rse *apperr.RunStateError
		switch {
		case errors.As(err, &rse) && rse.Kind == apperr.RunNotFound:
			// The run stopped before a decision existed: nothing to compare.
		case err != nil:
			unreadable = append(unreadable, report.Unreadable{RunID: id, Err: err})
		default:
			entries = append(entries, report.Entry{RunID: id, At: at, Trace: trace})
		}
	}
	report.RenderDecisions(stdout, runsBaseDir, report.SummarizeDecisions(entries, unreadable))
	return nil
}

const decisionsUsage = "usage: orchestrator decisions report|calibrate [--runs <dir>] [--min-runs N] [--size-target S/M/C] [--simple-max-hard F]"

// defaultMinRuns is how many runs a probability bucket needs before calibrate says anything
// about it (specs/governance/SPEC.md §7.3).
const defaultMinRuns = 10

// calibrateArgs are the flags of `decisions calibrate`.
type calibrateArgs struct {
	dir           string
	minRuns       int
	target        report.SizeTarget
	simpleMaxHard float64
}

// decisionsCalibrateArgs parses what follows `decisions` for `calibrate`, each flag at most
// once and as `--flag value` or `--flag=value`: --runs <dir> (default: the runs directory of the
// current repository), --min-runs N (default 10, at least 1), --size-target S/M/C (default
// 50/35/15: three positive percentages summing to 100) and --simple-max-hard F (default 0.2,
// in (0, 1)).
func decisionsCalibrateArgs(args []string) (calibrateArgs, error) {
	bad := &apperr.ConfigError{Msg: decisionsUsage}
	if len(args) == 0 || args[0] != "calibrate" {
		return calibrateArgs{}, bad
	}
	out := calibrateArgs{dir: runsBaseDir, minRuns: defaultMinRuns, target: report.DefaultSizeTarget, simpleMaxHard: report.DefaultSimpleMaxHard}
	seen := map[string]bool{}
	for i := 1; i < len(args); i++ {
		flag, v, hasValue := strings.Cut(args[i], "=")
		if !hasValue {
			if i+1 >= len(args) {
				return calibrateArgs{}, bad
			}
			i++
			v = args[i]
		}
		if seen[flag] {
			return calibrateArgs{}, bad
		}
		seen[flag] = true
		ok := true
		switch flag {
		case "--runs":
			out.dir, ok = v, v != ""
		case "--min-runs":
			n, err := strconv.Atoi(v)
			out.minRuns, ok = n, err == nil && n >= 1
		case "--size-target":
			out.target, ok = parseSizeTarget(v)
		case "--simple-max-hard":
			f, err := strconv.ParseFloat(v, 64)
			out.simpleMaxHard, ok = f, err == nil && f > 0 && f < 1
		default:
			ok = false
		}
		if !ok {
			return calibrateArgs{}, bad
		}
	}
	return out, nil
}

// parseSizeTarget reads S/M/C: three positive integers summing to 100.
func parseSizeTarget(v string) (report.SizeTarget, bool) {
	parts := strings.Split(v, "/")
	if len(parts) != 3 {
		return report.SizeTarget{}, false
	}
	var t report.SizeTarget
	sum := 0
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 {
			return report.SizeTarget{}, false
		}
		t[i], sum = n, sum+n
	}
	return t, sum == 100
}

// decisionsCalibrate proposes testing and review thresholds from the runs found under dir
// (specs/governance/SPEC.md §7.3). It only reads: persistence.LoadRunDirs takes no lock and
// creates nothing, and no Store is built. It needs no configuration and calls nothing.
func decisionsCalibrate(stdout io.Writer, args calibrateArgs) error {
	dir, minRuns := args.dir, args.minRuns
	found, bad, err := persistence.LoadRunDirs(dir)
	if err != nil {
		return err
	}
	// The loader walks the root with its symlinks resolved.
	root := dir
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		root = resolved
	}
	var entries []report.RunEntry
	for _, f := range found {
		entries = append(entries, report.RunEntry{RunID: f.RunID, At: f.At, Run: f.Run, Trace: f.Trace})
	}
	var unreadable []report.UnreadableRun
	for _, b := range bad {
		path := b.Dir
		if r, err := filepath.Rel(root, b.Dir); err == nil {
			path = r
		}
		unreadable = append(unreadable, report.UnreadableRun{Path: path, Err: b.Err.Error()})
	}
	c := report.Calibrate(entries, unreadable, minRuns)
	c.Shape = report.Shape(entries, args.target, minRuns, args.simpleMaxHard)
	c.SizeTarget, c.SimpleMaxHard = args.target, args.simpleMaxHard
	report.RenderCalibration(stdout, dir, c)
	return nil
}

const runsReportUsage = "usage: orchestrator runs report [--dir <path>]"

// runsReportArgs parses what follows `runs`: `report`, and --dir <path> or --dir=<path>
// (default: the runs directory of the current repository).
func runsReportArgs(args []string) (string, error) {
	if len(args) == 0 || args[0] != "report" {
		return "", &apperr.ConfigError{Msg: runsReportUsage}
	}
	dir := runsBaseDir
	given := false
	for i := 1; i < len(args); i++ {
		v, ok := strings.CutPrefix(args[i], "--dir=")
		switch {
		case ok:
		case args[i] == "--dir" && i+1 < len(args):
			i++
			v = args[i]
		default:
			return "", &apperr.ConfigError{Msg: runsReportUsage}
		}
		if given || v == "" {
			return "", &apperr.ConfigError{Msg: runsReportUsage}
		}
		dir, given = v, true
	}
	return dir, nil
}

// runsReport summarises every run found under dir, then compares the two complexity
// questions over their decision traces. It needs no configuration and calls nothing.
func runsReport(stdout io.Writer, dir string) error {
	found, bad, err := persistence.LoadRunDirs(dir)
	if err != nil {
		return err
	}
	// The loader walks the root with its symlinks resolved.
	root := dir
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		root = resolved
	}
	rel := func(path string) string {
		if r, err := filepath.Rel(root, path); err == nil {
			return r
		}
		return path
	}
	var entries []report.RunEntry
	var traces []report.Entry
	for _, f := range found {
		entries = append(entries, report.RunEntry{RunID: f.RunID, At: f.At, Run: f.Run, Trace: f.Trace})
		if f.Trace != nil {
			traces = append(traces, report.Entry{RunID: f.RunID, At: f.At, Trace: *f.Trace})
		}
	}
	var unreadable []report.UnreadableRun
	for _, b := range bad {
		unreadable = append(unreadable, report.UnreadableRun{Path: rel(b.Dir), Err: b.Err.Error()})
	}
	// Unreadable runs are listed by the runs section, not again by the decisions one.
	report.RenderRuns(stdout, dir, report.SummarizeRuns(entries, unreadable), report.SummarizeDecisions(traces, nil))
	return nil
}
