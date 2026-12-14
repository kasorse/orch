# Developing the orchestrator

## Testing

```
go build ./...
go vet ./...
go test ./...
gofmt -l .   # should print nothing
```

The benchmark in `bench/` is a separate Go module, which the root `go test ./...` does not
include: test it with `cd bench && go test ./...`. `scripts/check.sh` runs the four gates in
the root module only. What `bench/` is and how to run it: [`bench/README.md`](../bench/README.md).

`go test ./...` requires no network access, no Jev key and no real `claude`/`codex`/`agy`
installs: the `test/integration` suite uses fake executables installed on a scoped `PATH` and
a fake Jev served by `httptest`.

The live security suite checks that `claude` actually enforces each authority — every
refusal paired with a control showing the same harness sees the action when it is allowed.
It makes about a dozen small real calls (model `haiku`, override with
`ORCH_SECURITY_MODEL`) and needs network; its bwrap test skips where bwrap cannot sandbox:

```
go test -tags security ./test/security/...
```

The same suite checks `agy` (antigravity, `test/security/antigravity_test.go`): every fact of
`specs/antigravity/SPEC.md` §2 against the real CLI, through the adapter's `Execute` - each
authority against a shell, a URL fetch (a sentinel on a local `httptest` page), a write, a read,
a subagent and a web search; planted `.agents/hooks.json` and `.agents/mcp_config.json`; the
expanded read deny list; `$HOME` outside the repository; the `orch-*` temporary entries; MCP
allow rules; an unknown model and the version range. It needs `agy` on `PATH` and signed in
(`agy login`; it skips otherwise), makes about forty small calls on `gemini-4-neon-low`
(override with `ORCH_SECURITY_ANTIGRAVITY_MODEL`) and needs network:

```
go test -tags security ./test/security/ -run Antigravity
```
