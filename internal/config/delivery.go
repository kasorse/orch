// This file defines the optional delivery section (specs/delivery/SPEC.md §8): where a worktree
// run's branch is pushed, which branch a merge request targets when HEAD names none, and how the
// listener's plan names the service's tickets.
package config

import "strings"

// DefaultDeliveryRemote is delivery.remote when the key is absent.
const DefaultDeliveryRemote = "origin"

// DeliveryConfig is the delivery section. Both keys are optional, and so is the section; there is
// no token and no URL: the push uses the operator's git credentials.
type DeliveryConfig struct {
	// Remote is the git remote the branch is pushed to. Read it through RemoteName.
	Remote string `yaml:"remote"`
	// TargetBranch is the merge request's target when HEAD is detached (a CI checkout).
	TargetBranch string `yaml:"target_branch"`
	// TicketSummaryPrefix starts the summary of each child ticket the listener's plan creates for
	// this service (MVP.md §51.13), e.g. "BE [pim-core]: ".
	TicketSummaryPrefix string `yaml:"ticket_summary_prefix"`
}

// deliveryProblems refuses a ticket_summary_prefix that is blank or not one line: a Jira summary is one line.
func deliveryProblems(d DeliveryConfig) []string {
	if d.TicketSummaryPrefix != "" && (strings.TrimSpace(d.TicketSummaryPrefix) == "" || strings.ContainsAny(d.TicketSummaryPrefix, "\r\n")) {
		return []string{"delivery.ticket_summary_prefix must be text on one line"}
	}
	return nil
}

// RemoteName is delivery.remote, origin when absent.
func (d DeliveryConfig) RemoteName() string {
	if r := strings.TrimSpace(d.Remote); r != "" {
		return r
	}
	return DefaultDeliveryRemote
}
