package config

import (
	"strings"
	"testing"
)

func TestValidateExtensions(t *testing.T) {
	cli := func(string) bool { return false }
	claude := map[string]string{"research": "claude", "investigate": "claude", "implement": "claude", "review": "claude"}
	ok := ExtensionsConfig{MCP: map[string]MCPServerConfig{"graphify": {Command: "graphify-mcp", Tools: []string{"query_graph"}}}}
	if p := validateExtensions(ok, claude, cli); len(p) != 0 {
		t.Errorf("valid config rejected: %v", p)
	}
	bad := ExtensionsConfig{MCP: map[string]MCPServerConfig{
		"no tools":  {Command: "x"},
		"both":      {Command: "x", URL: "http://y", Tools: []string{"t"}},
		"badaction": {Command: "x", Tools: []string{"t"}, Actions: []string{"deploy"}},
	}, UserSettingsActions: []string{"analyze", "plan"}}
	got := strings.Join(validateExtensions(bad, claude, cli), "\n")
	for _, want := range []string{"letters, digits", "tools: list the tools", "not both", `"deploy" is not an action`, "user_settings is false",
		`the analyze action was removed`, `the plan action was renamed investigate`, "specs/clarify"} {
		if !strings.Contains(got, want) {
			t.Errorf("expected %q in:\n%s", want, got)
		}
	}
	other := map[string]string{"investigate": "someother", "review": "claude"}
	if p := strings.Join(validateExtensions(ok, other, cli), "\n"); !strings.Contains(p, "only supported with provider claude, codex or antigravity") {
		t.Errorf("an action on another provider must be refused: %s", p)
	}
}

// agy takes stdio MCP servers on read and edit calls (specs/antigravity/SPEC.md §1.5): a URL
// server, or a server offered to research (a web call, which denies every MCP tool), on an
// action routed to antigravity is refused.
func TestValidateExtensions_MCPOnAntigravity(t *testing.T) {
	cli := func(string) bool { return false }
	routes := map[string]string{"research": "antigravity", "investigate": "antigravity", "implement": "antigravity", "review": "claude"}
	stdio := ExtensionsConfig{MCP: map[string]MCPServerConfig{"graphify": {Command: "graphify-mcp", Tools: []string{"query_graph"}, Actions: []string{"investigate", "implement"}}}}
	if p := validateExtensions(stdio, routes, cli); len(p) != 0 {
		t.Errorf("a stdio server on antigravity refused: %v", p)
	}
	url := ExtensionsConfig{MCP: map[string]MCPServerConfig{"remote": {URL: "https://mcp.example/x", Tools: []string{"t"}}}}
	if p := strings.Join(validateExtensions(url, routes, cli), "\n"); !strings.Contains(p, "action investigate runs on antigravity, which takes only stdio servers") {
		t.Errorf("a URL server on antigravity must be refused: %q", p)
	}
	research := ExtensionsConfig{MCP: map[string]MCPServerConfig{"graphify": {Command: "g", Tools: []string{"t"}, Actions: []string{"research"}}}}
	if p := strings.Join(validateExtensions(research, routes, cli), "\n"); !strings.Contains(p, "action research runs on antigravity, where a web call gets no MCP server") {
		t.Errorf("a server on research on antigravity must be refused: %q", p)
	}
}

// agy cannot load the operator's customizations without the repository's (specs/antigravity/SPEC.md
// D6): user_settings covering an action routed to antigravity is refused, one it does not cover is
// not.
func TestValidateExtensions_UserSettingsOnAntigravity(t *testing.T) {
	routes := map[string]string{"investigate": "antigravity", "implement": "claude", "review": "antigravity"}
	cli := func(string) bool { return false }
	p := strings.Join(validateExtensions(ExtensionsConfig{UserSettings: true}, routes, cli), "\n")
	for _, want := range []string{"action investigate runs on antigravity", "action review runs on antigravity", "D6"} {
		if !strings.Contains(p, want) {
			t.Errorf("expected %q in: %q", want, p)
		}
	}
	listed := ExtensionsConfig{UserSettings: true, UserSettingsActions: []string{"review"}}
	if p := strings.Join(validateExtensions(listed, routes, cli), "\n"); !strings.Contains(p, "action review runs on antigravity") || strings.Contains(p, "investigate") {
		t.Errorf("user_settings_actions [review]: %q", p)
	}
	only := ExtensionsConfig{UserSettings: true, UserSettingsActions: []string{"implement"}}
	if p := validateExtensions(only, routes, cli); len(p) != 0 {
		t.Errorf("an antigravity action without user_settings refused: %v", p)
	}
}

// The codex CLI loads no user settings; over the API transport user_settings is the skill tool
// (specs/api-transport/SPEC.md §5.4), and an action outside user_settings_actions is not asked.
func TestValidateExtensions_UserSettingsOnCodex(t *testing.T) {
	codex := map[string]string{"investigate": "codex", "implement": "claude"}
	on := ExtensionsConfig{UserSettings: true}
	if p := strings.Join(validateExtensions(on, codex, func(string) bool { return false }), "\n"); !strings.Contains(p, "action investigate runs on the codex CLI") {
		t.Errorf("user_settings on the codex CLI must be refused: %q", p)
	}
	if p := validateExtensions(on, codex, func(id string) bool { return id == "codex" }); len(p) != 0 {
		t.Errorf("user_settings on the codex API refused: %v", p)
	}
	only := ExtensionsConfig{UserSettings: true, UserSettingsActions: []string{"implement"}}
	if p := validateExtensions(only, codex, func(string) bool { return false }); len(p) != 0 {
		t.Errorf("a codex action without user_settings refused: %v", p)
	}
}
