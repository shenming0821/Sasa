package codex

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
)

func IsActiveWriter(err error, id string) bool { return agent.IsActiveWriter(err, id) }

func (c *Client) ReadThreadMeta(ctx context.Context, id string) (ThreadMeta, error) {
	var result struct {
		Thread ThreadMeta `json:"thread"`
	}
	err := c.Call(ctx, "thread/read", map[string]any{"threadId": id, "includeTurns": false}, &result)
	return result.Thread, err
}

func (c *Client) ForkThread(ctx context.Context, id string) (ResumedThread, error) {
	var result ResumedThread
	params := map[string]any{
		"threadId": id, "excludeTurns": true, "deferGoalContinuation": true,
	}
	launch := agent.ThreadLaunchFrom(ctx)
	disabled, err := c.applyThreadLaunch(ctx, params, launch)
	if err != nil {
		return result, err
	}
	err = c.Call(ctx, "thread/fork", params, &result)
	if err == nil && launch.Delegated {
		err = c.verifyDelegatedThread(ctx, result.ThreadMeta.ID, result.Sandbox, result.Policy, launch, disabled)
	}
	return result, err
}

type HistoryTurn = agent.HistoryTurn

type ThreadMeta = agent.ThreadMeta

type ThreadStatus = agent.ThreadStatus

type ResumedThread = agent.ResumedThread

type TurnsPage = agent.TurnsPage

type ThreadsPage = agent.ThreadsPage

func (c *Client) ResumeThread(ctx context.Context, id string) (ResumedThread, error) {
	var result ResumedThread
	// Preserve the native cwd, model and permission configuration.
	params := map[string]any{"threadId": id, "excludeTurns": true}
	launch := agent.ThreadLaunchFrom(ctx)
	disabled, err := c.applyThreadLaunch(ctx, params, launch)
	if err != nil {
		return result, err
	}
	err = c.Call(ctx, "thread/resume", params, &result)
	var rpc *RPCError
	closing := fmt.Sprintf("thread %s is closing; retry thread/resume after the thread is closed", id)
	if errors.As(err, &rpc) && rpc.Code == -32600 && rpc.Message == closing {
		// A send can arrive as Codex is processing the unsubscribe. Only this
		// explicit rejection is safe to retry, and no turn has been submitted.
		retryCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for errors.As(err, &rpc) && rpc.Code == -32600 && rpc.Message == closing {
			select {
			case <-retryCtx.Done():
				return result, retryCtx.Err()
			case <-ticker.C:
				err = c.Call(retryCtx, "thread/resume", params, &result)
			}
		}
	}
	if err == nil && launch.Delegated {
		err = c.verifyDelegatedThread(ctx, result.ThreadMeta.ID, result.Sandbox, result.Policy, launch, disabled)
	}
	return result, err
}

func (c *Client) ListTurns(ctx context.Context, id string, cursor *string) (TurnsPage, error) {
	if cursor != nil && strings.HasPrefix(*cursor, storedTurnsCursor) {
		return c.listStoredTurns(ctx, id, *cursor)
	}
	var result TurnsPage
	err := c.Call(ctx, "thread/turns/list", map[string]any{
		"threadId": id, "cursor": cursor, "limit": 20, "sortDirection": "desc", "itemsView": "full",
	}, &result)
	if cursor == nil && agent.IsMissingRollout(err, id) && c.codexHome != "" {
		return c.listStoredTurns(ctx, id, "")
	}
	if err == nil {
		c.restoreTaskLists(ctx, id, result.Data)
	}
	return result, err
}

func (c *Client) ListThreads(ctx context.Context, cursor *string) (ThreadsPage, error) {
	var result ThreadsPage
	err := c.Call(ctx, "thread/list", map[string]any{
		"cursor": cursor, "limit": 20, "sortKey": "updated_at", "sortDirection": "desc",
	}, &result)
	return result, err
}
