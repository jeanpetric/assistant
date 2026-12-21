package app

import (
	"context"
	"fmt"
	"log"

	"github.com/jeanpetric/assistant/internal/store"
)

// ArchiveTask takes the task off the board (see Store.ArchiveTask): the
// workflows it and, for a channel, its threads run here stop. An archived
// channel, as in Slack, keeps its messages and threads, is read-only (see
// checkNotArchived) and wakes no one; its Slack connections end now.
func (a *App) ArchiveTask(ctx context.Context, id int64) error {
	t, err := a.Store.Task(ctx, id)
	if err != nil {
		return err
	}
	if t.ArchivedAt != nil {
		return nil
	}
	stop := []int64{id}
	if t.Kind == store.KindChannel {
		threads, err := a.Store.OpenThreads(ctx, id)
		if err != nil {
			return err
		}
		for _, th := range threads {
			stop = append(stop, th.ID)
		}
	}
	for _, x := range stop {
		a.StopWorkflowFor(ctx, x)
	}
	if err := a.Store.ArchiveTask(ctx, id); err != nil {
		return err
	}
	if t.Kind == store.KindChannel {
		a.slackMu.Lock()
		_, err := a.liveSlackConnections(ctx)
		a.slackMu.Unlock()
		if err != nil {
			log.Printf("channel %d archived: ending its Slack connections: %v", id, err)
		}
	}
	return nil
}

// ArchiveChannel archives the channel id, with its threads; UnarchiveChannel
// brings it back with them. Either refuses a task that is not a channel.
func (a *App) ArchiveChannel(ctx context.Context, id int64) error {
	if err := a.isChannel(ctx, id); err != nil {
		return err
	}
	return a.ArchiveTask(ctx, id)
}

func (a *App) UnarchiveChannel(ctx context.Context, id int64) error {
	if err := a.isChannel(ctx, id); err != nil {
		return err
	}
	return a.Store.UnarchiveTask(ctx, id)
}

func (a *App) isChannel(ctx context.Context, id int64) error {
	t, err := a.Store.Task(ctx, id)
	if err != nil {
		return err
	}
	if t.Kind != store.KindChannel {
		return store.ChannelError{Msg: fmt.Sprintf("task %d is not a channel", id)}
	}
	return nil
}
