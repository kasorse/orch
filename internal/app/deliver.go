package app

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/interaction"
	"github.com/kasorse/orch/internal/persistence"
	"github.com/kasorse/orch/internal/report"
	"github.com/kasorse/orch/internal/repository"
	"github.com/kasorse/orch/internal/secretscan"
)

const (
	// maxMRTitleBytes is the longest merge request title (specs/delivery/SPEC.md §7.3).
	maxMRTitleBytes = 255
	// maxPushOptionBytes bounds one push option, the whole "merge_request.description=..." once
	// its line breaks are encoded: an option travels as one pkt-line of at most 65 516 bytes.
	maxPushOptionBytes = 64_000
	// maxMRRecordBytes bounds the text run.json keeps of a skip or an error.
	maxMRRecordBytes = 500

	descriptionOption = "merge_request.description="

	// mrTemplatePath is the project's merge request template, GitLab's default one: what it holds
	// (the /assign_reviewer line) follows report.md in the description, as the UI would put it there.
	mrTemplatePath = ".gitlab/merge_request_templates/Default.md"
	// maxMRTemplateBytes bounds the template; a longer one is left out with a warning.
	maxMRTemplateBytes = 8_000
)

// commitStop is why offerCommit made no commit: a person said no, or something kept it from
// committing (a warning under --mode auto, a refusal, an error). The first ends the chain with
// exit 0, the second needs a person (specs/delivery/SPEC.md §7.4).
type commitStop struct {
	why      string
	declined bool
}

// skipDelivery ends the chain of a completed worktree run that has no commit: it records
// mr.skipped and says that nothing was pushed (specs/delivery/SPEC.md §7.4). A no at the commit
// question is the person's decision and returns nil; anything else is a run that needs a person.
func skipDelivery(s *session) error {
	if s.noCommit.declined {
		recordMR(s, domain.RunMR{Skipped: "declined at commit"})
		return nil
	}
	why := firstNonEmpty(s.noCommit.why, "nothing was committed")
	recordMR(s, domain.RunMR{Skipped: oneLineText(why, maxMRRecordBytes)})
	s.reporter.NoDelivery(why)
	return needsPerson("nothing was delivered: " + why)
}

// deliver pushes the run's branch, which opens its merge request with the same push, after the
// commit and the conflict check and before the worktree is removed (specs/delivery/SPEC.md
// §7.1-§7.3). Any mode but auto asks first, for the push and then for the merge request, and a
// no stops there. It is called from the operator's repository, the branch being shared with the
// worktree: only after that repository's git fingerprint matched the one taken when the
// worktree was created, and the remote showed no branch of that name. The push is never
// repeated: run.json: mr says intent before it. Once the merge request is created the task's
// Jira issue gets a comment and a transition (writeJira, specs/delivery/SPEC.md §10), and only
// then. Nothing here changes the run's status; what did not happen is recorded in run.mr and
// returned as a NeedsPersonError (exit code 6), unless a person said no. A run that recorded
// options.push: false (a story with story.push: false) stops here before anything is asked or pushed (specs/delivery-push).
func deliver(ctx context.Context, s *session, sha string) error {
	run, w := s.run, s.worktree
	remote := s.cfg.Delivery.RemoteName()
	if !run.Options.Pushes() {
		recordMR(s, domain.RunMR{Skipped: domain.MRSkippedPushDisabled})
		s.reporter.PushDisabled(w.Branch, remote)
		return nil
	}
	target := firstNonEmpty(w.BaseBranch, s.cfg.Delivery.TargetBranch)
	out := s.reporter.PausingWriter()
	// A revise update lands the run's branch on the merge request's own branch and pushes that:
	// GitLab updates the merge request itself, so no merge request is opened, and the remote branch
	// must be where the run found it (MVP.md §54.8). A branch without one gets one, opened by the
	// same push.
	update := w.ExistingBranch
	branch, remoteAt := w.Branch, w.BaseRef
	if update {
		branch, remoteAt = run.Task.Source.Revise.Branch, run.Task.Source.Revise.BaseRef
	}
	updates := update && run.Task.Source.Revise.MR != nil
	if updates {
		fmt.Fprintf(out, "This push updates !%d (%s).\n", run.Task.Source.Revise.MR.IID, run.Task.Source.Revise.MR.URL)
	}

	wantMR := !updates
	if run.Mode != domain.ModeAuto {
		ok, err := interaction.AskPush(s.prompter, out, branch, remote)
		if err != nil {
			fmt.Fprintf(out, "No answer (%v); nothing pushed.\n", err)
		}
		if !ok {
			fmt.Fprintf(out, "Not pushed; the branch %s stays in your repository.\n", w.Branch)
			recordMR(s, domain.RunMR{Skipped: "declined at push"})
			return nil
		}
		if !updates {
			if wantMR, err = interaction.AskMergeRequest(s.prompter, out, branch, target); err != nil {
				fmt.Fprintf(out, "No answer (%v); no merge request.\n", err)
			}
		}
	}

	// git push runs the operator's hooks, and ls-remote and push their credential helpers: they
	// must be the ones the worktree was created with.
	fingerprint, err := s.operator.GitFingerprint(ctx)
	switch {
	case err != nil:
		return stopBeforePush(s, "skipped", "cannot read the git config and hooks: "+err.Error())
	case fingerprint != s.operatorFingerprint:
		return stopBeforePush(s, "skipped", guardChanged)
	case target == "":
		return stopBeforePush(s, "error", "there is no target branch: HEAD was detached and delivery.target_branch is not set")
	}
	remoteURL, err := s.operator.RemoteURL(ctx, remote)
	if err != nil {
		return stopBeforePush(s, "error", fmt.Sprintf("cannot read the URL of the remote %s: %v", remote, err))
	}
	// A branch of that name on the remote is somebody else's, even an ancestor of this one. A revise
	// update's is the merge request's, and must still be at the commit the run started from.
	switch sha, present, err := s.operator.LsRemoteHeadSHA(ctx, remote, branch); {
	case err != nil:
		return stopBeforePush(s, "error", fmt.Sprintf("cannot ask %s whether it has %s: %v", remote, branch, err))
	case update && !present:
		return stopBeforePush(s, "error", fmt.Sprintf("the branch %s is gone from %s; it is not pushed again", branch, remote))
	case update && sha != remoteAt:
		return stopBeforePush(s, "error", fmt.Sprintf("%s on %s is at %s, not at %s where this run started: somebody pushed", branch, remote, shortSHA(sha), shortSHA(remoteAt)))
	case !update && present:
		return stopBeforePush(s, "error", fmt.Sprintf("the branch %s already exists on %s; it is not pushed over", branch, remote))
	}
	if update {
		if err := landRevise(ctx, s, branch, sha); err != nil {
			return stopBeforePush(s, "error", fmt.Sprintf("the commit stays on %s and was not merged into %s: %v", w.Branch, branch, err))
		}
		fmt.Fprintf(out, "Merged %s into %s (fast-forward to %s).\n", w.Branch, branch, shortSHA(sha))
	}

	var options []string
	if wantMR {
		options = mergeRequestOptions(ctx, s, sha, target)
	}
	mr := domain.RunMR{State: domain.MRIntent, Remote: remote, Source: branch, Target: target}
	run.MR = &mr
	if err := s.store.SaveRun(run); err != nil {
		run.MR = nil
		return stopBeforePush(s, "error", "run.json could not record the push intent, so nothing was pushed: "+err.Error())
	}

	// A story child pushes without -u (specs/delivery/SPEC.md §7.3, D22): a sibling task of the same
	// repository may be running, and its guard compares the git config the upstream is written to.
	// A revise update's branch is not this run's: no upstream is written for it either.
	storyTask := run.Task.Source != nil && run.Task.Source.Kind == domain.TaskSourceStory
	push, byHand := s.operator.Push, "git push -u "
	if storyTask || update {
		push, byHand = s.operator.PushWithoutUpstream, "git push "
	}
	stderr, err := push(ctx, remote, branch, options)
	if err != nil {
		mr.Error = pushFailure(stderr, err)
		recordMR(s, mr)
		s.reporter.DeliveryFailed(mr.Error, byHand+shellWord(remote)+" "+shellWord(branch), "")
		return needsPerson("its branch was not pushed: " + mr.Error)
	}
	mr.State = domain.MRPushed
	if updates {
		m := run.Task.Source.Revise.MR
		mr.State, mr.IID, mr.URL = domain.MRUpdated, m.IID, m.URL
		recordMR(s, mr)
		fmt.Fprintf(out, "Merge request !%d updated: %s\n", m.IID, m.URL)
		writeJira(ctx, s, sha)
		writeReviseDescription(ctx, s)
		return nil
	}
	if !wantMR {
		mr.Skipped = "declined at merge request"
		recordMR(s, mr)
		s.reporter.Pushed(branch, remote)
		return nil
	}
	if found, iid, ok := mergeRequestURL(stderr, remoteURL); ok {
		mr.State, mr.IID, mr.URL = domain.MRCreated, iid, found
		recordMR(s, mr)
		s.reporter.MergeRequest(iid, found)
		writeJira(ctx, s, sha)
		writeReviseDescription(ctx, s)
		return nil
	}
	mr.Error = "the remote reported no merge request"
	recordMR(s, mr)
	s.reporter.DeliveryFailed(mr.Error, "", createLink(stderr, remoteURL))
	return needsPerson("the branch " + branch + " was pushed, but " + mr.Error)
}

// landRevise fast-forwards the operator's copy of a revise update's branch to the run's commit
// (MVP.md §54.8): by git merge --ff-only in the checkout that has it (which refuses rather than
// overwrite a local change), else by update-ref against its tip; an absent branch is created. A
// local branch that moved off the run's history is refused. git worktree list holds the lock.
func landRevise(ctx context.Context, s *session, branch, sha string) error {
	repo := s.operator
	tip, ok, err := repo.BranchTip(ctx, branch)
	if err != nil {
		return err
	}
	if !ok {
		return repo.UpdateRef(ctx, "refs/heads/"+branch, sha, "")
	}
	if ff, err := repo.IsAncestor(ctx, tip, sha); err != nil {
		return err
	} else if !ff {
		return fmt.Errorf("your local %s moved to %s while the run worked", branch, shortSHA(tip))
	}
	unlock, err := persistence.LockWorktrees(filepath.Dir(s.worktree.Path))
	if err != nil {
		return err
	}
	at, err := repo.CheckedOutAt(ctx, branch)
	unlock()
	if err != nil {
		return err
	}
	if at != "" {
		return (&repository.Repository{Dir: at, Executor: repo.Executor}).MergeFastForward(ctx, sha)
	}
	return repo.UpdateRef(ctx, "refs/heads/"+branch, sha, tip)
}

// stopBeforePush ends the chain before anything was pushed: kind "skipped" records mr.skipped
// (the person has nothing to fix), "error" mr.error (the remote or the repository is not as the
// push needs it).
func stopBeforePush(s *session, kind, why string) error {
	why = oneLineText(why, maxMRRecordBytes)
	if kind == "skipped" {
		recordMR(s, domain.RunMR{Skipped: why})
	} else {
		recordMR(s, domain.RunMR{Error: why})
	}
	s.reporter.DeliveryFailed(why, "", "")
	return needsPerson("its branch was not pushed: " + why)
}

// guardChanged is the reason a changed git config or hook set stops the push.
const guardChanged = "the git config or hooks changed since the worktree was created; nothing was pushed"

// recordMR saves run.mr. The run completed: a failure to save it is shown, not returned.
func recordMR(s *session, mr domain.RunMR) {
	s.run.MR = &mr
	if err := s.store.SaveRun(s.run); err != nil {
		fmt.Fprintf(s.reporter.PausingWriter(), "run.json could not record the merge request state: %v\n", err)
	}
}

func needsPerson(why string) error {
	return &apperr.NeedsPersonError{Msg: "the run completed, but " + why}
}

// mergeRequestOptions are the push options that open the merge request (specs/delivery/SPEC.md
// §7.3): the commit header as the title (mergeRequestTitle) and report.md as the description,
// rendered after the commit and followed by the project's template (mergeRequestTemplate), with
// line breaks written as \n. The report is rendered again with less in it until the whole
// description option fits maxPushOptionBytes.
func mergeRequestOptions(ctx context.Context, s *session, sha, target string) []string {
	subject, err := s.operator.CommitSubject(ctx, sha)
	if err != nil || strings.TrimSpace(subject) == "" {
		subject = s.worktree.Branch
	}
	pattern := ""
	if n := s.run.BranchNaming; n != nil {
		pattern = n.Title
	}
	title := cutBytes(pushOptionText(mergeRequestTitle(strings.Join(strings.Fields(subject), " "), ticketKey(s.run.Task.Source), pattern)), maxMRTitleBytes)
	options := []string{
		"merge_request.create",
		"merge_request.target=" + target,
		"merge_request.title=" + title,
		descriptionOption + mergeRequestDescription(*s.run, loadTrace(s.store, s.run.ID), mergeRequestTemplate(ctx, s), maxPushOptionBytes),
	}
	return append(options, draftOptions(s.run)...)
}

// draftOptions are the push options that open the merge request as a Draft: for the listener's
// acceptance write run, whose tests a person marks ready (specs/acceptance/SPEC.md Q3), none for
// any other run. It is the same push, with one more option: no new GitLab write.
func draftOptions(run *domain.Run) []string {
	if run == nil || !run.Task.Source.WritesAcceptance() {
		return nil
	}
	return []string{"merge_request.draft"}
}

// mergeRequestTemplate is the project's template as the worktree's base commit holds it (never
// what the run changed), "" without one. The project wrote it, so it goes in as it is: its quick
// actions, such as /assign_reviewer, are what it is for.
func mergeRequestTemplate(ctx context.Context, s *session) string {
	text, ok, err := s.operator.ShowFile(ctx, s.worktree.BaseRef, mrTemplatePath)
	switch {
	case err != nil:
		fmt.Fprintf(s.reporter.PausingWriter(), "Warning: the merge request template is left out: %v\n", err)
		return ""
	case !ok:
		return ""
	case len(text) > maxMRTemplateBytes:
		fmt.Fprintf(s.reporter.PausingWriter(), "Warning: the merge request template is left out: %s is over %d bytes\n", mrTemplatePath, maxMRTemplateBytes)
		return ""
	}
	return strings.TrimSpace(text)
}

// mergeRequestTitle is the merge request's title from the commit subject: its summary (the
// subject without the commit type and the key it leads with, "fix: PAY-12 summary") rendered into
// pattern, the instructions' title rule (branch_naming.title), else "<KEY>: <summary>" for a task
// with a Jira key, else the subject. A pattern with {key} needs a key.
func mergeRequestTitle(subject, key, pattern string) string {
	summary := subject
	if t, r, ok := strings.Cut(summary, ": "); ok {
		if _, valid := domain.ValidCommitType(t); valid {
			summary = r
		}
	}
	if key != "" {
		summary = strings.TrimLeft(strings.TrimPrefix(summary, key), ": ")
	}
	switch {
	case summary == "":
		return firstNonEmpty(key, subject)
	case pattern != "" && (key != "" || !strings.Contains(pattern, "{key}")):
		return domain.RenderTitleTemplate(pattern, key, summary)
	case key != "":
		return key + ": " + summary
	}
	return subject
}

// mergeRequestDescription is report.md as the value of the description option: the report
// rendered for run as it is now, followed by template when there is one, with line breaks encoded
// (pushOptionText), and so short that the whole option, "merge_request.description=" included,
// is at most maxOption bytes; only the report is shortened. When the
// report is longer it is rendered again with smaller lists, then a shorter task quote, and as a
// last resort cut at a line with "…(cut)" (report.RunReportFit).
func mergeRequestDescription(run domain.Run, trace *domain.DecisionTrace, template string, maxOption int) string {
	if template != "" {
		template = "\n" + template + "\n"
	}
	text := report.RunReportFit(run, trace, func(text string) bool {
		return len(descriptionOption)+len(pushOptionText(text+template)) <= maxOption
	})
	return pushOptionText(text + template)
}

// pushOptionText is s as the text of a push option: git refuses an option with a line feed or a
// NUL, so a carriage return is dropped, a NUL dropped and every line feed written as the two
// characters \n, which GitLab turns back into a line break (specs/delivery/SPEC.md §7.3, A17).
func pushOptionText(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.ReplaceAll(s, "\n", `\n`)
}

// mergeRequestURL is the merge request a GitLab remote reports on the stderr of the push that
// opened it (specs/delivery/SPEC.md §7.3): the first line after "View merge request for" that is
// exactly https://<host>/<path>/-/merge_requests/<n>, <host> being the remote's host. The "To
// create a merge request" link (.../merge_requests/new?...), another host and a URL with
// userinfo, a query or a fragment never match.
func mergeRequestURL(stderr, remoteURL string) (found string, iid int, ok bool) {
	host := remoteHost(remoteURL)
	if host == "" {
		return "", 0, false
	}
	seen := false
	for _, line := range remoteLines(stderr) {
		if strings.HasPrefix(line, "View merge request for") {
			seen = true
			continue
		}
		if !seen {
			continue
		}
		if n, ok := mergeRequestNumber(line, host); ok {
			return line, n, true
		}
	}
	return "", 0, false
}

// createLink is the address GitLab prints for opening a merge request by hand ("To create a
// merge request for <branch>, visit:"), when it is on the remote's host; "" otherwise.
func createLink(stderr, remoteURL string) string {
	host := remoteHost(remoteURL)
	if host == "" {
		return ""
	}
	seen := false
	for _, line := range remoteLines(stderr) {
		if strings.HasPrefix(line, "To create a merge request") {
			seen = true
			continue
		}
		if !seen {
			continue
		}
		if u, ok := httpsURLOn(line, host); ok && u.RawQuery != "" && strings.HasSuffix(u.Path, "/-/merge_requests/new") {
			return line
		}
	}
	return ""
}

// remoteLines are the lines of a push's stderr without the "remote:" git puts before what the
// remote printed, trimmed.
func remoteLines(stderr string) []string {
	var lines []string
	for _, line := range strings.Split(stderr, "\n") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "remote:"))
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// mergeRequestNumber is the number of the merge request line names, when line is exactly its
// URL on host.
func mergeRequestNumber(line, host string) (int, bool) {
	u, ok := plainHTTPSURL(line, host)
	if !ok {
		return 0, false
	}
	const marker = "/-/merge_requests/"
	i := strings.LastIndex(u.Path, marker)
	if i < 1 {
		return 0, false
	}
	digits := u.Path[i+len(marker):]
	if digits == "" || digits[0] == '0' || strings.Trim(digits, "0123456789") != "" || len(digits) > 9 {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	return n, err == nil
}

// plainHTTPSURL parses line as an https URL on host, without userinfo, query or fragment.
func plainHTTPSURL(line, host string) (*url.URL, bool) {
	u, ok := httpsURLOn(line, host)
	if !ok || u.RawQuery != "" {
		return nil, false
	}
	return u, true
}

// httpsURLOn parses line as an https URL on host, without userinfo or fragment.
func httpsURLOn(line, host string) (*url.URL, bool) {
	if strings.ContainsAny(line, " \t") {
		return nil, false
	}
	u, err := url.Parse(line)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Opaque != "" ||
		!strings.EqualFold(u.Hostname(), host) {
		return nil, false
	}
	return u, true
}

// remoteHost is the host of a remote's URL, userinfo and port dropped, lower case: "" for one
// without a host, such as a local path. It reads both a URL (https://user:pw@host/p.git,
// ssh://git@host:22/p.git) and the scp form (git@host:p.git).
func remoteHost(remoteURL string) string {
	raw := strings.TrimSpace(remoteURL)
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return ""
		}
		return strings.ToLower(u.Hostname())
	}
	if i := strings.IndexByte(raw, ':'); i > 0 && !strings.Contains(raw[:i], "/") {
		host := raw[:i]
		if j := strings.LastIndexByte(host, '@'); j >= 0 {
			host = host[j+1:]
		}
		return strings.ToLower(strings.Trim(host, "[]"))
	}
	return ""
}

// urlUserinfo matches the user[:password]@ of a URL inside a message.
var urlUserinfo = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)[^/@\s'"]*@`)

// pushFailure is the line of a failed push's stderr that says what went wrong: git's last line,
// not the "failed to push some refs", the hints or "the remote end hung up" that follow the
// cause. It is one redacted line with no credential in a URL; without any output, the error
// itself.
func pushFailure(stderr string, err error) string {
	var lines []string
	for _, l := range strings.Split(stderr, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	pick := ""
	for i := len(lines) - 1; i >= 0; i-- {
		if l := lines[i]; !strings.HasPrefix(l, "error: failed to push some refs") && !strings.HasPrefix(l, "hint:") &&
			l != "fatal: the remote end hung up unexpectedly" {
			pick = l
			break
		}
	}
	if pick == "" && len(lines) > 0 {
		pick = lines[len(lines)-1]
	}
	if pick == "" {
		pick = err.Error()
	}
	return oneLineText(pick, maxMRRecordBytes)
}

// oneLineText is s on one line, redacted, with no credential in a URL, cut to max bytes.
func oneLineText(s string, max int) string {
	s = urlUserinfo.ReplaceAllString(strings.Join(strings.Fields(s), " "), "$1")
	return cutBytes(secretscan.Redact(s), max)
}

// cutBytes is s cut to at most max bytes at a rune boundary.
func cutBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !isRuneStart(s[max]) {
		max--
	}
	return s[:max]
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// shellWord is s as one word of a command a person pastes into a shell.
func shellWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._/@%+=:,-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
