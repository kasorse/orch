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

`go test ./...` requires no network access, no Jev key and no real `claude`/`codex`/`gemini`
installs: the `test/integration` suite uses fake executables installed on a scoped `PATH` and
a fake Jev served by `httptest`.

The live security suite checks that `claude` actually enforces each authority — every
refusal paired with a control showing the same harness sees the action when it is allowed.
It makes about a dozen small real calls (model `haiku`, override with
`ORCH_SECURITY_MODEL`) and needs network; its bwrap test skips where bwrap cannot sandbox:

```
go test -tags security ./test/security/...
```
