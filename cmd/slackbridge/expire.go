package main

import (
	"regexp"
	"time"

	"github.com/kasorse/orch/internal/secretscan"
)

// seenTTL is how long a message key is kept to drop Slack's duplicate deliveries.
var seenTTL = 10 * time.Minute

// decisionTTL is how long a plan waits for Run/Cancel and an unclear request for a reply.
var decisionTTL = 24 * time.Hour

// pruneLocked drops old dedup keys, plans and parked requests. Callers hold b.mu.
func (b *Bridge) pruneLocked(now time.Time) {
	for k, t := range b.seen {
		if now.Sub(t) > seenTTL {
			delete(b.seen, k)
		}
	}
	for k, p := range b.pending {
		if now.Sub(p.at) > decisionTTL {
			delete(b.pending, k)
		}
	}
	for k, j := range b.asks {
		if now.Sub(j.at) > decisionTTL {
			delete(b.asks, k)
		}
	}
}

// secretRE adds what secretscan's rules leave out: Slack's app-level and GitLab's other token
// shapes, short tokens, and unquoted assignments, which a log line holds more often than code.
var secretRE = regexp.MustCompile(`(?i)(xox[abposr]-[A-Za-z0-9-]{8,}|xapp-[A-Za-z0-9-]{8,}|gl(?:pat|ptt|cbt|dt)-[A-Za-z0-9_-]{8,}|(?:bearer|token|password|secret|api[_-]?key)\s*[:=]\s*\S{6,})`)

// redact hides token-shaped strings: the core's secretscan rules, then the bridge's own.
func redact(s string) string { return secretRE.ReplaceAllString(secretscan.Redact(s), "[redacted]") }
