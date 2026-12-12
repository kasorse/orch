package slack

import (
	"context"
	"errors"
	"time"

	"github.com/kasorse/orch/internal/apperr"
	slackgo "github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"github.com/slack-go/slack/socketmode"
)

// EventKind tells a message from a button's action.
type EventKind string

const (
	EventMessage EventKind = "message"
	EventAction  EventKind = "action"
)

// Event is what Listen hands over: a message (an app_mention, or a message.im in a direct
// conversation with the bot) or a button's action (block_actions). No slack-go type leaves the
// package.
type Event struct {
	Kind EventKind
	// Channel and TS are the message: the one posted, or for an action the message with the
	// buttons.
	Channel, TS string
	// ThreadTS is the thread the message was posted in, "" at a channel's top.
	ThreadTS string
	// User is who posted the message or pressed the button.
	User string
	// Text is the message's text as Slack sent it (mentions and escaping included).
	Text string
	// Direct is a message in a direct conversation with the bot.
	Direct bool
	// ActionID and Value are the button's (ActionRun, ActionCancel, ActionForce).
	ActionID, Value string
}

// Listen runs Socket Mode until ctx ends, handing each event to handle in order, one at a time,
// after acknowledging it (an event acknowledged late is delivered again, which the caller drops).
// The bot's own messages, other bots', a message with a subtype (an edit, a join) and a message in
// a channel that is not a mention are not handed over; neither is an action of another button.
//
// It returns nil when ctx ends, and an *apperr.SlackError of kind auth when Slack refuses a token;
// any other failure is a log line and a reconnection after Options.Reconnect.
func (c *Client) Listen(ctx context.Context, handle func(Event)) error {
	self := c.selfID()
	if self == "" {
		id, err := c.Me(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		self = id.UserID
	}
	failures := 0
	for {
		started := time.Now()
		err := c.session(ctx, self, handle)
		if ctx.Err() != nil {
			return nil
		}
		if time.Since(started) >= resetAfter {
			failures = 0
		}
		failures++
		if err != nil {
			serr := c.fail("Socket Mode", c.opts.AppTokenEnv, 1, err)
			if serr.Kind == apperr.SlackAuth {
				return serr
			}
			c.logf("slack: %v; reconnecting", serr)
		}
		if sleep(ctx, c.opts.Reconnect(failures)) != nil {
			return nil
		}
	}
}

// session is one run of slack-go's Socket Mode client, which reconnects by itself after a lost
// WebSocket; it returns when that client gives up or ctx ends.
func (c *Client) session(ctx context.Context, self string, handle func(Event)) error {
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	sm := socketmode.New(c.api, socketmode.OptionLog(logSink{c}))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-sctx.Done():
				return
			case evt, ok := <-sm.Events:
				if !ok {
					return
				}
				c.dispatch(sctx, sm, self, evt, handle)
			}
		}
	}()
	err := sm.RunContext(sctx)
	cancel()
	<-done
	if err == nil {
		err = errors.New("the Socket Mode connection ended")
	}
	return err
}

// dispatch is feat/slackbridge's event loop: acknowledge, then hand over what the listener reads.
func (c *Client) dispatch(ctx context.Context, sm *socketmode.Client, self string, evt socketmode.Event, handle func(Event)) {
	switch evt.Type {
	case socketmode.EventTypeInteractive:
		c.ack(ctx, sm, evt)
		cb, ok := evt.Data.(slackgo.InteractionCallback)
		if !ok || cb.Type != slackgo.InteractionTypeBlockActions {
			return
		}
		for _, a := range cb.ActionCallback.BlockActions {
			switch a.ActionID {
			case ActionRun, ActionCancel, ActionForce:
				handle(Event{Kind: EventAction, ActionID: a.ActionID, Value: a.Value, User: cb.User.ID,
					Channel: cb.Channel.ID, TS: cb.Message.Timestamp})
			}
		}
	case socketmode.EventTypeEventsAPI:
		c.ack(ctx, sm, evt)
		ev, ok := evt.Data.(slackevents.EventsAPIEvent)
		if !ok {
			return
		}
		switch e := ev.InnerEvent.Data.(type) {
		case *slackevents.AppMentionEvent:
			if e.BotID != "" || e.User == "" || e.User == self {
				return
			}
			handle(Event{Kind: EventMessage, Channel: e.Channel, TS: e.TimeStamp, ThreadTS: e.ThreadTimeStamp, User: e.User, Text: e.Text})
		case *slackevents.MessageEvent:
			// Direct messages only; the bot's own messages, bots' and edits are skipped.
			if e.ChannelType != "im" || e.BotID != "" || e.SubType != "" || e.User == "" || e.User == self {
				return
			}
			handle(Event{Kind: EventMessage, Channel: e.Channel, TS: e.TimeStamp, ThreadTS: e.ThreadTimeStamp, User: e.User,
				Text: e.Text, Direct: true})
		}
	}
}

// ack answers the envelope under the session's context, so a connection gone meanwhile never
// blocks the loop.
func (c *Client) ack(ctx context.Context, sm *socketmode.Client, evt socketmode.Event) {
	if evt.Request == nil {
		return
	}
	if err := sm.AckCtx(ctx, evt.Request.EnvelopeID, nil); err != nil && ctx.Err() == nil {
		c.logf("slack: acknowledging an event: %v", err)
	}
}
