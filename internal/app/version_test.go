package app

import (
	"runtime/debug"
	"testing"
)

func TestBuildVersion(t *testing.T) {
	main := func(path, v string, deps ...*debug.Module) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: path, Version: v}, Deps: deps}
	}
	for name, tc := range map[string]struct {
		info *debug.BuildInfo
		ok   bool
		want string
	}{
		"tagged":       {main(modulePath, "v0.5.0"), true, "0.5.0"},
		"after a tag":  {main(modulePath, "v0.5.1-0.20261201223954-b395462614b8+dirty"), true, "0.5.1-0.20261201223954-b395462614b8+dirty"},
		"go run":       {main(modulePath, "(devel)"), true, devVersion},
		"no info":      {nil, false, devVersion},
		"embedded":     {main("example.com/bot", "v1.2.0", &debug.Module{Path: modulePath, Version: "v0.5.0"}), true, "0.5.0"},
		"replaced":     {main("example.com/bot", "v1.2.0", &debug.Module{Path: modulePath, Version: "v0.4.0", Replace: &debug.Module{Path: "../orch"}}), true, devVersion},
		"not required": {main("example.com/bot", "v1.2.0"), true, devVersion},
	} {
		if got := buildVersion(tc.info, tc.ok); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
