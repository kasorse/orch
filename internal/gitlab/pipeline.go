package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
)

const (
	// TraceTail is how much of a job's log JobTrace keeps: its end.
	TraceTail = 64 << 10
	// maxFailedJobs is one page of failed jobs; a pipeline with more is read no further.
	maxFailedJobs = 100
)

var (
	// statusPattern is a status or failure reason word as GitLab writes them.
	statusPattern = regexp.MustCompile(`^[a-z_]{1,40}$`)
	// jobNamePattern is a job or stage name that may be shown and put in a prompt.
	jobNamePattern = regexp.MustCompile(`^[\w .:/+-]{1,255}$`)
	// tracePattern matches what a runner writes for a terminal: ANSI escapes and section markers.
	tracePattern = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]|section_(start|end):[0-9]+:[A-Za-z0-9_.\[\]=,-]*`)
)

// FailedJobs lists the failed jobs of one pipeline of project (specs/pipeline-loop/SPEC.md §2),
// retried ones left out, at most 100.
func (c *Client) FailedJobs(ctx context.Context, project string, pipelineID int) ([]domain.PipelineJob, error) {
	what := fmt.Sprintf("the failed jobs of pipeline %d of %s", pipelineID, project)
	if err := c.checkProject(project, what); err != nil {
		return nil, err
	}
	q := url.Values{"scope[]": {"failed"}, "per_page": {strconv.Itoa(maxFailedJobs)}}
	raw, gerr := c.get(ctx, apiPath+"/projects/"+url.PathEscape(project)+"/pipelines/"+strconv.Itoa(pipelineID)+"/jobs?"+q.Encode(), what)
	if gerr != nil {
		return nil, gerr
	}
	var list []struct {
		ID            *int    `json:"id"`
		Name          string  `json:"name"`
		Stage         string  `json:"stage"`
		Status        string  `json:"status"`
		AllowFailure  bool    `json:"allow_failure"`
		FailureReason *string `json:"failure_reason"`
	}
	if err := json.Unmarshal(raw, &list); err != nil || list == nil || len(list) > maxFailedJobs {
		return nil, c.fail(what, apperr.GitLabInvalidResponse, http.StatusOK, "not a list of jobs", "", nil)
	}
	out := make([]domain.PipelineJob, 0, len(list))
	for i, w := range list {
		if w.ID == nil || *w.ID <= 0 || w.Status != "failed" {
			return nil, c.fail(what, apperr.GitLabInvalidResponse, http.StatusOK, fmt.Sprintf("job %d of the list has no id or is not failed", i), "", nil)
		}
		j := domain.PipelineJob{ID: *w.ID, Name: "job " + strconv.Itoa(*w.ID), AllowFailure: w.AllowFailure}
		if jobNamePattern.MatchString(w.Name) {
			j.Name = w.Name
		}
		if jobNamePattern.MatchString(w.Stage) {
			j.Stage = w.Stage
		}
		if w.FailureReason != nil && statusPattern.MatchString(*w.FailureReason) {
			j.FailureReason = *w.FailureReason
		}
		out = append(out, j)
	}
	return out, nil
}

// JobURL is the page of one job of project.
func JobURL(baseURL, project string, jobID int) string {
	return strings.TrimRight(baseURL, "/") + "/" + project + "/-/jobs/" + strconv.Itoa(jobID)
}

// JobTrace reads the end of one job's log: at most TraceTail bytes, starting at a line, valid
// UTF-8, without terminal escapes. It is the output of code the pipeline ran: untrusted data.
func (c *Client) JobTrace(ctx context.Context, project string, jobID int) (string, error) {
	what := fmt.Sprintf("the log of job %d of %s", jobID, project)
	if err := c.checkProject(project, what); err != nil {
		return "", err
	}
	raw, _, gerr := c.getWithHeader(ctx, apiPath+"/projects/"+url.PathEscape(project)+"/jobs/"+strconv.Itoa(jobID)+"/trace", what, TraceTail)
	if gerr != nil {
		return "", gerr
	}
	return cleanTrace(raw, len(raw) == TraceTail), nil
}

// readTail reads r to its end and returns its last n bytes.
func readTail(r io.Reader, n int) ([]byte, error) {
	buf := make([]byte, 0, 2*n)
	chunk := make([]byte, 32<<10)
	for {
		m, err := r.Read(chunk)
		buf = append(buf, chunk[:m]...)
		if len(buf) > n {
			buf = append(buf[:0], buf[len(buf)-n:]...)
		}
		if err == io.EOF {
			return buf, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// cleanTrace makes a log's tail text: no escapes or section markers, \n line ends, no other
// control character, and, when cut, starting at a line.
func cleanTrace(raw []byte, cut bool) string {
	s := strings.ToValidUTF8(string(raw), "�")
	s = tracePattern.ReplaceAllString(s, "")
	s = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(s)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if cut {
		if _, rest, ok := strings.Cut(s, "\n"); ok {
			s = rest
		}
	}
	return s
}
