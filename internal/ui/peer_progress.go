package ui

import (
	"fmt"
	"slices"
	"time"

	native "github.com/egoist/mygo/ui"
)

type peerProgress struct {
	request, message, turn string
	preview, status        string
	target                 *session
	started, finished      time.Time
}

// History is bounded, but a busy agent must never push out a pending task.
func (p *peerSession) trimProgress() {
	for len(p.recent) > 12 {
		i := slices.IndexFunc(p.recent, func(job *peerProgress) bool { return !job.finished.IsZero() })
		if i < 0 {
			break
		}
		p.recent = slices.Delete(p.recent, i, i+1)
	}
}

func (a *App) peerActivity(c *native.Context) {
	p := &a.peer
	if len(p.recent) == 0 {
		return
	}
	t := c.Theme()
	done, failed := 0, 0
	for _, job := range p.recent {
		if !job.finished.IsZero() {
			done++
			if job.status != "replied" {
				failed++
			}
		}
	}
	label := fmt.Sprintf("协作任务 · %d/%d 已结束", done, len(p.recent))
	native.Row(c).FillWidth().AlignItems(native.Center).Padding(0, 4, 4, 4).Children(func() {
		control := newCollapsible(c.Key("toggle"), &p.tasksExpanded)
		b := control.Trigger.Label(label).Padding(5, 6).Gap(6).AlignItems(native.Center).TextColor(t.TextMuted)
		buttonFace(c, b, native.Color{}, t.SurfaceHover, t.SurfacePressed, 6, 0)
		b.Children(func() {
			labelChevron(c, 14).Rotate(-90 * (1 - control.Progress()))
			native.Text(c, label).FontSize(12)
			if failed > 0 {
				native.Text(c, fmt.Sprintf("%d 未完成", failed)).FontSize(12).TextColor(t.Danger)
			}
		})
		native.Spacer(c)
		if p.outstanding == 0 && quietIconButton(c, "清除已结束任务").Size(22, 22).Children(func() {
			native.Icon(c, tabCloseIcon).Size(13, 13)
		}).Clicked() {
			p.recent = nil
			p.tasksExpanded = false
		}
	})
	if !p.tasksExpanded {
		return
	}
	if p.outstanding > 0 {
		c.After(time.Second)
	}
	native.Scroll(c.Key("tasks")).FillWidth().MaxHeight(144).Children(func() {
		native.Column(c).FillWidth().Padding(0, 4, 4, 4).Children(func() {
			for i := len(p.recent) - 1; i >= 0; i-- {
				job := p.recent[i]
				a.peerTaskRow(c.Key(job.request), job)
			}
		})
	})
}

func (a *App) peerTaskRow(c *native.Context, job *peerProgress) {
	status, end, turn := job.status, job.finished, job.turn
	if active := a.pending[job.request]; active != nil {
		status, turn = active.Status, active.Turn
		end = time.Now()
	}
	t := c.Theme()
	color := t.TextMuted
	switch status {
	case "replied":
		color = t.Success
	case "running":
		color = t.Accent
	case "blocked":
		color = t.Warning
	case "failed", "interrupted":
		color = t.Danger
	}
	target := job.target
	name := target.saved.Alias
	label := name + " · " + peerStatusText(status)
	b := quietButton(c, label+" · "+job.preview).Disabled(!target.open).FillWidth().Height(28).
		AlignItems(native.Center).Justify(native.Start).Padding(0, 6).Gap(7)
	b.Children(func() {
		agentIcon(c, target.kind, 14).Shrink(0)
		native.Text(c, name).SingleLine().FontSize(12).MaxWidth(105).TextColor(t.Text)
		native.Text(c, job.preview).SingleLine().Grow(1).MinWidth(0).FontSize(12)
		native.Text(c, peerStatusText(status)).FontSize(11).TextColor(color).Shrink(0)
		native.Text(c, end.Sub(job.started).Truncate(time.Second).String()).FontSize(11).Shrink(0)
	})
	if b.Clicked() {
		a.jumpPeer(target)
		for _, m := range target.State.Messages {
			if m.Role == "user" && (m.ID == job.message || turn != "" && m.TurnID == turn) {
				a.forSession(target).jumpToMessage(historyIdentity(m), nil, native.Start)
				break
			}
		}
	}
}
