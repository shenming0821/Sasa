package app

// DisplayRow keeps the original members so pruning a single command does
// not charge or release an entire row.
type DisplayRow struct {
	Message           *Message
	Commands, Changes []*Message
}

func HiddenConversationMessage(m *Message) bool {
	return m.Role == "assistant" && m.Text == "" || m.TaskList != nil && len(m.TaskList.Steps) == 0
}

// GroupMessages is shared by the live projection and the history window.
func GroupMessages(messages []*Message) []DisplayRow {
	var rows []DisplayRow
	var pendingChanges []*Message
	var turnQuestion *Message
	commandRow := -1
	turn, parent := "", ""
	flushChanges := func(final bool) {
		if len(pendingChanges) == 0 {
			return
		}
		// The summary stays hidden until its turn finishes streaming; reaching
		// the next question also proves the turn is over.
		if !final || turnQuestion == nil || turnQuestion.Timing == nil || !turnQuestion.Timing.Finished.IsZero() {
			rows = append(rows, DisplayRow{Message: pendingChanges[0], Changes: pendingChanges})
		}
		pendingChanges = nil
	}
	for _, m := range messages {
		if HiddenConversationMessage(m) {
			continue
		}
		if m.Role == "user" && (turnQuestion == nil || m.TurnID == "" || m.TurnID != turnQuestion.TurnID) {
			flushChanges(false)
			turnQuestion = m
		}
		command := groupableTool(m)
		change := ChangeRecord(m)
		owner := ""
		if m.Tool != nil {
			owner = m.Tool.ParentToolID
		}
		if !command && !change || m.TurnID != turn || owner != parent {
			commandRow = -1
		}
		turn, parent = m.TurnID, owner
		// Between body messages, interleaved commands update their own row,
		// while successful edits collect into one card at the end of the turn.
		// Keep each row's first ID for saved anchors.
		switch {
		case command:
			if commandRow < 0 {
				commandRow = len(rows)
				rows = append(rows, DisplayRow{Message: m})
			}
			rows[commandRow].Commands = append(rows[commandRow].Commands, m)
		case change:
			pendingChanges = append(pendingChanges, m)
		default:
			rows = append(rows, DisplayRow{Message: m})
		}
	}
	flushChanges(true)

	return rows
}

func ChangeRecord(message *Message) bool {
	return message.Role == "tool" && message.Interaction == nil && message.Tool != nil &&
		message.Tool.Kind == "fileChange" && message.Tool.Status == "completed" && len(message.Tool.Changes) > 0
}

func groupableTool(message *Message) bool {
	if message.Role != "tool" || message.Interaction != nil || message.Tool == nil {
		return false
	}
	switch message.Tool.Kind {
	case "commandExecution", "mcpToolCall", "dynamicToolCall", "webSearch":
		return true
	}
	return false
}

type RowBudget struct {
	members map[*Message]int
	sizes   []int
	Count   int
}

func NewRowBudget(rows []DisplayRow) RowBudget {
	budget := RowBudget{members: make(map[*Message]int), sizes: make([]int, len(rows)), Count: len(rows)}
	for i, row := range rows {
		members := row.Commands
		if len(members) == 0 {
			members = row.Changes
		}
		if len(members) == 0 {
			members = []*Message{row.Message}
		}
		for _, m := range members {
			budget.members[m] = i
		}
		budget.sizes[i] = len(members)
	}
	return budget
}

func (budget *RowBudget) Drop(m *Message) {
	if i, ok := budget.members[m]; ok {
		budget.sizes[i]--
		if budget.sizes[i] == 0 {
			budget.Count--
		}
	}
}
