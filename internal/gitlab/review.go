package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/domain"
)

// The threads of a merge request and who wrote them (specs/review-loop/SPEC.md §2): what the
// listener's review loop reads. A note's body is a person's text and is only ever task text.

const (
	discussionsPerPage = 100
	// maxDiscussionPages bounds one merge request's threads at 500.
	maxDiscussionPages = 5
	// MaxNoteBody bounds one note's body; a longer one is cut.
	MaxNoteBody = 4 << 10
	// DeveloperAccess is GitLab's access level of the Developer role.
	DeveloperAccess = 30
)

var (
	discussionIDPattern = regexp.MustCompile(`^[0-9a-f]{8,64}$`)
	usernamePattern     = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,255}$`)
)

// ValidDiscussionID reports whether s has the form of a thread's id.
func ValidDiscussionID(s string) bool { return discussionIDPattern.MatchString(s) }

// TokenRecord is what GitLab says of the token a request carries.
type TokenRecord struct {
	UserID int
	Scopes []string
	Usable bool // active and not revoked
}

// TokenSelf makes the one GET of the token's own record.
func (c *Client) TokenSelf(ctx context.Context) (TokenRecord, error) {
	const what = "the token's scopes"
	raw, gerr := c.get(ctx, apiPath+"/personal_access_tokens/self", what)
	if gerr != nil {
		return TokenRecord{}, gerr
	}
	var tok struct {
		Active  *bool    `json:"active"`
		Revoked *bool    `json:"revoked"`
		Scopes  []string `json:"scopes"`
		UserID  int      `json:"user_id"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.Active == nil || tok.Revoked == nil || tok.Scopes == nil {
		return TokenRecord{}, c.fail(what, apperr.GitLabInvalidResponse, http.StatusOK, "not a token record (active, revoked, scopes)", "", nil)
	}
	return TokenRecord{UserID: tok.UserID, Scopes: tok.Scopes, Usable: *tok.Active && !*tok.Revoked}, nil
}

// Discussions reads the resolvable threads of one merge request, oldest first, at most 500
// discussions read. Single comments and system notes are left out.
func (c *Client) Discussions(ctx context.Context, project string, iid int) ([]domain.Discussion, error) {
	what := fmt.Sprintf("the threads of %s!%d", project, iid)
	if err := c.checkProject(project, what); err != nil {
		return nil, err
	}
	type wireNote struct {
		ID     *int   `json:"id"`
		Body   string `json:"body"`
		Author struct {
			ID       int    `json:"id"`
			Username string `json:"username"`
		} `json:"author"`
		System     bool   `json:"system"`
		Resolvable bool   `json:"resolvable"`
		Resolved   bool   `json:"resolved"`
		CreatedAt  string `json:"created_at"`
		Position   *struct {
			NewPath string `json:"new_path"`
			OldPath string `json:"old_path"`
			NewLine int    `json:"new_line"`
			OldLine int    `json:"old_line"`
		} `json:"position"`
	}
	var out []domain.Discussion
	for page := 1; ; page++ {
		if page > maxDiscussionPages {
			return nil, c.fail(what, apperr.GitLabInvalidResponse, http.StatusOK, fmt.Sprintf("more than %d threads", maxDiscussionPages*discussionsPerPage), "", nil)
		}
		q := url.Values{"per_page": {strconv.Itoa(discussionsPerPage)}, "page": {strconv.Itoa(page)}}
		raw, gerr := c.get(ctx, apiPath+"/projects/"+url.PathEscape(project)+"/merge_requests/"+strconv.Itoa(iid)+"/discussions?"+q.Encode(), what)
		if gerr != nil {
			return nil, gerr
		}
		var list []struct {
			ID         string     `json:"id"`
			Individual bool       `json:"individual_note"`
			Notes      []wireNote `json:"notes"`
		}
		if err := json.Unmarshal(raw, &list); err != nil || list == nil || len(list) > discussionsPerPage {
			return nil, c.fail(what, apperr.GitLabInvalidResponse, http.StatusOK, "not a list of discussions", "", nil)
		}
		for i, w := range list {
			if w.Individual {
				continue
			}
			d := domain.Discussion{ID: w.ID, Resolved: true}
			resolvable := false
			for _, n := range w.Notes {
				if n.System {
					continue
				}
				at, err := time.Parse(time.RFC3339, n.CreatedAt)
				if n.ID == nil || *n.ID <= 0 || n.Author.ID <= 0 || !usernamePattern.MatchString(n.Author.Username) || err != nil {
					return nil, c.fail(what, apperr.GitLabInvalidResponse, http.StatusOK, fmt.Sprintf("a note of discussion %d of page %d has no id, author or date", i, page), "", nil)
				}
				if n.Resolvable {
					resolvable = true
					d.Resolved = d.Resolved && n.Resolved
				}
				note := domain.Note{ID: *n.ID, AuthorID: n.Author.ID, Author: n.Author.Username, Body: noteBody(n.Body), CreatedAt: at}
				if p := n.Position; p != nil {
					note.Path, note.Line = p.NewPath, p.NewLine
					if note.Line == 0 {
						note.Path, note.Line = p.OldPath, p.OldLine
					}
					if !plainText(note.Path, 1024) {
						note.Path, note.Line = "", 0
					}
				}
				d.Notes = append(d.Notes, note)
			}
			if !resolvable || len(d.Notes) == 0 {
				continue
			}
			// Note ids grow with time; the order of the answer is not promised.
			sort.Slice(d.Notes, func(a, b int) bool { return d.Notes[a].ID < d.Notes[b].ID })
			if !discussionIDPattern.MatchString(d.ID) {
				return nil, c.fail(what, apperr.GitLabInvalidResponse, http.StatusOK, fmt.Sprintf("discussion %d of page %d has no usable id", i, page), "", nil)
			}
			out = append(out, d)
		}
		if len(list) < discussionsPerPage {
			return out, nil
		}
	}
}

// noteBody is a note's text as task text: valid UTF-8, no control characters but the line break
// and the tab, at most MaxNoteBody bytes.
func noteBody(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			return r
		}
		if r == '\r' || r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if len(s) > MaxNoteBody {
		s = strings.ToValidUTF8(s[:MaxNoteBody], "") + " […]"
	}
	return strings.TrimSpace(s)
}

// AccessLevel is the access level of user in project, inherited membership included; 0 for a
// user who is not a member.
func (c *Client) AccessLevel(ctx context.Context, project string, userID int) (int, error) {
	what := fmt.Sprintf("the role of user %d in %s", userID, project)
	if err := c.checkProject(project, what); err != nil {
		return 0, err
	}
	raw, gerr := c.get(ctx, apiPath+"/projects/"+url.PathEscape(project)+"/members/all/"+strconv.Itoa(userID), what)
	if gerr != nil {
		if gerr.Kind == apperr.GitLabNotFound {
			return 0, nil
		}
		return 0, gerr
	}
	var m struct {
		ID    int  `json:"id"`
		Level *int `json:"access_level"`
	}
	if err := json.Unmarshal(raw, &m); err != nil || m.Level == nil || m.ID != userID {
		return 0, c.fail(what, apperr.GitLabInvalidResponse, http.StatusOK, "not a member record", "", errors.New("id or access_level missing"))
	}
	return *m.Level, nil
}
