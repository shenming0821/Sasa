package app

import "github.com/shenming0821/Sasa/internal/agent"

// EventBatch reuses the message lookup and display budget across consecutive
// deltas on the UI thread. The caller owns the batch and does not edit the
// messages between Apply calls.
type EventBatch struct {
	state        *State
	items        map[string]*Message
	displayBytes int
	rowsChanged  bool
}

func (s *State) EventBatch() EventBatch {
	return EventBatch{state: s}
}

func (b *EventBatch) Apply(event agent.Event) {
	s := b.state
	if !IsStreamDelta(event) {
		b.items = nil
		s.Apply(event)
		return
	}
	if b.items == nil {
		b.items = make(map[string]*Message, len(s.Messages))
		b.displayBytes = 0
		for _, message := range s.Messages {
			if b.items[message.ID] == nil {
				b.items[message.ID] = message
			}
			b.displayBytes += message.DisplayBytes()
		}
	}
	b.rowsChanged = false
	s.apply(event, b)
	if b.displayBytes > MaxDisplayBytes || b.rowsChanged && len(s.Messages) > MaxMessages {
		length := len(s.Messages)
		s.limitDisplayBytes(b.displayBytes)
		if len(s.Messages) != length {
			b.items = nil
		}
	}
}

func IsStreamDelta(event agent.Event) bool {
	if len(event.ID) != 0 || event.Err != nil {
		return false
	}
	switch event.Method {
	case "item/agentMessage/delta", "item/plan/delta", "item/commandExecution/outputDelta", "item/fileChange/outputDelta":
		return true
	}
	return false
}

func (s *State) streamItem(id, role string, batch *EventBatch) *Message {
	if batch == nil {
		return s.item(id, role)
	}
	if message := batch.items[id]; message != nil {
		batch.rowsChanged = HiddenConversationMessage(message) || message.Role == "tool" && message.Tool == nil
		return message
	}
	batch.rowsChanged = true
	message := &Message{ID: id, Role: role}
	s.Messages = append(s.Messages, message)
	batch.items[id] = message
	batch.displayBytes += message.DisplayBytes()
	return message
}
