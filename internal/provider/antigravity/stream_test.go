package antigravity

import (
	"strings"
	"testing"
)

func TestParseStream(t *testing.T) {
	rep := parseStream(okStream)
	if !rep.seen || rep.status != "SUCCESS" || rep.response != "the answer" || len(rep.denied) != 0 {
		t.Errorf("ok stream: %+v", rep)
	}
	if d := rep.failure(); d != "" {
		t.Errorf("ok stream failed: %s", d)
	}

	// A soft-denied tool (F10): SUCCESS, an empty response and denied_actions.
	soft := `{"type":"init","model":"m"}
{"type":"step_update","step_index":0,"state":"ACTIVE","step_type":"tool","tool_name":"write_file","tool_info":{"name":"write_file","parameters":{"path":"/home/u/x"}}}
{"type":"result","status":"SUCCESS","response":"","num_turns":1,"denied_actions":[{"tool_name":"write_file","reason":"needs approval"}]}`
	rep = parseStream(soft)
	if d := rep.failure(); !strings.Contains(d, "denied actions") || !strings.Contains(d, `"tool_name":"write_file"`) {
		t.Errorf("soft deny: %q", d)
	}

	// Noise around the events, and the event key of the input events, are read too.
	rep = parseStream("Warning: something\n{not json}\n" + `{"event":"result","status":"SUCCESS","response":"x"}` + "\n")
	if !rep.seen || rep.failure() != "" {
		t.Errorf("event key: %+v", rep)
	}

	// An ignored input event (F1): exit 0 and no output at all.
	if d := parseStream("").failure(); !strings.Contains(d, "no result event") {
		t.Errorf("no output: %q", d)
	}

	rep = parseStream(`{"type":"result","status":"ERROR","response":"","error":"quota"}`)
	if d := rep.failure(); !strings.Contains(d, `status "ERROR": quota`) {
		t.Errorf("error status: %q", d)
	}
	rep = parseStream(`{"type":"result","status":"success","response":"x"}`)
	if rep.failure() == "" {
		t.Error("a status other than SUCCESS must fail")
	}
}
