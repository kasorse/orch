package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/provider"
	"github.com/kasorse/orch/internal/provider/anthropic"
	"github.com/kasorse/orch/internal/testexec"
)

// chain is what the fail-fast chain (MVP.md §7) builds, step by step: the inputs every step
// reads and what loadAndValidateConfig returns. The doctor walks the same steps (MVP.md §55.1).
type chain struct {
	configPath, claudeAuthFlag, codexAuthFlag string
	registry                                  *provider.Registry
	executor                                  execution.ProcessExecutor
	depOpts                                   func(config.Config) config.DependencyOptions
	// unverified is told about a provider CLI outside its verified range that
	// security.allow_unverified_cli lets run.
	unverified func(id, version, verifiedRange string)

	cfg                   config.Config
	org                   config.OrgSource
	auth                  domain.ClaudeAuth
	codexAuth             domain.CodexAuth
	codexConfigured       bool
	envLine               string
	notices, codexNotices []string
	clis                  map[string]domain.ProviderCLI
}

// check is one named step. needs names the earlier steps without which it means nothing: the
// doctor skips it when one of them failed or was skipped. applies, when set, is asked first: a
// step that does not apply to this config prints nothing, not even a skip.
type check struct {
	name    string
	needs   []string
	applies func(c *chain) bool
	run     func(ctx context.Context, c *chain) (checkOutcome, error)
}

// checkOutcome is what a step that passed tells the doctor: the text of its line (more lines
// after a newline) and its warnings. hidden is a step that does not apply to this config.
type checkOutcome struct {
	text   string
	warns  []string
	hidden bool
}

// checkResult is one walked step: its outcome, its error, or the failed step it was skipped for.
type checkResult struct {
	name      string
	outcome   checkOutcome
	err       error
	skippedBy string
}

// walkChecks runs the steps in order. With stopAtFirst (every command but the doctor) the first
// failure returns at once and nothing after it runs - the fail-fast chain. Without it a failure
// is recorded, the steps that need it are skipped, and the rest go on; the error is the first
// failure.
func walkChecks(ctx context.Context, c *chain, checks []check, stopAtFirst bool) ([]checkResult, error) {
	// down maps a failed or skipped step to the failed step at its root.
	down := map[string]string{}
	var results []checkResult
	var first error
	for _, ch := range checks {
		if ch.applies != nil && !ch.applies(c) {
			results = append(results, checkResult{name: ch.name, outcome: checkOutcome{hidden: true}})
			continue
		}
		if root := rootFailure(ch.needs, down); root != "" {
			down[ch.name] = root
			results = append(results, checkResult{name: ch.name, skippedBy: root})
			continue
		}
		out, err := ch.run(ctx, c)
		results = append(results, checkResult{name: ch.name, outcome: out, err: err})
		if err == nil {
			continue
		}
		if stopAtFirst {
			return results, err
		}
		down[ch.name] = ch.name
		if first == nil {
			first = err
		}
	}
	return results, first
}

func rootFailure(needs []string, down map[string]string) string {
	for _, n := range needs {
		if root, ok := down[n]; ok {
			return root
		}
	}
	return ""
}

// configChecks is the fail-fast chain of MVP.md §7, in its order: Load and Validate (then the
// credential variables are registered to scrub, so no process below inherits one) ->
// ValidateDependencies -> the credential modes -> the sandbox probe -> ValidateAuthorities ->
// each routed CLI's --version, the last because it is the one step that runs a provider's
// program. The registry is only asked what its adapters can enforce; constructing it makes no
// calls.
func configChecks() []check {
	return []check{
		{name: "config", run: checkConfig},
		{name: "dependencies", needs: []string{"config"}, run: checkDependencies},
		{name: "auth", needs: []string{"config"}, run: checkAuth},
		{name: "sandbox", needs: []string{"config"}, run: checkSandbox},
		{name: "authorities", needs: []string{"config"}, run: checkAuthorities},
		{name: "provider CLIs", needs: []string{"dependencies", "auth"}, run: checkCLIs},
	}
}

func checkConfig(_ context.Context, c *chain) (checkOutcome, error) {
	// The org layer is merged inside the Load step (specs/governance/SPEC.md §6.3), so every
	// check below sees the merged config.
	if _, err := os.Stat(c.configPath); errors.Is(err, fs.ErrNotExist) {
		return checkOutcome{}, &apperr.ConfigError{Msg: fmt.Sprintf("failed to read config file %q: it does not exist; `orchestrator init` writes one for the repository it runs in", c.configPath)}
	}
	orgPath, _ := config.FindOrgConfig(orgConfigEtcPath, os.Getenv)
	cfg, org, err := config.LoadLayered(c.configPath, orgPath)
	if err != nil {
		return checkOutcome{}, err
	}
	if err := config.Validate(cfg); err != nil {
		return checkOutcome{}, err
	}
	c.cfg, c.org = cfg, org
	// From here on no child process - the sandbox probe included - inherits a variable
	// the config names as a credential (specs/jira/SPEC.md §12).
	execution.ScrubCredentials(cfg.CredentialEnvNames()...)
	// What the test command may inherit beyond the default allowlist (test.env_pass).
	execution.AllowTestEnv(cfg.Test.EnvPass...)
	// A provider on the API transport gets its HTTP client before anything asks the registry
	// (specs/api-transport/SPEC.md §3): the cost check below already needs its prices.
	registerAPIClients(c.registry, cfg)

	lines := []string{c.configPath}
	if org.Path != "" {
		lines[0] += ", org config: " + org.Path
	} else {
		lines[0] += ", org config: none"
	}
	if cfg.Listener != nil {
		lines = append(lines, fmt.Sprintf("listener: %s every %s, services in %s",
			strings.Join(cfg.Listener.Query.Projects, ", "), cfg.Listener.PollInterval, cfg.Listener.ServicesDir))
	}
	if cfg.GitLab != nil {
		lines = append(lines, fmt.Sprintf("gitlab: %s, clones from %s", cfg.GitLab.BaseURL,
			strings.Join(cfg.GitLab.AllowedGroups, ", ")))
	}
	return checkOutcome{text: strings.Join(lines, "\n")}, nil
}

func checkDependencies(_ context.Context, c *chain) (checkOutcome, error) {
	opts := c.depOpts(c.cfg)
	opts.Cost = c.registry
	if err := config.ValidateDependencies(c.cfg, config.ExecDependencyChecker{}, opts); err != nil {
		return checkOutcome{}, err
	}
	return checkOutcome{text: "the executables and variables the config names are there"}, nil
}

// checkAuth decides the credential mode of the claude CLI (specs/claude-auth/SPEC.md §4), and
// of codex when it is configured, so a bad api setup stops everything before any call. The
// key itself is not read here. The adapter learns the mode before anything runs claude - the
// version probe included, which gets the same environment as a call (SPEC §7).
func checkAuth(_ context.Context, c *chain) (checkOutcome, error) {
	cfg := c.cfg
	auth, notices, err := config.ResolveClaudeAuth(cfg, c.claudeAuthFlag, os.LookupEnv)
	if err != nil {
		return checkOutcome{}, err
	}
	c.auth = auth
	c.codexConfigured = c.codexAuthFlag != "" || cfg.Providers.Codex.Auth != "" || cfg.Providers.Codex.APIKeyEnv != "" || slices.Contains(config.ProvidersInUse(cfg), string(provider.Codex))
	if c.codexConfigured {
		c.codexAuth, c.codexNotices, err = config.ResolveCodexAuth(cfg, c.codexAuthFlag, os.LookupEnv)
		if err != nil {
			return checkOutcome{}, err
		}
	}
	apiEnv := cfg.Providers.Claude.APIEnv
	ignored, err := applyClaudeAuth(c.registry, auth, apiEnv, os.LookupEnv)
	if err != nil {
		return checkOutcome{}, err
	}
	if cfg.Providers.Claude.UsesAPI() {
		notices = append(notices, "claude calls go to the Messages API at "+apiHost(cfg.Providers.Claude.BaseURL, anthropic.DefaultBaseURL)+" (transport: api)")
	} else {
		var envNotices []string
		c.envLine, envNotices = claudeEnvReport(&c.auth, apiEnv, ignored, os.LookupEnv)
		notices = append(notices, envNotices...)
	}
	if c.codexConfigured {
		if err := applyCodexAuth(c.registry, c.codexAuth, os.LookupEnv); err != nil {
			return checkOutcome{}, err
		}
	}
	c.notices = append(notices, registerSkills(c.registry, cfg, os.UserHomeDir)...)

	lines := []string{c.auth.Line()}
	if c.envLine != "" {
		lines = append(lines, c.envLine)
	}
	if c.codexConfigured {
		lines = append(lines, c.codexAuth.Line())
	}
	return checkOutcome{text: strings.Join(lines, "\n"), warns: append(slices.Clone(c.notices), c.codexNotices...)}, nil
}

// checkSandbox: a host that cannot sandbox (e.g. AppArmor blocking bwrap's user namespaces)
// must fail here, not at the first test step after the AI calls.
func checkSandbox(ctx context.Context, c *chain) (checkOutcome, error) {
	if !c.cfg.Test.Sandboxed() {
		return checkOutcome{text: "test.sandbox: none", warns: []string{
			"the test command runs unsandboxed: the code under test, which a model wrote, reaches the network, $HOME and your files"}}, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, sandboxProbeTimeout)
	defer cancel()
	if err := testexec.Probe(probeCtx, c.executor); err != nil {
		return checkOutcome{}, err
	}
	return checkOutcome{text: "bwrap can create the test sandbox"}, nil
}

// checkAuthorities: authority does not depend on the run mode (specs/permissions/SPEC.md §5.2),
// so this single check, before the mode is even known, is complete.
func checkAuthorities(_ context.Context, c *chain) (checkOutcome, error) {
	if err := config.ValidateAuthorities(c.cfg, c.registry); err != nil {
		return checkOutcome{}, err
	}
	return checkOutcome{text: "every route's provider enforces its authority"}, nil
}

// checkCLIs runs each routed CLI once (--version), which is not an AI call, and only after
// everything that needs no process at all.
func checkCLIs(ctx context.Context, c *chain) (checkOutcome, error) {
	var warns []string
	clis, err := checkProviderCLIs(ctx, c.cfg, c.registry, func(id, version, verifiedRange string) {
		warns = append(warns, fmt.Sprintf("%s %s is outside the verified range %s (security.allow_unverified_cli)", id, version, verifiedRange))
		if c.unverified != nil {
			c.unverified(id, version, verifiedRange)
		}
	})
	if err != nil {
		return checkOutcome{}, err
	}
	c.clis = clis
	var lines []string
	for _, id := range config.ProvidersInUse(c.cfg) {
		cli, ok := clis[id]
		switch {
		case ok && cli.Transport == domain.TransportAPI:
			lines = append(lines, fmt.Sprintf("%s: transport api, %s serves every routed model", id, cli.Endpoint))
		case ok:
			lines = append(lines, fmt.Sprintf("%s %s (verified range %s)", id, cli.Version, providerCLIRange(c.registry, id)))
		}
	}
	if len(lines) == 0 {
		return checkOutcome{hidden: true}, nil
	}
	return checkOutcome{text: strings.Join(lines, "\n"), warns: warns}, nil
}
