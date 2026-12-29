package ui

import "github.com/shenming0821/Sasa/internal/app"

type conversationCache struct {
	projectionKeys             []conversationKey
	projectedRows              []conversationRow
	projectedMessages          []*app.Message
	navigationEntries          []conversationEntry
	repeatedPlan, originalPlan *app.Message
}

type conversationKey struct {
	message                     *app.Message
	role, turn, kind, status    string
	nativeID                    string
	parent                      string
	empty, interaction, changes bool
	finished, expanded, compact bool
	result                      bool
	planText                    string
}

func messageConversationKey(message *app.Message) conversationKey {
	key := conversationKey{
		message: message, nativeID: message.NativeID, role: message.Role, turn: message.TurnID,
		empty: app.HiddenConversationMessage(message), interaction: message.Interaction != nil, compact: message.ContextCompaction,
		result: explicitResult(message),
	}
	if message.Plan {
		key.planText = message.Text
		key.finished = message.Done
	}
	if message.Tool != nil {
		key.kind, key.status = message.Tool.Kind, message.Tool.Status
		key.parent, key.changes = message.Tool.ParentToolID, len(message.Tool.Changes) > 0
	}
	return key
}

func (s *session) conversationUnchanged() bool {
	messages := s.conversationMessages()
	unchanged := len(s.projectionKeys) == len(messages)
	if cap(s.projectionKeys) < len(messages) {
		s.projectionKeys = make([]conversationKey, len(messages))
	} else {
		clear(s.projectionKeys[len(messages):cap(s.projectionKeys)])
		s.projectionKeys = s.projectionKeys[:len(messages)]
	}
	for index, message := range messages {
		key := messageConversationKey(message)
		if message.Role == "user" {
			key.finished = message.Timing != nil && !message.Timing.Finished.IsZero()
			key.expanded = s.expandedProcesses[message.ID] || s.processProgress[message.ID] > 0
		}
		if s.projectionKeys[index] != key {
			unchanged = false
			s.projectionKeys[index] = key
		}
	}
	return unchanged
}
