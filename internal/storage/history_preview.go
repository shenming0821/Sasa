package storage

import (
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/attachment"
)

// HistoryPreview is a bounded display copy of the last selected conversation.
type HistoryPreview struct {
	Session  int
	Thread   agent.SessionKey
	Cwd      string
	Messages []PreviewMessage
}

type PreviewMessage struct {
	ID, NativeID, TurnID string
	Role, Text           string
	SentAt               time.Time
	Images               []attachment.Image `json:",omitempty"`
	Plan                 bool               `json:",omitempty"`
	FinalAnswer          bool               `json:",omitempty"`
}
