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

// realStream is agy 1.5.30's own output of a read call (the live suite, 2026-12-14), the init's
// tool list cut: every event nests its fields under its own name.
const realStream = `{"event":"init","conversation_id":"c1","init":{"model":"gemini-4-neon-low","cwd":"/repo","agent":"orch-read","tools":["read_file"],"permission_mode":"request-review"}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":0,"state":"DONE","step_type":"user_input"}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":1,"state":"DONE","step_type":"agent_response","usage":{"input_tokens":2519,"output_tokens":157,"thinking_tokens":108,"cache_read_tokens":0,"total_tokens":2676}}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"ACTIVE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/repo/a.txt"}}}}
{"event":"step_update","step_update":{"conversation_id":"c1","step_index":2,"state":"DONE","step_type":"tool","tool_name":"read_file","tool_info":{"name":"read_file","parameters":{"Path":"/repo/a.txt"},"output":"1 lines, 18 bytes"}}}
{"event":"result","result":{"conversation_id":"c1","status":"SUCCESS","response":"FILE_X\n","num_turns":1,"usage":{"input_tokens":5235,"output_tokens":252,"thinking_tokens":146,"cache_read_tokens":0,"total_tokens":5487}}}
`

func TestParseStreamNestedEvents(t *testing.T) {
	rep := parseStream(realStream)
	if !rep.seen || rep.status != "SUCCESS" || rep.response != "FILE_X\n" {
		t.Fatalf("result not read: %+v", rep)
	}
	if rep.usage == nil || rep.usage.InputTokens != 5235 || rep.usage.OutputTokens != 252 || rep.usage.ReasoningTokens != 146 || rep.usage.Turns != 1 {
		t.Errorf("usage = %+v", rep.usage)
	}
	if rep.call == nil || len(rep.call.Models) != 1 || rep.call.Models[0].Model != "gemini-4-neon-low" || rep.call.Tools["read_file"] != 1 {
		t.Errorf("call = %+v", rep.call)
	}
}
