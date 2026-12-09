package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/gitlab"
	"github.com/kasorse/orch/internal/gitlabnote"
	"github.com/kasorse/orch/internal/jira"
	"github.com/kasorse/orch/internal/listener"
	"github.com/kasorse/orch/internal/persistence"
)

// The review loop (specs/review-loop/SPEC.md, MVP.md §51.16): with listener.review a ticket whose
// outcome is written with its merge request open goes on reviewing, holding no slot. The loop reads
// the merge request's threads at every poll; a new note of a project member (Developer and above,
// not denied, not the listener's own) starts an update run of revise with the threads as its
// requirement, and the listener answers in the merge request. Nothing more is written to Jira.

// reviewNotes is the one write to GitLab's API; *gitlabnote.Client is it.
type reviewNotes interface {
	Reply(ctx context.Context, project string, iid int, discussion, body string) error
	Thread(ctx context.Context, project string, iid int, body string) error
}

// reviewWriter builds the notes client and reads who it writes as. gitlab.token_env, the token git
// pushes with, must have the api scope: a note is an API write.
func reviewWriter(ctx context.Context, cfg config.Config) (reviewNotes, int, error) {
	g := cfg.GitLab
	token := os.Getenv(g.TokenEnv)
	rec, err := gitlab.NewHTTPClient(gitlab.Options{
		BaseURL: g.BaseURL, AllowedGroups: g.AllowedGroups, TokenEnv: g.TokenEnv,
		UserAgent: "orchestrator/" + Version, HTTPClient: gitlabHTTPClient,
	}, gitlab.NewToken(token)).TokenSelf(ctx)
	switch {
	case err != nil:
		return nil, 0, err
	case !rec.Usable || rec.UserID <= 0 || !slices.Contains(rec.Scopes, "api"):
		return nil, 0, &apperr.ConfigError{Msg: fmt.Sprintf("listener.review needs gitlab.token_env (%s) to be an active token with the api scope: the answers in a merge request's threads are written with it (scopes: %s)",
			g.TokenEnv, strings.Join(rec.Scopes, ", "))}
	}
	return gitlabnote.New(g.BaseURL, g.AllowedGroups, g.TokenEnv, token, "orchestrator/"+Version, gitlabHTTPClient), rec.UserID, nil
}

// reviewed reports whether the ticket's own outcome is behind it: a review round began, so what
// its runs and its pipeline come to is said in the merge request, never in Jira again.
func reviewed(e listener.Entry) bool {
	return e.Review != nil && (e.Review.Rounds > 0 || e.Review.Upto > 0)
}

// reviewing are the tickets whose merge request's threads are read, sorted.
func (r *listenRunner) reviewing() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var keys []string
	for key, e := range r.state.Tickets {
		if e.Phase == listener.PhaseReviewing && e.Review != nil {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// reviewPass reads the threads of every reviewing ticket, before the poll's search.
// shortcut: every open merge request is read at every poll (two GETs each); bound the pass and
// rotate it if a listener ever keeps hundreds of merge requests open.
func (r *listenRunner) reviewPass() error {
	for _, key := range r.reviewing() {
		if r.halted() {
			return nil
		}
		if err := r.reviewOne(key); err != nil {
			return listenFatal{err}
		}
	}
	return nil
}

func (r *listenRunner) reviewOne(key string) error {
	e := r.entryOf(key)
	w := *e.Review
	if r.lc.Review == nil || r.pipelines == nil || r.notes == nil {
		return r.endReview(key, "listener.review is off")
	}
	// What a round still owes the merge request, after a restart.
	if err := r.postNotes(key); err != nil {
		return err
	}
	mr, err := r.pipelines.MergeRequest(r.ctx, w.Project, w.IID)
	if err != nil {
		r.gitlabProblem(key, err)
		return nil
	}
	if mr.State != domain.MRStateOpened {
		return r.endReview(key, "the merge request is "+mr.State)
	}
	discussions, err := r.pipelines.Discussions(r.ctx, w.Project, w.IID)
	if err != nil {
		r.gitlabProblem(key, err)
		return nil
	}
	var threads []domain.Discussion
	for _, d := range listener.ReviewThreads(discussions, w.Seen, r.botUser, r.lc.Review.Denied) {
		last := d.Notes[len(d.Notes)-1]
		ok, err := r.mayAsk(w.Project, last)
		if err != nil {
			r.gitlabProblem(key, err)
			return nil
		}
		if ok {
			threads = append(threads, d)
		}
	}
	switch {
	case len(threads) == 0 || !listener.ReviewSettled(threads, r.now(), r.lc.Review.Settle):
		return nil
	case w.Rounds >= r.lc.Review.MaxRounds:
		if err := r.update(key, func(e *listener.Entry) {
			e.Review.Notes = []listener.NoteWrite{{Text: listener.ReviewLimit(r.lc.Review.MaxRounds)}}
		}); err != nil {
			return err
		}
		if err := r.postNotes(key); err != nil {
			return err
		}
		return r.endReview(key, "its review runs are spent")
	}
	return r.startRound(key, threads)
}

// adoptReviews is called once at start, with listener.review on: it finds the tickets that were
// done with their merge request open when the listener's state was lost (an empty volume after a
// restart). A ticket in the done status, with the queue's label and a queue reporter, the service
// and project its labels name (without a project label and with a single gitlab.allowed_groups
// group, <group>/<service>, as a run's checkout) and no entry goes on reviewing with the newest
// open merge request the listener's user opened that names it (listener.TicketMR). Its threads are read from the
// start (Seen 0): an unresolved one whose newest note is a Developer's is answered by the next
// pass, one the listener answered last is not. A failure is a log line; the ticket is not adopted.
func (r *listenRunner) adoptReviews() error {
	done := r.lc.Transitions.Done
	if r.lc.Review == nil || r.pipelines == nil || r.notes == nil || done == "" {
		return nil
	}
	q := r.lc.Query
	heads, err := r.jira.Search(r.ctx, jira.BuildJQL(q.Projects, q.Label, []string{done}, q.Reporters), maxListenIssues)
	if err != nil {
		r.isAuth(err)
		r.logf("cannot look for the tickets in %s whose merge requests are reviewed: %s", done, firstLineOf(err.Error()))
		return nil
	}
	for _, h := range heads {
		if r.halted() {
			return nil
		}
		// The search is a filter, not a boundary: the queue's rules are checked again in Go.
		jp, _, _ := strings.Cut(h.Key, "-")
		if _, known := r.entry(h.Key); known || !strings.EqualFold(h.Status, done) || !slices.Contains(h.Labels, q.Label) ||
			!slices.Contains(q.Reporters, h.Reporter) || !slices.ContainsFunc(q.Projects, func(p string) bool { return strings.EqualFold(p, jp) }) {
			continue
		}
		service := r.serviceOf(h)
		project, err := listener.Project(h.Labels, r.lc.Labels.ProjectPrefix)
		if project == "" && err == nil {
			project = listener.DefaultProject(service, r.checkout.allowedGroups)
		}
		if service == "" || project == "" || err != nil {
			continue
		}
		mrs, err := r.pipelines.OpenMergeRequests(r.ctx, project, r.botUser, h.Key)
		if err != nil {
			r.gitlabProblem(h.Key, err)
			continue
		}
		mr, ok := listener.TicketMR(h.Key, mrs)
		if !ok {
			continue
		}
		if err := r.update(h.Key, func(e *listener.Entry) {
			*e = listener.Entry{Attempts: 1, Service: service, Status: done, Phase: listener.PhaseReviewing,
				Outcome: listener.ResultDone, Review: &listener.ReviewWatch{Project: project, IID: mr.IID}}
		}); err != nil {
			return err
		}
		r.logf("%s is in %s with !%d open: its review threads are read", h.Key, done, mr.IID)
	}
	return nil
}

// mayAsk reports whether the author of note may start a run: a member of the project with the
// Developer role or above. The answer is remembered while the listener lives; a note that is
// refused is logged once.
func (r *listenRunner) mayAsk(project string, note domain.Note) (bool, error) {
	id := fmt.Sprintf("%s/%d", project, note.AuthorID)
	level, ok := r.roles[id]
	if !ok {
		var err error
		if level, err = r.pipelines.AccessLevel(r.ctx, project, note.AuthorID); err != nil {
			return false, err
		}
		if r.roles == nil {
			r.roles = map[string]int{}
		}
		r.roles[id] = level
	}
	if level >= gitlab.DeveloperAccess {
		return true, nil
	}
	if !r.ignored[note.ID] {
		if r.ignored == nil {
			r.ignored = map[int]bool{}
		}
		r.ignored[note.ID] = true
		r.logf("a note of %s on %s is not acted on: not a Developer of the project", note.Author, project)
	}
	return false, nil
}

// endReview ends the reviewing: the entry is finished, as it would have been without listener.review.
func (r *listenRunner) endReview(key, why string) error {
	r.logf("%s: its merge request is no longer reviewed: %s", key, why)
	return r.update(key, func(e *listener.Entry) { e.Phase = listener.PhaseFinished })
}

// postNotes sends the notes of the last round that were not sent, each with its intent saved
// first: a note that may have reached GitLab is never sent again. A failure is a log line.
func (r *listenRunner) postNotes(key string) error {
	e := r.entryOf(key)
	if e.Review == nil || r.notes == nil {
		return nil
	}
	for i, n := range e.Review.Notes {
		if n.State != "" {
			continue
		}
		if err := r.update(key, func(e *listener.Entry) { e.Review.Notes[i].State = listener.WriteIntent }); err != nil {
			return err
		}
		var err error
		if n.Thread != "" {
			err = r.notes.Reply(r.bg, e.Review.Project, e.Review.IID, n.Thread, n.Text)
		} else {
			err = r.notes.Thread(r.bg, e.Review.Project, e.Review.IID, n.Text)
		}
		if err != nil {
			var ge *apperr.GitLabError
			if errors.As(err, &ge) && ge.Kind == apperr.GitLabAuth {
				r.setStop(&apperr.ConfigError{Msg: "GitLab refused gitlab.token_env: " + firstLineOf(err.Error())})
				return nil
			}
			r.logf("%s: cannot write to its merge request, and the note is not repeated: %s", key, firstLineOf(err.Error()))
			continue
		}
		if err := r.update(key, func(e *listener.Entry) { e.Review.Notes[i].State = listener.WriteDone }); err != nil {
			return err
		}
	}
	return nil
}

// startRound starts a review run (SPEC §6): an update run of revise on the merge request, whose
// requirement is Go's sentence and the threads. It takes a slot and the service like any run;
// without one free the threads wait for a later pass.
func (r *listenRunner) startRound(key string, threads []domain.Discussion) error {
	e := r.entryOf(key)
	w := *e.Review
	if !r.slotFree() || !r.canStart(e.Service) {
		return nil
	}
	text, taken := listener.ReviewRequirement(threads)
	threads = threads[:min(taken, len(threads))]
	last := threads[len(threads)-1]
	upto := last.Notes[len(last.Notes)-1].ID
	ids := make([]string, len(threads))
	for i, d := range threads {
		ids[i] = d.ID
	}
	round := w.Rounds + 1
	if err := r.update(key, func(e *listener.Entry) {
		e.Phase, e.StartedAt, e.Interrupted = listener.PhaseRunning, r.now().UTC(), false
		// The run is found again by the merge request it revises (findRun), not by an id.
		e.RunID, e.RunDir, e.Pipeline = "", "", nil
		e.Review.Rounds, e.Review.Upto, e.Review.Threads, e.Review.Notes = round, upto, ids, nil
	}); err != nil {
		return err
	}
	req := reviseRequest{
		Target: gitlab.MergeRequestURL(r.gitlabBase, w.Project, w.IID), Requirement: text,
		Criteria: listener.ReviewCriteria(threads), review: true, reviewThreads: len(threads),
		gitlab: r.cfg.GitLab, client: r.reviseClient,
	}
	r.logf("%s: %d review thread(s) on !%d; review run %d of %d in %s", key, len(threads), w.IID, round, r.lc.Review.MaxRounds, e.Service)
	r.startRun(key, e.Service, func() error {
		// After a restart on an empty volume the service has no checkout: it is cloned first. One
		// that exists is used as it is, as the run that opened the merge request left it.
		dir := filepath.Join(r.servicesDir, e.Service)
		_, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			_, err = r.checkout.prepare(r.ctx, e.Service, w.Project)
		}
		configPath := ""
		if err == nil {
			configPath, err = r.configFor(dir)
		}
		switch {
		case err != nil && r.stopping():
			return r.giveRoundBack(key, r.entryOf(key))
		case err != nil:
			return r.endRound(key, listener.ReviewNotDelivered(r.scrubText(firstLineOf(err.Error()))), false, nil)
		}
		out, logPath, closeLog := r.runLog(key, e.Attempts+round)
		defer closeLog()
		if logPath != "" {
			r.logf("%s: its output goes to %s", key, logPath)
		}
		return r.execute(key, dir, false, func(ctx context.Context) error {
			return runTask(ctx, dir, configPath, "", "", "", nil, &req, nil, false, "", domain.ModeAuto,
				r.claudeAuth, r.codexAuth, false, strings.NewReader(""), plainWriter{out}, out)
		})
	})
	return nil
}

// endRound closes the round in progress: its notes are answered (Seen), the ticket goes back to
// reviewing, and the notes are sent. text is one note for the whole round: a reply when the round
// took one thread, else a new thread. With perThread it is a reply in each thread the round took.
// objections, by thread number (1-based), are replies of their own in the threads they dispute, and
// then text is a reply in each of the others (SPEC §6.1).
func (r *listenRunner) endRound(key, text string, perThread bool, objections map[int]string) error {
	if err := r.update(key, func(e *listener.Entry) {
		w := e.Review
		var notes []listener.NoteWrite
		switch {
		case perThread || len(w.Threads) == 1 || len(objections) > 0:
			for i, id := range w.Threads {
				t := text
				if o, ok := objections[i+1]; ok {
					t = listener.ReviewObjection(o)
				}
				notes = append(notes, listener.NoteWrite{Thread: id, Text: t})
			}
		default:
			notes = []listener.NoteWrite{{Text: text}}
		}
		w.Seen, w.Upto, w.Threads, w.Notes = max(w.Seen, w.Upto), 0, nil, notes
		e.Phase, e.Interrupted = listener.PhaseReviewing, false
	}); err != nil {
		return err
	}
	return r.postNotes(key)
}

// afterReview is afterRun for a review run. A push that updated the merge request is answered in
// each thread, a thread the investigation disputed with its objection, and with listener.pipeline
// the new commit's pipeline is waited for; a run that disputed every thread answers each with its
// objection; a run that
// stopped on an unclear task asks its questions in the merge request; a provider outage gives the
// round back; anything else is said in the merge request. A review run is not one of the ticket's
// attempts: listener.review.max_rounds is its limit.
func (r *listenRunner) afterReview(key string, e listener.Entry, run *domain.Run, line runResult) error {
	e.Interrupted = false
	w := e.Review
	reason := line.FailureReason
	if reason == "" && run != nil {
		reason = run.FailureReason
	}
	switch {
	case run != nil && run.Status == domain.RunCompleted && run.MR != nil && run.MR.State == domain.MRUpdated:
		if err := r.setEntry(key, e); err != nil {
			return err
		}
		r.logf("%s: the change for the review was pushed to !%d", key, w.IID)
		if err := r.endRound(key, listener.ReviewAddressed(run.Commit), true, r.objections(e.Service, run)); err != nil {
			return err
		}
		if r.lc.Pipeline != nil {
			return r.startWatch(key, r.entryOf(key), w.Project, w.IID)
		}
		return nil
	case line.FailureKind == listener.FailureKindAuth:
		e.Interrupted = true
		if err := r.setEntry(key, e); err != nil {
			return err
		}
		r.setStop(&apperr.ConfigError{Msg: fmt.Sprintf("the review run of %s failed on a credential: %s", key, firstLineOf(firstNonEmpty(line.Error, reason)))})
		return nil
	case line.ExitCode == listener.ExitCancelled:
		e.Interrupted = true
		return r.setEntry(key, e)
	case line.ExitCode == listener.ExitProvider:
		r.logf("%s: the review run failed on its provider; the threads are read again", key)
		return r.giveRoundBack(key, e)
	}
	if err := r.setEntry(key, e); err != nil {
		return err
	}
	if reason == domain.FailureTaskNeedsInput {
		return r.endRound(key, listener.ReviewQuestions(r.openPoints(run)), false, nil)
	}
	// A disputed thread is answered with its objection whatever became of the others: a run that
	// disputed them all (task disputed) has nothing else to say.
	reason = firstLineOf(firstNonEmpty(reason, line.Error, "it ended without a push"))
	if len(reason) > 300 {
		reason = strings.ToValidUTF8(reason[:300], "")
	}
	return r.endRound(key, listener.ReviewNotDelivered(r.scrubText(reason)), false, r.objections(e.Service, run))
}

// objections are the objections of the run's last investigation by thread number, scrubbed; nil
// when it has none or its artifact cannot be read (each thread then gets the round's note).
func (r *listenRunner) objections(service string, run *domain.Run) map[int]string {
	if run == nil {
		return nil
	}
	for i := len(run.Executions) - 1; i >= 0; i-- {
		x := run.Executions[i]
		if x.Action != domain.ActionInvestigate {
			continue
		}
		if !filepath.IsLocal(x.ArtifactPath) {
			return nil
		}
		dir := persistence.NewStore(filepath.Join(r.servicesDir, service, runsBaseDir)).RunDir(run.ID)
		data, err := os.ReadFile(filepath.Join(dir, x.ArtifactPath))
		var a domain.InvestigationArtifact
		if err != nil || json.Unmarshal(data, &a) != nil {
			r.logf("cannot read the objections of run %s: %v", run.ID, err)
			return nil
		}
		if len(a.Objections) == 0 {
			return nil
		}
		out := map[int]string{}
		for _, o := range a.Objections {
			out[o.Thread] = r.scrubText(o.Text)
		}
		return out
	}
	return nil
}

// giveRoundBack undoes a round whose run never judged the threads: they are read again.
func (r *listenRunner) giveRoundBack(key string, e listener.Entry) error {
	w := e.Review
	w.Rounds, w.Upto, w.Threads = max(0, w.Rounds-1), 0, nil
	e.Phase, e.Interrupted = listener.PhaseReviewing, false
	return r.setEntry(key, e)
}

// endRoundWatch ends the pipeline watch that followed a review run's push: the ticket goes back to
// reviewing, and a pipeline that stayed red is said in the merge request.
func (r *listenRunner) endRoundWatch(key string, result listener.Result, note string, jobs []domain.PipelineJob) error {
	e := r.entryOf(key)
	w := *e.Pipeline
	text := ""
	if result != listener.ResultDone {
		lines := make([]listener.JobLine, len(jobs))
		for i, j := range jobs {
			lines[i] = listener.JobLine{Job: j, URL: gitlab.JobURL(r.gitlabBase, w.Project, j.ID)}
		}
		text = listener.ReviewPipelineRed(note, lines)
	}
	return r.endRoundWatchNote(key, result, text)
}

// endRoundWatchNote ends the watch of a review round with text as the note in the merge request (""
// for none): the pipeline's, or its acceptance check's verdict (specs/acceptance/SPEC.md Q2), whose
// fix runs belong to the round. The ticket goes back to reviewing.
func (r *listenRunner) endRoundWatchNote(key string, result listener.Result, text string) error {
	r.forgetCheckTail(key)
	if err := r.update(key, func(e *listener.Entry) {
		e.Phase, e.Pipeline, e.Interrupted = listener.PhaseReviewing, nil, false
		if e.Acceptance != nil && e.Acceptance.Fixing {
			a := *e.Acceptance
			a.Fixing = false
			e.Acceptance = &a
		}
		if text != "" {
			e.Review.Notes = []listener.NoteWrite{{Text: text}}
		}
	}); err != nil {
		return err
	}
	r.logf("%s: the pipeline after its review run ended %s", key, result)
	return r.postNotes(key)
}
