package antigravity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// successStatus is result.status of a turn that ran to its end (SPEC §2, F2).
const successStatus = "SUCCESS"

// streamReport is what the result rules of SPEC §1.7 read from agy's stream-json output: one
// init, then step_update events, then one result (F2).
type streamReport struct {
	// seen is whether the stream had a result event.
	seen     bool
	status   string
	response string
	// denied is result.denied_actions, one compact JSON value each.
	denied []string
	// errorText is result.error, "" when it has none.
	errorText string
}

// streamEvent is the part of an event the result rules read. The event's kind is "type"; "event"
// (the key of the input events) is read too.
type streamEvent struct {
	Type          string            `json:"type"`
	Event         string            `json:"event"`
	Status        string            `json:"status"`
	Response      string            `json:"response"`
	DeniedActions []json.RawMessage `json:"denied_actions"`
	Error         json.RawMessage   `json:"error"`
}

// parseStream reads agy's stdout line by line; a line that is not a JSON object is skipped. The
// last result event counts.
func parseStream(stdout string) streamReport {
	var rep streamReport
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var ev streamEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if ev.Type != "result" && ev.Event != "result" {
			continue
		}
		rep = streamReport{seen: true, status: ev.Status, response: ev.Response, errorText: errorText(ev.Error)}
		for _, d := range ev.DeniedActions {
			rep.denied = append(rep.denied, compact(d))
		}
	}
	return rep
}

// failure is why a call that exited 0 failed (SPEC §1.7), or "" when it did not: no result event
// (agy ignores an input event it does not support, with exit 0 and no output, F1), a status
// other than SUCCESS, a denied action (a soft-denied tool ends the turn with SUCCESS, an empty
// response and exit 0, F10), or an empty response. Taking any of them as success would hand an
// unfinished step to the next one.
func (r streamReport) failure() string {
	switch {
	case !r.seen:
		return "agy printed no result event"
	case r.status != successStatus:
		detail := fmt.Sprintf("agy ended the turn with status %q", r.status)
		if r.errorText != "" {
			detail += ": " + r.errorText
		}
		return detail
	case len(r.denied) > 0:
		return "agy denied actions the turn needed: " + strings.Join(r.denied, ", ")
	case strings.TrimSpace(r.response) == "":
		return "agy ended the turn with an empty response"
	}
	return ""
}

// errorText renders result.error: a string as it is, an object by its message, anything else as
// compact JSON; "" for none.
func errorText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var obj struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &obj) == nil && obj.Message != "" {
		return obj.Message
	}
	return compact(raw)
}

// compact is raw as compact JSON, a string without its quotes.
func compact(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}
