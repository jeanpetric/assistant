package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/jeanpetric/assistant/internal/slack"
	"github.com/jeanpetric/assistant/internal/store"
)

// Socket Mode (channels phase 6): Slack's events come over a websocket
// instead of polling each channel every few seconds. Messages are taken in
// as they come; the bot invited to a channel makes it a channel here, and
// the bot removed from it, or the channel archived or deleted, ends it. A
// poll on each new connection catches up on what came while there was none
// (the app off, a reconnect), and one every SlackSocketPoll is the safety
// net (and ends the connections of tasks done here).

// SlackSocketPoll is how often the channels are polled while Socket Mode
// brings their messages.
const SlackSocketPoll = 5 * time.Minute

// DefaultSlackBatch is how long the first event of a batch waits for others
// (a few lines typed in a row reach a session as one message).
const DefaultSlackBatch = time.Second

// The events Socket Mode is subscribed to (deploy/slack-manifest.yml) that
// change which channels are taken.
var (
	slackLeaveEvents = map[string]string{
		"channel_left":    "the bot was removed from",
		"group_left":      "the bot was removed from",
		"channel_archive": "Slack archived",
		"group_archive":   "Slack archived",
		"channel_deleted": "Slack deleted",
		"group_deleted":   "Slack deleted",
	}
)

// RunSlackSocket keeps the Socket Mode connection (App.SlackSocket) until
// ctx is done, taking in its events, with a poll on each new connection and
// every poll.
func (a *App) RunSlackSocket(ctx context.Context, poll time.Duration) {
	events := make(chan slack.Event, 1024)
	go a.RunSlackSync(ctx, poll)
	go a.slackEventLoop(ctx, events)
	a.SlackSocket.Run(ctx, slack.SocketHandler{
		Connected: func() {
			a.mu.Lock()
			a.slackSocketErr = ""
			a.mu.Unlock()
			a.KickSlack() // catch up on what came while there was no connection
		},
		Event: func(e slack.Event) {
			select {
			case events <- e:
			case <-ctx.Done():
			}
		},
		Error: func(err error) {
			log.Printf("slack socket: %v", err)
			a.mu.Lock()
			first := a.slackSocketErr == ""
			a.slackSocketErr = err.Error()
			a.mu.Unlock()
			if first && ctx.Err() == nil {
				a.Store.Notify(ctx, nil, fmt.Sprintf("Slack Socket Mode connection failed: %v (trying again)", err))
			}
		},
	})
}

// slackEventLoop takes in events in batches: the first waits SlackBatch for
// others, then all that came are handled together.
func (a *App) slackEventLoop(ctx context.Context, events <-chan slack.Event) {
	for {
		var batch []slack.Event
		select {
		case <-ctx.Done():
			return
		case e := <-events:
			batch = append(batch, e)
		}
		if a.SlackBatch > 0 {
			t := time.NewTimer(a.SlackBatch)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	drain:
		for {
			select {
			case e := <-events:
				batch = append(batch, e)
			default:
				break drain
			}
		}
		if err := a.HandleSlackEvents(ctx, batch); err != nil && ctx.Err() == nil {
			log.Printf("slack events: %v", err)
		}
	}
}

// HandleSlackEvents takes in a batch of Socket Mode events in order: the
// messages of channels with connections (each connection's in one message
// to its session), the bot joining a channel (a channel task with a channel
// connection here) and leaving it (see slackLeft). Others are ignored. On a
// hub it does nothing.
func (a *App) HandleSlackEvents(ctx context.Context, events []slack.Event) error {
	if a.Slack == nil || a.SyncRole == RoleHub {
		return nil
	}
	a.slackMu.Lock()
	defer a.slackMu.Unlock()
	if err := a.slackIdentity(ctx); err != nil {
		return err
	}
	var errs []error
	var order []string
	msgs := map[string][]slack.Message{} // by channel, waiting to be taken in
	flush := func() {
		for _, ch := range order {
			if err := a.slackEventMessages(ctx, ch, msgs[ch]); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", ch, err))
			}
		}
		order, msgs = nil, map[string][]slack.Message{}
	}
	for _, e := range events {
		switch {
		case e.Channel == "":
		case e.Type == "message":
			if msgs[e.Channel] == nil {
				order = append(order, e.Channel)
			}
			msgs[e.Channel] = append(msgs[e.Channel], e.Message())
		case e.Type == "member_joined_channel" && e.User == a.slackMe.UserID:
			flush()
			if err := a.slackJoined(ctx, e.Channel); err != nil {
				errs = append(errs, fmt.Errorf("joining %s: %w", e.Channel, err))
			}
		case e.Type == "member_left_channel" && e.User == a.slackMe.UserID:
			flush()
			errs = append(errs, a.slackLeft(ctx, e.Channel, "the bot was removed from"))
		case slackLeaveEvents[e.Type] != "":
			flush()
			errs = append(errs, a.slackLeft(ctx, e.Channel, slackLeaveEvents[e.Type]))
		}
	}
	flush()
	return errors.Join(errs...)
}

// slackEventMessages takes in the channel's messages that came as events:
// a top-level one goes to the channel's connection, a reply to its
// thread's connection, else the channel's; a channel without connections
// takes in nothing. Edits, deletions and the channel's own messages (joins,
// topic …) are left out, as polling does.
func (a *App) slackEventMessages(ctx context.Context, channel string, msgs []slack.Message) error {
	live, err := a.liveSlackConnections(ctx)
	if err != nil {
		return err
	}
	var cs []store.SlackConnection
	for _, c := range live {
		if c.ChannelID == channel {
			cs = append(cs, c)
		}
	}
	if len(cs) == 0 {
		return nil
	}
	var whole *store.SlackConnection
	threads := map[string]*store.SlackConnection{}
	for i := range cs {
		if cs[i].Scope == store.SlackChannel {
			whole = &cs[i]
		} else {
			threads[cs[i].ThreadTS] = &cs[i]
		}
	}
	seen, err := a.Store.SlackThreads(ctx, channel)
	if err != nil {
		return err
	}
	var in []slackIn
	lastReply := map[string]string{}
	newCursor := ""
	if whole != nil {
		newCursor = whole.Cursor
	}
	for _, m := range msgs {
		if !slackWritten[m.Subtype] || m.TS == "" {
			continue
		}
		if m.ThreadTS == "" || m.ThreadTS == m.TS {
			if whole == nil {
				continue
			}
			in = append(in, slackIn{msg: m, to: whole})
			if tsAfter(m.TS, newCursor) {
				newCursor = m.TS
			}
			continue
		}
		to := cmp.Or(threads[m.ThreadTS], whole)
		if to == nil {
			continue
		}
		in = append(in, slackIn{msg: m, thread: m.ThreadTS, to: to})
		last := cmp.Or(lastReply[m.ThreadTS], seen[m.ThreadTS].LastReplyTS)
		if tsAfter(m.TS, last) {
			lastReply[m.ThreadTS] = m.TS
		}
	}
	if len(in) == 0 {
		return nil
	}
	delivery, err := a.takeInSlack(ctx, channel, cs, in, lastReply, whole, newCursor)
	for _, c := range cs {
		if d := delivery[c.ID]; d != nil {
			a.setSlackStatus(ctx, c, nil, d)
		}
	}
	return err
}

// slackJoined makes the channel the bot was invited to a channel here: a
// channel task (named after it; another open channel of that name makes it
// name-2 …) with a channel connection without a session. Its @lead starts
// with the first message that comes. A channel already connected as a whole
// is left as it is.
func (a *App) slackJoined(ctx context.Context, channel string) error {
	live, err := a.liveSlackConnections(ctx)
	if err != nil {
		return err
	}
	for _, c := range live {
		if c.ChannelID == channel && c.Scope == store.SlackChannel {
			return nil
		}
	}
	info, err := a.Slack.ConversationInfo(ctx, channel)
	if err != nil {
		return err
	}
	task, err := a.slackChannelTask(ctx, info)
	if err != nil {
		return err
	}
	c, err := a.Store.AddSlackConnection(ctx, store.SlackConnection{TaskID: task.ID, ChannelID: channel, ChannelName: info.Name,
		Scope: store.SlackChannel, Cursor: slackTS(a.Now())})
	if err != nil {
		return err
	}
	a.mu.Lock()
	delete(a.slackStatus, c.ID)
	a.mu.Unlock()
	a.memberLine(ctx, task.ID, fmt.Sprintf("Connected to Slack #%s: the bot was invited there, and its messages come here from now on", info.Name))
	a.Store.Notify(ctx, &task.ID, fmt.Sprintf("The bot was invited to Slack #%s: it is the channel #%s here", info.Name, task.Title))
	return nil
}

// slackChannelTask creates the channel task for the Slack channel: its name
// as a channel name (else slack-<id>), with -2, -3 … while an open channel
// has it; its purpose (else topic) as the topic.
func (a *App) slackChannelTask(ctx context.Context, info slack.Channel) (store.Task, error) {
	base, err := store.NormalizeChannelName(info.Name)
	if err != nil {
		base = "slack-" + strings.ToLower(info.ID)
	}
	topic := cmp.Or(info.Purpose.Value, info.Topic.Value)
	if topic == "" {
		topic = "Company Slack #" + info.Name
	}
	for i := 1; ; i++ {
		name := base
		if i > 1 {
			suffix := fmt.Sprintf("-%d", i)
			name = base[:min(len(base), store.MaxChannelName-len(suffix))] + suffix
		}
		task, err := a.Store.CreateChannel(ctx, store.NewChannel{Name: name, Topic: topic})
		if !errors.Is(err, store.ErrChannelNameTaken) || i >= 50 {
			return task, err
		}
	}
}

// slackLeft ends every connection to the channel (why: what happened to
// it, e.g. "Slack archived"); a channel task connected to the whole of it
// is done. Other tasks connected to it are told.
func (a *App) slackLeft(ctx context.Context, channel, why string) error {
	all, err := a.Store.SlackConnections(ctx, 0)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range all {
		if c.ChannelID != channel {
			continue
		}
		if err := a.endSlackConnection(ctx, c.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		task, err := a.Store.Task(ctx, c.TaskID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if c.Scope == store.SlackChannel && task.Kind == store.KindChannel {
			a.memberLine(ctx, task.ID, fmt.Sprintf("Disconnected: %s Slack #%s, so this channel is done", why, c.ChannelName))
			if task.StoredStatus != store.TaskDone {
				if err := a.SetStatus(ctx, task.ID, store.TaskDone); err != nil {
					errs = append(errs, err)
				}
			}
			a.Store.Notify(ctx, &task.ID, fmt.Sprintf("%s Slack #%s: the channel #%s is done", upperFirst(why), c.ChannelName, task.Title))
			continue
		}
		a.Store.Notify(ctx, &task.ID, fmt.Sprintf("%s Slack #%s: the task's connection to %s ended", upperFirst(why), c.ChannelName, slackName(c)))
	}
	return errors.Join(errs...)
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
