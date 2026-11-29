---
id: RL01
depends_on: []
---
# RL01 — `internal/gitlab`: threads, a member's role, the token's record; `internal/gitlabnote`

**Size** M

## Goal

SPEC §2, §3: the reads the loop needs, validated, and the one write.

## Files

- `internal/domain/mergerequest.go`: `Discussion`, `Note`.
- `internal/gitlab/review.go` (new): `Discussions`, `AccessLevel`, `TokenSelf`; `CheckReadOnly` uses `TokenSelf`.
- `internal/gitlabnote/` (new): `Reply`, `Thread`.
- Tests of both; `internal/gitlab` still sends only GET.

## Acceptance

- A project outside `gitlab.allowed_groups` causes no request, read or write.
- A note is sent once; an error never holds the token.
- `scripts/check.sh` passes.

## As built (2026-11-29)

- As planned. Pagination is by page number (`page=N`, a page under 100 entries is the last), not by
  the `Link` header: the existing helper is bound to the groups API.
- `internal/gitlabnote` imports `internal/gitlab` for `Allowed` and `ValidDiscussionID`, so the two
  checks exist once.
- A thread id is accepted as 8..64 hex digits, not exactly 40: the documentation shows 40 and
  promises nothing.
