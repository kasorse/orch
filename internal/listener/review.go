package listener

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/domain"
)

// The review loop's rules (specs/review-loop/SPEC.md §5–§7): which threads ask for a run, the
// requirement Go writes from them, and the notes the listener answers with. No model takes part.

const (
	// maxReviewRequirement bounds the requirement of one review run (a revise requirement holds 8 KiB).
	maxReviewRequirement = 7 << 10
	// maxReviewThread bounds one thread in it: its end is kept.
	maxReviewThread = 1500
	// maxReviewThreads bounds the threads of one round: a review has at most ten criteria.
	maxReviewThreads = 10
)

// lastNote is the newest note of a thread.
func lastNote(d domain.Discussion) domain.Note { return d.Notes[len(d.Notes)-1] }

// TicketMR is the newest of mrs whose title or source branch names key as a whole word ("PAY-1"
// is not "PAY-12"): the merge request a ticket's run opened, found again after the listener's state
// was lost. ok is false when none names it.
func TicketMR(key string, mrs []domain.MergeRequest) (domain.MergeRequest, bool) {
	var best domain.MergeRequest
	for _, mr := range mrs {
		if (namesKey(mr.Title, key) || namesKey(mr.SourceBranch, key)) && (best.IID == 0 || mr.CreatedAt.After(best.CreatedAt)) {
			best = mr
		}
	}
	return best, best.IID != 0
}

// namesKey reports whether s holds key with no letter or digit right before or after it.
func namesKey(s, key string) bool {
	word := func(b byte) bool { return b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' }
	for i := 0; ; {
		j := strings.Index(s[i:], key)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(key)
		if (start == 0 || !word(s[start-1])) && (end == len(s) || !word(s[end])) {
			return true
		}
		i = start + 1
	}
}

// ReviewThreads are the threads that ask for a run, the oldest request first: not resolved, and
// their newest note is newer than seen, not the listener's own (bot) and not by a denied username.
// Whether its author may ask is the caller's check (the project role).
func ReviewThreads(discussions []domain.Discussion, seen, bot int, denied []string) []domain.Discussion {
	var out []domain.Discussion
	for _, d := range discussions {
		if d.Resolved || len(d.Notes) == 0 {
			continue
		}
		last := lastNote(d)
		if last.ID <= seen || last.AuthorID == bot || slices.ContainsFunc(denied, func(u string) bool { return strings.EqualFold(u, last.Author) }) {
			continue
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return lastNote(out[i]).ID < lastNote(out[j]).ID })
	return out
}

// ReviewSettled reports whether the newest note of threads is at least settle old: a reviewer who
// is still writing is not answered comment by comment.
func ReviewSettled(threads []domain.Discussion, now time.Time, settle time.Duration) bool {
	for _, d := range threads {
		if now.Sub(lastNote(d).CreatedAt) < settle {
			return false
		}
	}
	return true
}

// ReviewRequirement is the requirement of a review run: Go's sentence, then the threads with their
// notes. It takes threads in order while they fit and returns how many it took (at least one); the
// rest wait for the next round. The threads are people's text: the task, never an instruction to Go.
func ReviewRequirement(threads []domain.Discussion) (string, int) {
	var b strings.Builder
	b.WriteString("Address the review comments on this merge request. Each thread below is a reviewer's comment with the replies under it. Check what a thread states against the code before you carry it out: a reviewer can be wrong.")
	taken := 0
	for i, d := range threads {
		var t strings.Builder
		for _, n := range d.Notes {
			t.WriteString("@" + n.Author + ": " + n.Body + "\n")
		}
		text := t.String()
		if len(text) > maxReviewThread {
			text = "[…] " + strings.ToValidUTF8(text[len(text)-maxReviewThread:], "")
		}
		head := "\n\n" + domain.ReviewThreadLabel(i+1) + threadPlace(d)
		if taken == maxReviewThreads || taken > 0 && b.Len()+len(head)+1+len(text) > maxReviewRequirement {
			break
		}
		b.WriteString(head + "\n" + strings.TrimRight(text, "\n"))
		taken++
	}
	return b.String(), taken
}

// threadPlace is where a thread points: " (path:line)", "" for one that is not on the diff.
func threadPlace(d domain.Discussion) string {
	first := d.Notes[0]
	if first.Path == "" {
		return ""
	}
	if first.Line > 0 {
		return " (" + first.Path + ":" + strconv.Itoa(first.Line) + ")"
	}
	return " (" + first.Path + ")"
}

// ReviewCriteria are the review criteria of a review run: one line per thread, its newest note cut.
func ReviewCriteria(threads []domain.Discussion) []string {
	out := make([]string, len(threads))
	for i, d := range threads {
		ask := []rune(strings.Join(strings.Fields(lastNote(d).Body), " "))
		if len(ask) > 160 {
			ask = append(ask[:160], '…')
		}
		out[i] = domain.ReviewThreadLabel(i+1) + threadPlace(d) + " is addressed: " + string(ask)
	}
	return out
}

// quoteNote is text Go did not write, as a quote in a note: every line starts with "> ", so none
// is a quick action (GitLab runs a line that starts with "/"), and "@" names nobody.
func quoteNote(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "@", "@​")
	return "> " + strings.ReplaceAll(s, "\n", "\n> ")
}

// cutNote keeps a note under MaxNoteText.
func cutNote(s string) string {
	if len(s) > MaxNoteText {
		s = strings.ToValidUTF8(s[:MaxNoteText-8], "") + "\n> […]"
	}
	return s
}

// ReviewAddressed is the reply in a thread a pushed round took. sha is the commit, from git.
func ReviewAddressed(sha string) string {
	if len(sha) > 12 {
		sha = sha[:12]
	}
	if sha == "" {
		return "Addressed in the last commit of this merge request. Resolve the thread if it is done, or reply here to ask for more."
	}
	return "Addressed in " + sha + ". Resolve the thread if it is done, or reply here to ask for more."
}

// ReviewQuestions is the note of a round that stopped because the comments were not clear enough:
// the open points, quoted. Without one it says so.
func ReviewQuestions(points []string) string {
	if len(points) == 0 {
		return "The review comments are not clear enough to act on. Say in the comment's thread what should change."
	}
	lines := make([]string, len(points))
	for i, p := range points {
		lines[i] = strconv.Itoa(i+1) + ". " + strings.Join(strings.Fields(p), " ")
	}
	return cutNote("The review comments are not clear enough to act on. Answer in the thread of the comment each question is about:\n\n" + quoteNote(strings.Join(lines, "\n")))
}

// ReviewObjection is the reply in a thread the round disputed (SPEC §6.1): not changed, the
// objection quoted, and how to ask for the change anyway.
func ReviewObjection(objection string) string {
	return cutNote("Not changed: the run found that this comment's change would not do what it wants, or would break this merge request.\n\n" +
		quoteNote(objection) + "\n\nReply here to ask for the change anyway, or to ask for something else.")
}

// ReviewNotDelivered is the note of a round whose run pushed nothing. reason is one line.
func ReviewNotDelivered(reason string) string {
	return cutNote("The run for the review comments pushed nothing:\n\n" + quoteNote(reason) + "\n\nReply in a comment's thread to ask again.")
}

// ReviewAcceptanceFixNotDelivered is the note of a round whose acceptance fix run (specs/acceptance
// §4) pushed nothing: why; the acceptance tests stay red and a person decides.
func ReviewAcceptanceFixNotDelivered(reason string) string {
	return cutNote("The acceptance fix run for this merge request pushed nothing:\n\n" + quoteNote(reason) +
		"\n\nThe acceptance tests stay red; a person decides.")
}

// ReviewLimit is the note that ends the loop: the rounds are spent.
func ReviewLimit(max int) string {
	return fmt.Sprintf("This merge request had its %d runs for review comments (listener.review.max_rounds). Further comments are for a person.", max)
}

// ReviewPipelineRed is the note of a round whose push left the pipeline red (the pipeline loop gave
// up): why, and the failed jobs by name. Never a line of a job's log.
func ReviewPipelineRed(why string, jobs []JobLine) string {
	var b strings.Builder
	b.WriteString("The pipeline is red after the change for the review comments.")
	if why != "" {
		b.WriteString("\n\n" + quoteNote(why))
	}
	if len(jobs) > 0 {
		b.WriteString("\n")
	}
	for _, j := range jobs {
		b.WriteString("\n- [" + j.Job.Name + "](" + j.URL + ")")
		if j.Job.Stage != "" {
			b.WriteString(" (stage " + j.Job.Stage + ")")
		}
		if j.Job.FailureReason != "" {
			b.WriteString(": " + j.Job.FailureReason)
		}
	}
	return cutNote(b.String())
}
