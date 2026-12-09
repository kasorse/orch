package action

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/provider"
	"github.com/kasorse/orch/internal/workflow"
)

func (d *Dispatcher) executeInvestigate(ctx context.Context, run *domain.Run) (workflow.StepOutcome, error) {
	in := InvestigatePromptInput{
		Task:            run.Task.Description,
		Clarification:   run.Task.Clarification.Render(),
		Research:        d.lastResearch,
		FinalAnswer:     isFinalReadOnlyStep(run, domain.ActionInvestigate),
		Disputable:      run.Task.Source.Disputable(),
		AcceptanceWrite: run.Task.Source.AcceptanceWriteOf(),
		AcceptanceDiff:  run.Task.Source.AcceptanceTestsOf(),
	}

	// With a gitlab section the session gets fetch_repository from the orch server: a task
	// that links another repository of the allowed groups (the contract it integrates) is
	// investigated with that code, cloned into .orchestrator/deps by Go after its own URL
	// check. A convenience like replace: when it cannot be set up the step warns and runs
	// without it.
	//
	// The acceptance write run never gets it (specs/acceptance/SPEC.md §7): it sees the tests'
	// repository and the ticket, and the service's project sits under the same allowed groups.
	pm, source := d.route(run, domain.ActionInvestigate)
	var builtin provider.Extensions
	verifyDir := ""
	if d.Config.GitLab != nil && d.Guard != nil && !run.Task.Source.WritesAcceptance() && d.supportsMCP(pm) {
		dir, err := os.MkdirTemp("", "orch-verify-")
		if err != nil {
			return workflow.StepOutcome{}, &apperr.WorkflowError{Msg: "failed to create the verify directory", Err: err}
		}
		defer os.RemoveAll(dir)
		ext, err := d.prepareFetch(ctx, dir)
		if err != nil {
			d.warn(domain.ActionInvestigate, "the fetch_repository tool is not available in this step: "+err.Error())
		} else {
			builtin, verifyDir, in.Fetch = ext, dir, d.Config.GitLab
		}
	}
	prompt := BuildInvestigatePrompt(in)

	result, ref, err := d.call(ctx, run, pm, source, domain.ActionInvestigate, prompt, builtin)
	// Read on every path: the calls are recorded in a step that failed as well.
	var verified verifyOutput
	if verifyDir != "" {
		verified = readVerifyDir(verifyDir)
	}
	if err != nil {
		failed := d.failureOutcome(ref, result)
		failed.VerifyCalls, failed.VerifyLogs = verified.calls, verified.logs
		return failed, err
	}

	artifact := parseInvestigation(result.Output)
	// Only a review run is offered objections: any other run's are not its to make.
	threads := 0
	if in.Disputable {
		threads = run.Task.Source.Revise.Threads
		artifact.Objections = threadObjections(artifact.Objections, threads)
	} else {
		artifact.Objections = nil
	}
	d.applyInvestigation(artifact)
	path := d.saveArtifact(run, domain.ActionInvestigate, artifact)

	outcome := workflow.StepOutcome{
		Outcome:      workflow.OutcomeSuccess,
		Provider:     &ref,
		ArtifactPath: path,
		Artifact:     artifact,
		RawStdout:    result.Output,
		VerifyCalls:  verified.calls,
		VerifyLogs:   verified.logs,
	}
	// A violation the server found before a clone fails the step like implement's.
	if err := verifyFailure(verified, run.PreRunRef); err != nil {
		return outcome, err
	}
	// With every thread disputed nothing is left to change: the run stops before implement, and the
	// listener answers each thread with its objection, from the artifact. Otherwise the run goes on
	// with the threads it does not dispute.
	if allDisputed(artifact.Objections, threads) {
		return outcome, &apperr.WorkflowError{Msg: domain.FailureTaskDisputed}
	}
	return outcome, nil
}

// prepareFetch snapshots the guard and writes the fetch-only spec into dir.
func (d *Dispatcher) prepareFetch(ctx context.Context, dir string) (provider.Extensions, error) {
	before, err := d.Guard.Snapshot(ctx)
	if err != nil {
		return provider.Extensions{}, fmt.Errorf("failed to snapshot protected paths: %w", err)
	}
	spec, err := d.fetchSpec(before)
	if err != nil {
		return provider.Extensions{}, err
	}
	return d.prepareServer(dir, spec)
}

// The most acceptance criteria an investigation keeps, and the longest one in bytes
// (specs/quality/SPEC.md §4.2).
const (
	maxAcceptanceCriteria = 8
	maxCriterionBytes     = 300
)

// parseInvestigation is lenient: correctness of the plan itself is judged by the downstream
// test/review steps, not by strict schema validation here, so a malformed or prose response is
// not a hard failure - it falls back to the raw text as the summary. The criteria are capped
// here, once, so the artifact a resume reads back holds what the prompts used.
func parseInvestigation(output string) domain.InvestigationArtifact {
	var artifact domain.InvestigationArtifact
	if obj := extractJSONObject(output); obj != "" {
		if err := json.Unmarshal([]byte(obj), &artifact); err == nil {
			artifact.AcceptanceCriteria = capCriteria(artifact.AcceptanceCriteria)
			artifact.Objections = capObjections(artifact.Objections)
			return artifact
		}
	}
	return domain.InvestigationArtifact{Summary: output}
}

// The most objections an investigation keeps, and the longest one in bytes: a review round has at
// most ten threads.
const (
	maxObjections     = 10
	maxObjectionBytes = 1000
)

// capObjections keeps the first maxObjections objections with text, trimmed and cut like criteria.
func capObjections(in []domain.Objection) []domain.Objection {
	var out []domain.Objection
	for _, o := range in {
		if o.Text = strings.TrimSpace(o.Text); o.Text == "" {
			continue
		}
		o.Text = cutRunes(o.Text, maxObjectionBytes)
		if out = append(out, o); len(out) == maxObjections {
			break
		}
	}
	return out
}

// threadObjections keeps the objections that name one of the run's threads (1..threads; any
// positive number when threads is 0, a run.json from before it was kept), the first for each.
// A single thread's objection may leave its number out.
func threadObjections(in []domain.Objection, threads int) []domain.Objection {
	var out []domain.Objection
	seen := map[int]bool{}
	for _, o := range in {
		if o.Thread == 0 && threads == 1 {
			o.Thread = 1
		}
		if o.Thread < 1 || threads > 0 && o.Thread > threads || seen[o.Thread] {
			continue
		}
		seen[o.Thread] = true
		out = append(out, o)
	}
	return out
}

// allDisputed reports whether objections cover every one of threads; with threads unknown (0), any
// objection does, as before threads were numbered.
func allDisputed(objections []domain.Objection, threads int) bool {
	return len(objections) > 0 && (threads == 0 || len(objections) == threads)
}

// capCriteria keeps the first maxAcceptanceCriteria non-blank entries, trimmed and cut to
// maxCriterionBytes without splitting a character. Nothing left gives nil.
func capCriteria(in []string) []string { return capList(in, maxAcceptanceCriteria, maxCriterionBytes) }

// capList keeps the first max non-blank entries of in, trimmed and cut to bytes without splitting
// a character. Nothing left gives nil.
func capList(in []string, max, bytes int) []string {
	var out []string
	for _, c := range in {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		out = append(out, cutRunes(c, bytes))
		if len(out) == max {
			break
		}
	}
	return out
}

// cutRunes returns s cut to at most n bytes, on a rune boundary.
func cutRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
