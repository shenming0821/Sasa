package claude

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The CLI can pause an initialized predictor, but cannot enable one retroactively.
type promptSuggestions struct {
	enabled     bool
	suppressed  atomic.Bool
	unsupported atomic.Bool
	mu          sync.Mutex
	paused      bool
}

// Odd revisions are enabled. A disable/enable cycle invalidates in-flight
// suggestions even if no control request reached the CLI between the changes.
func (c *Client) promptSuggestionRevision() uint64 {
	revision := c.suggestionRevision.Load()
	if revision%2 == 0 {
		return 0
	}
	return revision
}

func (c *Client) SetPromptSuggestionsEnabled(enabled bool) {
	for {
		revision := c.suggestionRevision.Load()
		if (revision%2 != 0) == enabled {
			return
		}
		if c.suggestionRevision.CompareAndSwap(revision, revision+1) {
			break
		}
	}
	// The UI must not wait on transcript I/O, process startup or CLI replies.
	go func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.closed || c.failed {
			return
		}
		for root := range c.executions {
			if root.connection.suggestions.enabled && root.connection.permissionMode != "" {
				go root.syncPromptSuggestions()
			}
		}
	}()
}

func (r *execution) canReuseForSuggestions(suppressed bool) bool {
	if r.connection.backgroundRuns.Load() > 0 || r.pinned() {
		return true
	}
	state := &r.connection.suggestions
	if !state.enabled {
		return suppressed || r.client.promptSuggestionRevision() == 0
	}
	return !state.unsupported.Load()
}

func (r *execution) syncPromptSuggestions() {
	state := &r.connection.suggestions
	if !state.enabled {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	paused := state.suppressed.Load() || r.client.promptSuggestionRevision() == 0
	if state.paused == paused || state.unsupported.Load() {
		return
	}
	// Write in order before the next user frame, but never wait for an
	// optional control reply on the send path. Older CLIs may ignore it.
	id, reply, err := r.startControl(map[string]any{"subtype": "set_prompt_suggestions_paused", "paused": paused})
	if err != nil {
		state.unsupported.Store(true)
		return
	}
	state.paused = paused
	go func() {
		defer r.controls.Remove(id)
		select {
		case result := <-reply:
			if result.Subtype != "success" {
				state.unsupported.Store(true)
			}
		case <-time.After(2 * time.Second):
			state.unsupported.Store(true)
		case <-r.done:
		}
	}()
}

// Called only by the process reader, after finish has queued turn/completed.
// Native suggestions have no source turn ID, so accept at most one while the
// exact execution that received the result still owns the idle process.
func (r *execution) receivePromptSuggestion(message frame) {
	if !r.reusable || r.compactBoundary || message.SessionID != r.session.ID ||
		!message.belongsToInput(r.identity.UserUUID) || r.suggestionRevision == 0 {
		return
	}
	var text string
	if json.Unmarshal(message.Suggestion, &text) != nil || strings.TrimSpace(text) == "" {
		return
	}
	c := r.client
	c.mu.Lock()
	defer c.mu.Unlock()
	s := r.session
	if c.closed || c.failed || s.idle != r || s.run != nil || s.Generation != r.identity.Generation ||
		r.suggestionRevision != c.promptSuggestionRevision() {
		return
	}
	r.suggestionRevision = 0
	r.emit("sasa/promptSuggestion", map[string]any{"threadId": s.ID, "turnId": r.identity.ID, "text": strings.TrimSpace(text)})
}
