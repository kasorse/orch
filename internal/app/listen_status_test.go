package app

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/kasorse/orch/internal/listener"
)

func TestListenStatus_StatesHeartbeatAndOutcomes(t *testing.T) {
	r := newSlotRunner(t, 1, io.Discard)
	r.heartbeat = filepath.Join(t.TempDir(), heartbeatFile)
	var got []ListenStatus
	r.onStatus = func(s ListenStatus) { got = append(got, s) }
	last := func() ListenStatus {
		t.Helper()
		if len(got) == 0 {
			t.Fatal("nothing was published")
		}
		return got[len(got)-1]
	}

	r.polled(nil)
	r.publish()
	if s := last(); s.State != listenIdle || s.LastPollOK.IsZero() || s.Slots != 1 || len(s.Running) != 0 {
		t.Errorf("after a poll that answered: %+v", s)
	}

	r.polled(errors.New("jira: 503\nsecond line"))
	r.publish()
	if s := last(); s.State != listenBackoff || s.PollError != "jira: 503" || !s.LastPoll.After(s.LastPollOK.Add(-1)) {
		t.Errorf("after a failed poll: %+v", s)
	}
	r.polled(nil)

	// A run takes the one slot, then ends done: busy while it runs, idle and counted after.
	hold, running := make(chan struct{}), make(chan struct{})
	r.startRun("PAY-1", "billing", func() error {
		close(running)
		<-hold
		return r.update("PAY-1", func(e *listener.Entry) { e.Phase, e.Outcome = listener.PhaseFinished, listener.ResultDone })
	})
	<-running
	if s := last(); s.State != listenBusy || len(s.Running) != 1 || s.Running[0] != "PAY-1" {
		t.Errorf("while the run holds the slot: %+v", s)
	}
	close(hold)
	r.wg.Wait()
	if s := last(); s.State != listenIdle || len(s.Running) != 0 || s.Outcomes["done"] != 1 {
		t.Errorf("after the run: %+v", s)
	}

	// The file holds the last status.
	data, err := os.ReadFile(r.heartbeat)
	if err != nil {
		t.Fatal(err)
	}
	var file ListenStatus
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatalf("heartbeat.json: %v\n%s", err, data)
	}
	if file.State != listenIdle || file.Outcomes["done"] != 1 || !file.At.Equal(last().At) {
		t.Errorf("heartbeat.json = %s", data)
	}

	// A callback that panics is logged, not fatal.
	r.onStatus = func(ListenStatus) { panic("host bug") }
	r.publish()
}
