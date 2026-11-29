// Package gitlabnote makes the one write the orchestrator sends to GitLab's API: a note on a merge
// request the listener opened (specs/review-loop/SPEC.md §3). Everything else is read by
// internal/gitlab, which only sends GET.
package gitlabnote

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/gitlab"
)

// MaxBody bounds one note.
const MaxBody = 16 << 10

const timeout = 30 * time.Second

// Client posts notes. A request is sent once and never retried: it may have reached GitLab.
type Client struct {
	base, tokenEnv, token, agent string
	groups                       []string
	http                         *http.Client
}

// New builds the client for the gitlab section; hc nil is a plain one. No redirect is followed.
func New(baseURL string, allowedGroups []string, tokenEnv, token, userAgent string, hc *http.Client) *Client {
	c := &http.Client{}
	if hc != nil {
		copied := *hc
		c = &copied
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: strings.TrimRight(baseURL, "/"), tokenEnv: tokenEnv, token: token, agent: userAgent, groups: allowedGroups, http: c}
}

// Reply adds a note to the thread discussion of merge request project!iid.
func (c *Client) Reply(ctx context.Context, project string, iid int, discussion, body string) error {
	if !gitlab.ValidDiscussionID(discussion) {
		return fmt.Errorf("%q is not a thread id; nothing was sent", discussion)
	}
	return c.post(ctx, project, iid, "/discussions/"+discussion+"/notes", body)
}

// Thread starts a new thread on merge request project!iid.
func (c *Client) Thread(ctx context.Context, project string, iid int, body string) error {
	return c.post(ctx, project, iid, "/discussions", body)
}

func (c *Client) post(ctx context.Context, project string, iid int, tail, body string) error {
	what := fmt.Sprintf("a note on %s!%d", project, iid)
	switch {
	case !gitlab.Allowed(c.groups, project):
		return fmt.Errorf("%s: the project is not under gitlab.allowed_groups; nothing was sent", what)
	case iid <= 0 || strings.TrimSpace(body) == "" || len(body) > MaxBody:
		return fmt.Errorf("%s: no merge request or no usable text; nothing was sent", what)
	}
	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	target := c.base + "/api/v4/projects/" + url.PathEscape(project) + "/merge_requests/" + strconv.Itoa(iid) + tail
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.agent)
	req.Header.Set("PRIVATE-TOKEN", c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %s", what, strings.ReplaceAll(err.Error(), c.token, "[redacted]"))
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	switch resp.StatusCode {
	case http.StatusCreated:
		return nil
	case http.StatusUnauthorized:
		return &apperr.GitLabError{What: what, Kind: apperr.GitLabAuth, StatusCode: resp.StatusCode, Detail: c.tokenEnv}
	}
	return fmt.Errorf("%s: GitLab answered %d", what, resp.StatusCode)
}
