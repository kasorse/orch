package app

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	"github.com/kasorse/orch/internal/config"
	"github.com/kasorse/orch/internal/domain"
	"github.com/kasorse/orch/internal/execution"
	"github.com/kasorse/orch/internal/provider"
	"github.com/kasorse/orch/internal/provider/anthropic"
	"github.com/kasorse/orch/internal/provider/antigravity"
	"github.com/kasorse/orch/internal/provider/claude"
	"github.com/kasorse/orch/internal/provider/codex"
	"github.com/kasorse/orch/internal/provider/httpapi"
	"github.com/kasorse/orch/internal/provider/openai"
	"github.com/kasorse/orch/internal/provider/tools"
)

// applyCodexAuth hands the resolved mode to the Codex adapter. In API mode the key is read
// from the configured environment variable here and is never placed in config, argv or run
// artifacts. A test registry without the concrete adapter remains usable.
func applyCodexAuth(registry *provider.Registry, auth domain.CodexAuth, lookup func(string) (string, bool)) error {
	client, err := registry.Resolve(string(provider.Codex))
	if err != nil {
		return nil
	}
	if api, ok := client.(*openai.Client); ok {
		// ResolveCodexAuth refused every mode but api for transport: api.
		key, err := apiKey(auth.KeyEnv, "codex", lookup)
		if err != nil {
			return err
		}
		api.SetKey(key)
		return nil
	}
	adapter, ok := client.(*codex.Client)
	if !ok {
		return nil
	}
	key := ""
	if auth.Mode == domain.CodexAuthAPI {
		raw, _ := lookup(auth.KeyEnv)
		key = strings.TrimSpace(raw)
		if key == "" {
			return apperr.NewConfigError(fmt.Sprintf("codex auth mode api: $%s is not set or empty", auth.KeyEnv), nil)
		}
	}
	adapter.SetAuth(auth.Mode, key)
	return nil
}

// applyClaudeAuth hands the resolved credential mode and providers.claude.api_env to the
// claude adapter, and in api mode the key, read here once from the variable the config names
// (specs/claude-auth/SPEC.md §12); it is never stored anywhere else. It returns the names of
// the variables the mode removes from claude's environment that are set: in api mode those
// that outrank the key, in login mode the api_env names (§17.4). A registry whose claude
// client is not the real adapter (a test double) has nothing to set.
func applyClaudeAuth(registry *provider.Registry, auth domain.ClaudeAuth, apiEnv map[string]string, lookup func(string) (string, bool)) ([]string, error) {
	client, err := registry.Resolve(string(provider.Claude))
	if err != nil {
		return nil, nil
	}
	if api, ok := client.(*anthropic.Client); ok {
		// ResolveClaudeAuth refused every mode but api for transport: api.
		key, err := apiKey(auth.KeyEnv, "claude", lookup)
		if err != nil {
			return nil, err
		}
		api.SetKey(key)
		return nil, nil
	}
	adapter, ok := client.(*claude.Client)
	if !ok {
		return nil, nil
	}
	key := ""
	if auth.Mode == domain.ClaudeAuthAPI {
		raw, _ := lookup(auth.KeyEnv)
		if key = strings.TrimSpace(raw); key == "" {
			return nil, apperr.NewConfigError(fmt.Sprintf("claude auth mode api: $%s is not set or empty", auth.KeyEnv), nil)
		}
	}
	adapter.SetAuth(auth.Mode, key, apiEnv)
	return adapter.IgnoredEnv(), nil
}

// baseURLVar is where the claude CLI sends its requests; in api mode, where the key goes.
const baseURLVar = "ANTHROPIC_BASE_URL"

// claudeEnvReport records providers.claude.api_env in auth (names only, specs/claude-auth/
// SPEC.md §17.5) and returns the console line for it in api mode ("" otherwise) and the
// notices about claude's environment: the variables the mode ignores (ignored, from
// applyClaudeAuth) and, in api mode, where ANTHROPIC_BASE_URL sends the key (§13 #12). No
// value is printed except the host of ANTHROPIC_BASE_URL.
func claudeEnvReport(auth *domain.ClaudeAuth, apiEnv map[string]string, ignored []string, lookup func(string) (string, bool)) (line string, notices []string) {
	if auth.Mode != domain.ClaudeAuthAPI {
		if len(ignored) > 0 {
			auth.APIEnv = slices.Clone(ignored)
			notices = append(notices, "ignored in login mode: "+strings.Join(ignored, ", "))
		}
		return "", notices
	}
	if len(ignored) > 0 {
		notices = append(notices, "ignored in api mode: "+strings.Join(ignored, ", "))
	}
	if len(apiEnv) > 0 {
		auth.APIEnv = slices.Sorted(maps.Keys(apiEnv))
		shown := make([]string, len(auth.APIEnv))
		for i, name := range auth.APIEnv {
			shown[i] = name
			if host := urlHost(apiEnv[name]); name == baseURLVar && host != "" {
				shown[i] += " (" + host + ")"
			}
		}
		line = "claude env (api): " + strings.Join(shown, ", ")
	}
	source := "providers.claude.api_env"
	baseURL, set := apiEnv[baseURLVar]
	if !set {
		source = "inherited from the environment"
		baseURL, set = lookup(baseURLVar)
	}
	if set && strings.TrimSpace(baseURL) != "" {
		where := "the address it names"
		if host := urlHost(baseURL); host != "" {
			where = host
		}
		notices = append(notices, fmt.Sprintf("%s is set (%s): the API key goes to %s", baseURLVar, source, where))
	}
	return line, notices
}

// urlHost is the host (and port) of a URL, or "" when v has none; never the rest of it.
func urlHost(v string) string {
	u, err := url.Parse(strings.TrimSpace(v))
	if err != nil {
		return ""
	}
	return u.Host
}

// checkProviderCLIs asks every routed provider whose adapter can tell (provider.
// VersionVerifier) for its CLI version (specs/hardening/SPEC.md §7.2). A version outside
// the verified range is refused unless security.allow_unverified_cli is set, in which
// case it is warned about and recorded; a CLI that cannot be run is refused regardless.
func checkProviderCLIs(ctx context.Context, cfg config.Config, registry *provider.Registry, unverified func(id, version, verifiedRange string)) (map[string]domain.ProviderCLI, error) {
	found := map[string]domain.ProviderCLI{}
	for _, id := range config.ProvidersInUse(cfg) {
		client, err := registry.Resolve(id)
		if err != nil {
			continue
		}
		if api, ok := client.(apiClient); ok {
			cli, err := checkAPIModels(ctx, cfg, id, api)
			if err != nil {
				return nil, err
			}
			found[id] = cli
			continue
		}
		verifier, ok := client.(provider.VersionVerifier)
		if !ok {
			continue
		}
		version, verified, err := verifier.CLIVersion(ctx)
		if err != nil {
			return nil, apperr.NewDependencyError(fmt.Sprintf("cannot determine the version of %s: %v", id, err), err)
		}
		if !verified && !cfg.Security.AllowUnverifiedCLI {
			return nil, apperr.NewDependencyError(fmt.Sprintf(
				"%s %s has not been verified with this orchestrator's permission flags (verified: %s).\n"+
					"Run go test -tags security ./test/security/... on this version and extend the range, or set "+
					"security.allow_unverified_cli: true to run anyway.",
				id, version, verifier.VerifiedRange()), nil)
		}
		if !verified {
			unverified(id, version, verifier.VerifiedRange())
		}
		found[id] = domain.ProviderCLI{Version: version, Verified: verified}
	}
	return found, nil
}

// apiClient is a provider client on the API transport (provider/anthropic, provider/openai).
type apiClient interface {
	Endpoint() (httpapi.Endpoint, error)
}

// modelCheckTimeout bounds the model check of one API provider, its retries included.
const modelCheckTimeout = 30 * time.Second

// checkAPIModels asks the endpoint of an API provider whether it serves every model the config
// routes to it (specs/api-transport/SPEC.md §9): GET /v1/models, before any run exists. It is
// what the version check is for a CLI, and the record says which host the calls go to.
func checkAPIModels(ctx context.Context, cfg config.Config, id string, api apiClient) (domain.ProviderCLI, error) {
	ep, err := api.Endpoint()
	if err != nil {
		return domain.ProviderCLI{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, modelCheckTimeout)
	defer cancel()
	if err := httpapi.CheckModels(ctx, ep, id, config.RoutedModels(cfg, id)); err != nil {
		var ce *apperr.ConfigError
		if errors.As(err, &ce) {
			return domain.ProviderCLI{}, err
		}
		return domain.ProviderCLI{}, apperr.NewDependencyError(fmt.Sprintf("%s (transport: api): the model check failed: %v", id, err), err)
	}
	return domain.ProviderCLI{Verified: true, Transport: domain.TransportAPI, Endpoint: urlHost(ep.BaseURL)}, nil
}

// registerAPIClients replaces the CLI client of every provider on transport: api with its HTTP
// client, given its endpoint and the operator's prices; the key comes later, from
// applyClaudeAuth and applyCodexAuth.
func registerAPIClients(registry *provider.Registry, cfg config.Config) {
	if c := cfg.Providers.Claude; c.UsesAPI() {
		registry.Register(provider.Claude, anthropic.New(c.BaseURL, c.WebToolsOn(), apiPrices(c.Prices)))
	}
	if c := cfg.Providers.Codex; c.UsesAPI() {
		registry.Register(provider.Codex, openai.New(c.BaseURL, c.WebToolsOn(), apiPrices(c.Prices)))
	}
}

// registerSkills gives the API clients the operator's skills when an action with user_settings runs
// over the API transport (specs/api-transport/SPEC.md §5.4), and returns what discovery noted, the
// hooks that do not run included (§2 item 8). Otherwise nothing under ~/.claude is read.
func registerSkills(registry *provider.Registry, cfg config.Config, home func() (string, error)) []string {
	if !config.UserSettingsOverAPI(cfg) {
		return nil
	}
	dir, err := home()
	if err != nil {
		return []string{"no skills are offered over the API transport: the home directory is unknown"}
	}
	skills, notes := tools.DiscoverSkills(dir)
	for _, id := range []string{string(provider.Claude), string(provider.Codex)} {
		if client, err := registry.Resolve(id); err == nil {
			if s, ok := client.(interface{ SetSkills([]tools.Skill) }); ok {
				s.SetSkills(skills)
			}
		}
	}
	if len(skills) == 0 {
		return append(notes, "user_settings over the API transport: no skills found in ~/.claude")
	}
	names := make([]string, len(skills))
	for i, s := range skills {
		names[i] = s.Name
	}
	return append(notes, "user_settings over the API transport: the skill tool offers "+strings.Join(names, ", "))
}

// apiPrices turns providers.<p>.prices into httpapi prices: the cache rates default to 0.1× and
// 1.25× input (specs/api-transport/SPEC.md §2 item 6). An override has no long-context tier.
func apiPrices(prices map[string]config.ModelPrice) map[string]httpapi.Price {
	if len(prices) == 0 {
		return nil
	}
	out := make(map[string]httpapi.Price, len(prices))
	for model, p := range prices {
		price := httpapi.Price{Input: *p.Input, Output: *p.Output, CacheRead: 0.1 * *p.Input, CacheWrite: 1.25 * *p.Input}
		if p.CacheRead != nil {
			price.CacheRead = *p.CacheRead
		}
		if p.CacheWrite != nil {
			price.CacheWrite = *p.CacheWrite
		}
		out[model] = price
	}
	return out
}

// apiKey reads the key of an API provider from the variable the config names.
func apiKey(env, id string, lookup func(string) (string, bool)) (string, error) {
	raw, _ := lookup(env)
	key := strings.TrimSpace(raw)
	if key == "" {
		return "", apperr.NewConfigError(fmt.Sprintf("%s transport api: $%s is not set or empty", id, env), nil)
	}
	return key, nil
}

// apiHost is the host of an API provider's base_url, or of its default endpoint.
func apiHost(baseURL, def string) string {
	if baseURL == "" {
		baseURL = def
	}
	return urlHost(baseURL)
}

// providerCLIRange is the verified range the provider's adapter declares, "" if none.
func providerCLIRange(registry *provider.Registry, id string) string {
	client, err := registry.Resolve(id)
	if err != nil {
		return ""
	}
	if v, ok := client.(provider.VersionVerifier); ok {
		return v.VerifiedRange()
	}
	return ""
}

// newRegistry registers every supported provider adapter with executor.
func newRegistry(executor execution.ProcessExecutor) *provider.Registry {
	registry := provider.NewRegistry()
	registry.Register(provider.Claude, claude.New(executor))
	registry.Register(provider.Codex, codex.New(executor))
	registry.Register(provider.Antigravity, antigravity.New(executor))
	return registry
}
