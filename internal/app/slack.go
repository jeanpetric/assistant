package app

import (
	"context"
	"strings"

	"github.com/jeanpetric/assistant/internal/slack"
	"github.com/jeanpetric/assistant/internal/store"
)

// SlackClient is the part of the Slack Web API the Slack integration uses.
type SlackClient interface {
	AuthTest(ctx context.Context) (slack.Identity, error)
	ConversationInfo(ctx context.Context, channel string) (slack.Channel, error)
	History(ctx context.Context, channel, oldest string, limit int) ([]slack.Message, error)
	Replies(ctx context.Context, channel, threadTS, oldest string) ([]slack.Message, error)
	PostMessage(ctx context.Context, channel, markdown, threadTS string) (string, error)
	AddReaction(ctx context.Context, channel, ts, name string) error
	UserName(ctx context.Context, userID string) (string, error)
}

var _ SlackClient = (*slack.Client)(nil)

// WithSlack fills in how the last poll of each of the task's Slack
// connections went, and their links: in the workspace once known, else
// through Slack's redirect (to the channel).
func (a *App) WithSlack(t *store.Task) {
	a.mu.Lock()
	base := a.slackURL
	sts := make([]SlackStatus, len(t.Slack))
	for i, c := range t.Slack {
		sts[i] = a.slackStatus[c.ID]
	}
	a.mu.Unlock()
	for i := range t.Slack {
		c, st := &t.Slack[i], sts[i]
		c.LastSyncAt = st.LastSyncAt
		var errs []string
		for _, e := range []string{st.Error, st.PostError, st.Undelivered} {
			if e != "" {
				errs = append(errs, e)
			}
		}
		c.Error = strings.Join(errs, "; ")
		switch {
		case base != "" && c.ThreadTS != "":
			c.URL = slack.ThreadURL(base, c.ChannelID, c.ThreadTS)
		case base != "":
			c.URL = strings.TrimSuffix(base, "/") + "/archives/" + c.ChannelID
		default:
			c.URL = "https://slack.com/app_redirect?channel=" + c.ChannelID
		}
	}
}
