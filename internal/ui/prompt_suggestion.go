package ui

import (
	"context"
	"encoding/json"
	"strings"
	"time"
	"unicode"

	"github.com/shenming0821/Sasa/internal/agent"
)

type promptSampler interface {
	SamplePromptSuggestion(ctx context.Context, threadID, turnID string) (string, error)
}

type promptSuggestion struct {
	thread, turn string
	text         string
	cancel       context.CancelFunc
}

func (a *App) configurePromptSuggestions(backend Backend) {
	if provider, ok := backend.(interface{ SetPromptSuggestionsEnabled(bool) }); ok {
		provider.SetPromptSuggestionsEnabled(!a.preferences.HidePromptSuggestions)
	}
}

func (s *session) clearPromptSuggestion() {
	if s.suggestion != nil && s.suggestion.cancel != nil {
		s.suggestion.cancel()
	}
	s.suggestion = nil
}

func (a *App) canSuggestPrompt() bool {
	return !a.application().preferences.HidePromptSuggestions && a.State.Draft == "" &&
		!a.hasComposerDraft() && a.edit == nil && len(a.pendingInputs) == 0 &&
		a.canSubmitTask() && !a.historyReadOnly && len(a.State.PendingInteractions()) == 0
}

// A suggestion belongs to a live completed turn. The slot also invalidates
// callbacks already enqueued on the UI thread when the user dismisses it.
func (a *App) startPromptSuggestion() {
	a.clearPromptSuggestion()
	if a.State.ThreadID == "" || a.State.TurnID == "" || a.peer.composing || !a.canSuggestPrompt() || a.lastAgentSubmission() {
		return
	}
	slot := &promptSuggestion{thread: a.State.ThreadID, turn: a.State.TurnID}
	a.suggestion = slot
	if a.kind.Normalized() == agent.Claude {
		// Claude delivers a separate frame after its result.
		return
	}
	sampler, ok := a.sessionBackend().(promptSampler)
	if !ok || !a.canAsync() {
		a.suggestion = nil
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	slot.cancel = cancel
	owner := a.forSession(a.session)
	go func() {
		defer cancel()
		text, err := sampler.SamplePromptSuggestion(ctx, slot.thread, slot.turn)
		if err != nil || ctx.Err() != nil || text == "" {
			return
		}
		owner.updateView(func() {
			if owner.suggestion == slot && owner.State.ThreadID == slot.thread && owner.State.TurnID == slot.turn {
				slot.text = owner.filterPromptSuggestion(text)
			}
		})
	}()
}

func (a *App) receivePromptSuggestion(e agent.Event) {
	slot := a.suggestion
	if slot == nil || a.kind != agent.Claude || slot.text != "" {
		return
	}
	var p struct{ ThreadID, TurnID, Text string }
	if json.Unmarshal(e.Params, &p) == nil && p.ThreadID == slot.thread && p.TurnID == slot.turn {
		slot.text = a.filterPromptSuggestion(p.Text)
	}
}

func (a *App) filterPromptSuggestion(text string) string {
	text = strings.TrimSpace(text)
	if strings.ContainsAny(text, "\r\n") || strings.HasPrefix(text, "Delegated task") ||
		strings.HasPrefix(text, "Update on pull request #") || strings.HasPrefix(text, "【Sasa Agent 消息 · ") ||
		!strings.ContainsFunc(text, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
		return ""
	}
	for i := len(a.State.Messages) - 1; i >= 0; i-- {
		m := a.State.Messages[i]
		if m.Role == "user" && m.TurnID == a.State.TurnID {
			if len(m.Images) > 0 && strings.EqualFold(text, strings.TrimSpace(m.Text)) {
				return ""
			}
			break
		}
	}
	return text
}

func (a *App) visiblePromptSuggestion() string {
	slot := a.suggestion
	if slot == nil || slot.text == "" || slot.thread != a.State.ThreadID || slot.turn != a.State.TurnID ||
		!a.canSuggestPrompt() {
		return ""
	}
	return slot.text
}
