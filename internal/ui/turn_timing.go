package ui

import (
	"fmt"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/app"
)

func (s *session) animateProcesses(c *native.Context) map[string]native.Element {
	motions := make(map[string]native.Element)
	progress := make(map[string]float32)
	for _, message := range s.conversationMessages() {
		if message.Role != "user" || message.Timing == nil {
			continue
		}
		open := message.Timing.Finished.IsZero() || s.expandedProcesses[message.ID]
		target := float32(0)
		if open {
			target = 1
		}
		motion := native.Box(c.Key("turn-process-motion:"+message.ID)).Size(0, 0)
		motions[message.ID] = motion
		progress[message.ID] = motion.AnimateTo("open", target, disclosureAnimation)
	}
	s.processProgress = progress
	return motions
}

func (s *session) processScale(id string) float32 {
	if progress, exists := s.processProgress[id]; exists {
		return progress
	}
	if s.expandedProcesses[id] {
		return 1
	}
	return 0
}

func timingText(timing *app.TurnTiming, now time.Time) string {
	if timing == nil || timing.Started.IsZero() {
		return ""
	}
	prefix, end := "已处理 ", now
	if !timing.Finished.IsZero() {
		prefix, end = "用时 ", timing.Finished
	}
	seconds := max(0, int(end.Sub(timing.Started)/time.Second))
	if seconds >= 3600 {
		return fmt.Sprintf("%s%d小时 %d分钟 %d秒", prefix, seconds/3600, seconds/60%60, seconds%60)
	}
	if seconds >= 60 {
		return fmt.Sprintf("%s%d分钟 %d秒", prefix, seconds/60, seconds%60)
	}
	return fmt.Sprintf("%s%d秒", prefix, seconds)
}

// Codex can send the explanation and its proposed plan as separate items.
func explicitResult(m *app.Message) bool {
	return m.Role == "assistant" && m.Text != "" && (m.Plan || m.FinalAnswer)
}

func (s *session) turnProcess(question *app.Message) (bool, string) {
	inTurn, pendingReply, hasProcess := false, false, false
	var summary toolSummary
	for _, message := range s.conversationMessages() {
		if message.Role == "user" {
			if inTurn {
				if question.TurnID != "" && message.TurnID == question.TurnID {
					continue
				}
				break
			}
			inTurn = message == question
			continue
		}
		if !inTurn || message.ContextCompaction {
			continue
		}
		if question.TurnID != "" && message.TurnID != "" && message.TurnID != question.TurnID {
			break
		}
		if message.Role != "assistant" {
			hasProcess = hasProcess || !app.ChangeRecord(message)
			if message.Tool != nil && message.Interaction == nil {
				summary.add(message.Tool)
			}
			continue
		}
		// An unmarked reply becomes progress only when another reply follows.
		if message.Text != "" {
			hasProcess = hasProcess || pendingReply
			pendingReply = !explicitResult(message)
		}
	}
	return hasProcess, summary.text()
}

func (s *session) turnTiming(c *native.Context, message *app.Message, motions ...native.Element) {
	timing := message.Timing
	if text := timingText(timing, time.Now()); text != "" {
		hasProcess, summary := false, ""
		if !timing.Finished.IsZero() {
			hasProcess, summary = s.turnProcess(message)
		}
		native.Column(c).FillWidth().Gap(10).Children(func() {
			native.Row(c).FillWidth().MinWidth(0).Gap(8).AlignItems(native.Center).Children(func() {
				if hasProcess {
					label := "展开"
					if s.expandedProcesses[message.ID] {
						label = "收起"
					}
					button := native.ButtonBase(c).Label(label + "执行过程 " + message.ID).
						Role(native.RoleDisclosure).Expanded(s.expandedProcesses[message.ID]).Padding(0).Gap(8).AlignItems(native.Center).
						MinWidth(0)
					if summary != "" {
						button.Tooltip(summary)
					}
					if button.Clicked() {
						if s.expandedProcesses == nil {
							s.expandedProcesses = make(map[string]bool)
						}
						s.expandedProcesses[message.ID] = !s.expandedProcesses[message.ID]
						if len(motions) > 0 && motions[0].Valid() {
							s.processProgress[message.ID] = animateDisclosure(motions[0], "open", s.expandedProcesses[message.ID])
						}
						label = "展开"
						if s.expandedProcesses[message.ID] {
							label = "收起"
						}
						button.Label(label + "执行过程 " + message.ID).Expanded(s.expandedProcesses[message.ID])
						c.AnimationFrame()
					}
					color := c.Theme().TextMuted
					if button.Hovered() || button.FocusVisible() {
						color = c.Theme().Text
					}
					button.TextColor(color).Children(func() {
						native.Text(c, text).FontSize(13).SingleLine().Shrink(0)
						if summary != "" {
							native.Text(c, "· "+summary).FontSize(12).SingleLine().MinWidth(0)
						}
						timingChevron(c).Label("执行过程箭头 " + message.ID).
							Shrink(0).
							Rotate(-90 * (1 - s.processScale(message.ID)))
					})

				} else {
					native.Text(c, text).FontSize(13).TextColor(c.Theme().TextMuted).SingleLine().Shrink(0)
					if summary != "" {
						native.Text(c, "· "+summary).FontSize(12).TextColor(c.Theme().TextMuted).SingleLine().MinWidth(0)
					}
				}
			})
			native.Box(c).FillWidth().Height(1).Background(c.Theme().Border.Alpha(.6))
		})
	}
}

// The plan may finish before its explanation. Hold matching fragments until
// a revision diverges, including a trailing newline stripped by item/completed.
func repeatsPlan(previous, current *app.Message) bool {
	if previous == nil || !current.Plan {
		return false
	}
	if current.Done {
		return previous.Text == current.Text
	}
	return strings.HasPrefix(strings.TrimSpace(previous.Text), strings.TrimSpace(current.Text))
}

func (s *session) visibleConversationMessages() []*app.Message {
	messages := s.conversationMessages()
	var visible []*app.Message
	var previousPlan *app.Message
	s.repeatedPlan, s.originalPlan = nil, nil
	for start := 0; start < len(messages); {
		message := messages[start]
		priorPlan := previousPlan
		previousPlan = nil
		if message.Role != "user" {
			visible = append(visible, message)
			start++
			continue
		}
		end := start + 1
		for end < len(messages) && (messages[end].Role != "user" || message.TurnID != "" && messages[end].TurnID == message.TurnID) {
			end++
		}
		if message.Timing == nil {
			visible = append(visible, messages[start:end]...)
			start = end
			continue
		}
		if message.Timing.Finished.IsZero() {
			for _, candidate := range messages[start:end] {
				if !repeatsPlan(priorPlan, candidate) {
					visible = append(visible, candidate)
				}
			}
			start = end
			continue
		}
		// Finished turns pin the final reply after the process, matching the
		// collapsed view; tool records otherwise expand below the answer.
		folded := !s.expandedProcesses[message.ID] && s.processProgress[message.ID] <= 0
		foreignTurn := false
		for _, candidate := range messages[start+1 : end] {
			if message.TurnID != "" && candidate.Role != "user" && candidate.TurnID != "" && candidate.TurnID != message.TurnID {
				foreignTurn = true
				break
			}
		}
		if foreignTurn {
			visible = append(visible, messages[start:end]...)
			start = end
			continue
		}
		visible = append(visible, message)
		resultIndex := -1
		for index, candidate := range messages[start+1 : end] {
			if candidate.Role == "assistant" && !candidate.ContextCompaction && candidate.Text != "" {
				resultIndex = index
			}
		}
		var results []*app.Message
		for index, candidate := range messages[start+1 : end] {
			if index == resultIndex || explicitResult(candidate) {
				results = append(results, candidate)
				continue
			}
			if !folded || candidate.ContextCompaction || app.ChangeRecord(candidate) || candidate.Role == "user" || candidate.TaskList != nil {
				visible = append(visible, candidate)
			}
		}
		// History may deliver the plan before the accompanying final answer.
		// Keep identical plans at their first position across follow-up explanations.
		if len(results) == 2 && results[0].Plan && results[1].FinalAnswer {
			results[0], results[1] = results[1], results[0]
		}
		if n := len(results); n > 0 && results[n-1].Plan && results[n-1].Done {
			previousPlan = results[n-1]
		}
		if len(results) == 2 && results[0].FinalAnswer && previousPlan != nil && repeatsPlan(priorPlan, previousPlan) {
			s.repeatedPlan, s.originalPlan = previousPlan, priorPlan
			previousPlan = priorPlan
			results = results[:1]
		}
		visible = append(visible, results...)
		start = end
	}
	return visible
}

func (a *App) conversationTimings(rows []conversationRow) map[int]*app.TurnTiming {
	timings := make(map[int]*app.TurnTiming)
	current := -1
	for index, row := range rows {
		if row.message.Role == "user" && row.message.Timing != nil {
			current = index
			if timing := row.message.Timing; timing != nil && !timing.Finished.IsZero() {
				timings[index] = timing
			}
		}
	}
	if a.State.Busy && current >= 0 {
		if timing := rows[current].message.Timing; timing != nil && timing.Finished.IsZero() {
			timings[current] = timing
		}
	}
	return timings
}
