// Package exitcode centralizes the mapping from returned errors to process exit codes.
// main.go is the only call site for os.Exit in the codebase.
//
// The codes are an interface for scripts and CI (specs/delivery/SPEC.md §11.3):
//
//	0  completed, and what was asked was delivered
//	1  a run that cannot be used, an unexpected error
//	2  config, dependency, usage, credentials (FailureAuth), Jira fail-fast, the delivery checks
//	3  a provider failed
//	4  the workflow failed or a limit stopped it (a red test, max_steps, budget, no progress)
//	5  cancelled by the operator
//	6  completed, but needs a person: a worktree run with implement ended without a merge request
//	   that nobody declined (--mode auto did not commit, or the push or the merge request failed in
//	   any mode), or a review gave a failing verdict
//
// With --output json the same code is the "exit_code" of the one line on stdout.
package exitcode

import (
	"context"
	"errors"

	"github.com/kasorse/orch/internal/apperr"
)

const (
	OK                 = 0
	GenericError       = 1
	ConfigOrDependency = 2
	ProviderExecution  = 3
	WorkflowOrLimit    = 4
	UserCancellation   = 5
	// NeedsPerson is a run that completed, but whose change was not delivered and nobody declined
	// that, or a review with a failing verdict (specs/delivery/SPEC.md §11.3).
	NeedsPerson = 6
)

// FromError maps a returned error to a process exit code. nil maps to OK.
func FromError(err error) int {
	if err == nil {
		return OK
	}

	if errors.Is(err, context.Canceled) {
		return UserCancellation
	}

	// A completed run: nothing it wraps can make it anything else.
	var personErr *apperr.NeedsPersonError
	if errors.As(err, &personErr) {
		return NeedsPerson
	}

	// Checked before the other categories: a run that cannot be used is exit 1 whatever
	// underlying error it wraps (specs/resume/SPEC.md §13).
	var runErr *apperr.RunStateError
	if errors.As(err, &runErr) {
		return GenericError
	}

	var configErr *apperr.ConfigError
	if errors.As(err, &configErr) {
		return ConfigOrDependency
	}

	var depErr *apperr.DependencyError
	if errors.As(err, &depErr) {
		return ConfigOrDependency
	}

	var authErr *apperr.AuthorityError
	if errors.As(err, &authErr) {
		return ConfigOrDependency
	}

	var providerErr *apperr.ProviderError
	if errors.As(err, &providerErr) {
		if providerErr.Kind == apperr.FailureCancelled {
			return UserCancellation
		}
		// A credential the operator must fix, like a rejected Jev key (DecisionAuth).
		if providerErr.Kind == apperr.FailureAuth {
			return ConfigOrDependency
		}
		return ProviderExecution
	}

	var decisionErr *apperr.DecisionError
	if errors.As(err, &decisionErr) {
		switch decisionErr.Kind {
		case apperr.DecisionCancelled:
			return UserCancellation
		case apperr.DecisionAuth:
			return ConfigOrDependency
		}
		return ProviderExecution
	}

	// A story's planning call answered with something its rules refuse: the provider
	// failing, like an invalid decision answer.
	var invalidErr *apperr.InvalidResponseError
	if errors.As(err, &invalidErr) {
		return ProviderExecution
	}

	// A ticket that cannot be read is the operator's to fix (credentials, key, base_url):
	// exit 2, like a rejected Jev key. Everything else is Jira failing: exit 3.
	var jiraErr *apperr.JiraError
	if errors.As(err, &jiraErr) {
		switch jiraErr.Kind {
		case apperr.JiraCancelled:
			return UserCancellation
		case apperr.JiraAuth, apperr.JiraNotFound, apperr.JiraRedirect, apperr.JiraRejected:
			return ConfigOrDependency
		}
		return ProviderExecution
	}

	// The same split for the GitLab API of revise (specs/revise/SPEC.md §3).
	var gitlabErr *apperr.GitLabError
	if errors.As(err, &gitlabErr) {
		switch gitlabErr.Kind {
		case apperr.GitLabCancelled:
			return UserCancellation
		case apperr.GitLabAuth, apperr.GitLabNotFound, apperr.GitLabRedirect, apperr.GitLabScope:
			return ConfigOrDependency
		}
		return ProviderExecution
	}

	// Slack refusing a token stops the listener like Jira's: the operator's to fix
	// (specs/slack-listener/SPEC.md §9). Any other Slack failure is Slack failing.
	var slackErr *apperr.SlackError
	if errors.As(err, &slackErr) {
		if slackErr.Kind == apperr.SlackAuth {
			return ConfigOrDependency
		}
		return ProviderExecution
	}

	var limitErr *apperr.LimitExceededError
	if errors.As(err, &limitErr) {
		return WorkflowOrLimit
	}

	var workflowErr *apperr.WorkflowError
	if errors.As(err, &workflowErr) {
		return WorkflowOrLimit
	}

	return GenericError
}
