package listener

import (
	"fmt"
	"strings"

	"github.com/kasorse/orch/internal/domain"
)

// The answer of a run without development as its ticket's comment (specs/listener-ticket/SPEC.md
// §2.3). Unlike the other outcome comments it is not Compose's: its first line names the run and the
// stages, and it is bounded by MaxAnswerBytes.

// MaxAnswerBytes bounds the answer's comment.
const MaxAnswerBytes = 24 << 10

// Answer is the comment of an answered run as Jira wiki markup: a first line naming the run and the
// stages it ran, then the answer, every character of it escaped, line by line. With signed false
// (listener.signature: false) the first line has no Marker. after are lines of Go's that follow the
// answer. A comment that would be longer than MaxAnswerBytes has its answer cut at a character
// boundary, never inside an escape, and a line naming the run, where the answer is whole.
//
// answer is the model's text: the caller has redacted it (secretscan.Redact).
func Answer(esc Escape, runID string, stages []domain.Stage, answer string, signed bool, after ...string) string {
	id := runLine(esc, runID)
	head := signLine(fmt.Sprintf("Answer (run %s, stages: %s):", id, esc(stageNames(stages))), signed)
	tail := ""
	if len(after) > 0 {
		tail = "\n" + strings.Join(after, "\n")
	}

	answer = strings.TrimRight(strings.ReplaceAll(answer, "\r\n", "\n"), " \t\n")
	lines := strings.Split(answer, "\n")
	for i, l := range lines {
		lines[i] = esc(l)
	}
	body := strings.Join(lines, "\n")
	if room := MaxAnswerBytes - len(head) - len(tail) - 1; len(body) > room {
		cut := fmt.Sprintf("(cut here; the whole answer is in run %s)", id)
		body = escapedPrefix(esc, answer, room-len(cut)-1) + "\n" + cut
	}
	return head + "\n" + body + tail
}

// escapedPrefix is the longest start of text whose escaped form, line breaks kept, is at most room
// bytes. It is escaped a character at a time, so no character and no escape of one is split.
func escapedPrefix(esc Escape, text string, room int) string {
	var b strings.Builder
	for _, r := range text {
		piece := "\n"
		if r != '\n' {
			piece = esc(string(r))
		}
		if b.Len()+len(piece) > room {
			break
		}
		b.WriteString(piece)
	}
	return strings.TrimRight(b.String(), " \n")
}
