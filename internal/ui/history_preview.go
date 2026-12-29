package ui

import (
	"encoding/json"
	"slices"
	"unicode/utf8"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/attachment"
	"github.com/shenming0821/Sasa/internal/storage"
)

const (
	historyPreviewRows      = 24
	historyPreviewBytes     = 96 << 10
	historyPreviewTextBytes = 16 << 10
)

func (s *session) matchesHistoryPreview(preview *storage.HistoryPreview) bool {
	if preview == nil || s.State.ThreadID == "" || s.State.Cwd == "" {
		return false
	}
	thread := agent.SessionKey{Agent: s.kind.Normalized(), Runtime: s.runtimeKey, SessionID: s.State.ThreadID}
	return preview.Session == s.id && preview.Thread == thread && preview.Cwd == s.State.Cwd
}

func (a *App) restoreHistoryPreview() {
	s, preview := a.session, a.historyPreview
	if s.loaded || !s.matchesHistoryPreview(preview) || len(preview.Messages) > historyPreviewRows ||
		a.threadDeleted(s.kind, s.runtimeKey, s.State.ThreadID) {
		return
	}
	raw, err := json.Marshal(preview)
	if err != nil || len(raw) > historyPreviewBytes {
		return
	}
	for _, cached := range preview.Messages {
		if cached.ID == "" || cached.TurnID == "" || cached.Role != "user" && cached.Role != "assistant" {
			continue
		}
		delivery := ""
		if cached.Role == "user" {
			delivery = "sent"
			if len(s.startupMessages) > 0 && s.startupMessages[len(s.startupMessages)-1].TurnID == cached.TurnID {
				delivery = "appended"
			}
		}
		s.startupMessages = append(s.startupMessages, &app.Message{
			ID: cached.ID, NativeID: cached.NativeID, TurnID: cached.TurnID,
			Role: cached.Role, Text: cached.Text, SentAt: cached.SentAt, Done: true, Plan: cached.Plan, Delivery: delivery,
			FinalAnswer: cached.FinalAnswer,
			Images:      slices.Clone(cached.Images),
		})
	}
	if len(s.startupMessages) > 0 {
		view := app.State{Messages: s.startupMessages}
		view.RestoreTimings(s.saved.TurnTimings)
		for _, message := range s.startupMessages {
			if message.Timing != nil && message.Timing.Finished.IsZero() {
				message.Timing = nil
			}
		}
		if !s.saved.AtEnd && s.saved.Anchor != "" {
			if index := historyIndex(s.displayMessages(), s.saved.Anchor); index >= 0 {
				s.list.ScrollTo(index, native.Start)
				s.restoreOffset = true
				return
			}
		}
		s.list.ScrollToEnd()
	}
}

func (a *App) snapshotHistoryPreview(activeTab string) *storage.HistoryPreview {
	s := a.session
	if activeTab != sessionTabID(s.id) || !s.open || s.State.ThreadID == "" || s.State.Cwd == "" {
		return nil
	}
	if !s.loaded || s.recovering || s.State.Incomplete || s.State.NeedsSnapshot {
		if s.matchesHistoryPreview(a.historyPreview) {
			return a.historyPreview
		}
		return nil
	}
	preview := &storage.HistoryPreview{
		Session: s.id, Cwd: s.State.Cwd,
		Thread:   agent.SessionKey{Agent: s.kind.Normalized(), Runtime: s.runtimeKey, SessionID: s.State.ThreadID},
		Messages: make([]storage.PreviewMessage, 0, historyPreviewRows),
	}
	raw, err := json.Marshal(preview)
	if err != nil {
		return nil
	}
	remaining := historyPreviewBytes - len(raw)
	messages := s.conversationMessages()
	end := len(messages)
	if first, last := s.list.Visible(); last >= first && (!s.list.AtEnd() || s.history.messages != nil) {
		if rows := s.displayMessages(); first < len(rows) {
			if anchor := historyIndex(messages, historyIdentity(rows[first])); anchor >= 0 {
				end = min(end, anchor+historyPreviewRows/2+1)
			}
		}
	}
	for index := end - 1; index >= 0 && len(preview.Messages) < historyPreviewRows; index-- {
		message := messages[index]
		if !message.Done || message.ID == "" || message.TurnID == "" || message.ContextCompaction || message.Interaction != nil ||
			message.Tool != nil || s.State.Busy && (s.State.TurnID == "" || message.TurnID == s.State.TurnID) {
			continue
		}
		cached := storage.PreviewMessage{
			ID: historyIdentity(message), NativeID: message.NativeID, TurnID: message.TurnID,
			Role: message.Role, Text: historyPreviewText(message.Text), SentAt: message.SentAt, Plan: message.Plan,
			FinalAnswer: message.FinalAnswer,
		}
		switch message.Role {
		case "user":
			if message.NativeID == "" || message.Delivery != "sent" && message.Delivery != "appended" {
				continue
			}
			if cached.SentAt.IsZero() && message.Timing != nil {
				cached.SentAt = message.Timing.Started
			}
			for _, image := range message.Images {
				if image.Path != "" && len(cached.Images) < attachment.MaxImages {
					cached.Images = append(cached.Images, attachment.Image{Path: image.Path, Name: image.Name})
				}
			}
			if cached.Text == "" && len(cached.Images) == 0 {
				continue
			}
		case "assistant":
			if cached.Text == "" {
				continue
			}
		default:
			continue
		}
		encoded, err := json.Marshal(cached)
		if err != nil || len(encoded)+1 > remaining {
			break
		}
		remaining -= len(encoded) + 1
		preview.Messages = append(preview.Messages, cached)
	}
	if len(preview.Messages) == 0 {
		if s.State.Busy && s.matchesHistoryPreview(a.historyPreview) {
			return a.historyPreview
		}
		return nil
	}
	slices.Reverse(preview.Messages)
	return preview
}

func historyPreviewText(text string) string {
	if len(text) <= historyPreviewTextBytes {
		return text
	}
	end := historyPreviewTextBytes
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end] + "\n\n[显示已截断]"
}
