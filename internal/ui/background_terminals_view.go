package ui

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
)

type backgroundTerminalLog struct {
	scroll        native.ScrollState
	process, text string
	unread        bool
}

func (a *App) backgroundTerminalsView(c *native.Context, sessionHeight float32) {
	p := a.session.backgroundTerminalDrawer()
	active := p.active
	unverified := !a.session.canObserveBackgroundTerminals() || p.unverified
	_, canStop := a.sessionBackend().(agent.BackgroundTerminalBackend)
	if a.kind.Normalized() == agent.Claude {
		active = a.session.claudeBackgroundTerminals()
		p.updateSelection(active)
	}
	if len(active) == 0 {
		return
	}
	label := "后台终端"
	if !unverified {
		label = fmt.Sprintf("后台终端 · %d 个运行中", len(active))
	}
	theme := c.Theme()
	anchor := native.Row(c).FillWidth().MinWidth(0).Padding(0, 0, 4, 0)
	anchor.Children(func() {
		wasOpen := p.open
		control := newCollapsible(c.Key("toggle"), &p.open)
		if p.open && !wasOpen {
			p.next = time.Time{}
		}
		button := control.Trigger.Label(label).Padding(4, 8).Gap(5).AlignItems(native.Center).TextColor(theme.TextMuted)
		if p.open {
			button.Tooltip("收起后台终端")
		} else {
			button.Tooltip("展开后台终端")
		}
		buttonFace(c, button, native.Color{}, theme.SurfaceHover, theme.SurfacePressed, 6, 0)
		button.Children(func() {
			native.Text(c, label).FontSize(12)
			native.Icon(c, chevron).Size(14, 14).Rotate(-90*(1-control.Progress())).Translate(0, .5)
		})
	})
	if !p.open {
		return
	}
	bounds := anchor.LayoutBounds()
	if bounds.W <= 0 {
		c.AnimationFrame()
		return
	}
	if sessionHeight <= 0 {
		_, sessionHeight = c.Size()
	}
	height := sessionHeight * .4
	native.Overlay(c, func() {
		panel := native.Column(c.Key("drawer")).Label("活动后台终端").
			AttachTo(anchor, native.AnchorTopStart, native.AnchorBottomStart).
			Width(bounds.W).MaxHeight(height).Padding(6).Gap(4).Clip().
			Margin(0, 0, 4, 0).Radius(10).Background(theme.Background).Border(1, theme.Border).
			Shadow(0, 2, 10, 0, native.RGBA(0, 0, 0, .10))
		panel.Children(func() {
			if unverified {
				native.Text(c, "状态待核验").FontSize(12).TextColor(theme.TextMuted).Padding(6)
				return
			}
			a.backgroundTerminalContents(c, p, active, height, canStop)
		})
	})
}

func (a *App) backgroundTerminalContents(c *native.Context, p *backgroundTerminalDrawer, active []agent.BackgroundTerminal, height float32, canStop bool) {
	const rowHeight = 28
	theme := c.Theme()
	selected := active[0]
	if index := slices.IndexFunc(active, func(entry agent.BackgroundTerminal) bool { return entry.ProcessID == p.selected }); index >= 0 {
		selected = active[index]
	}
	listHeight := min(float32(len(active)*rowHeight), min(3*rowHeight, max(rowHeight, height*.34)))
	native.Scroll(c.Key("commands")).Label("运行中的后台命令").FillWidth().Height(listHeight).Shrink(0).Children(func() {
		native.Column(c).FillWidth().Children(func() {
			for _, entry := range active {
				rowContext := c.Key(entry.ProcessID)
				title, _, _ := strings.Cut(entry.Command, "\n")
				if title = strings.TrimSpace(title); title == "" {
					title = "后台命令"
				}
				isSelected := entry.ProcessID == selected.ProcessID
				stopping := p.stopping == entry.ProcessID || p.waitingForExit == entry.ProcessID
				row := native.Row(rowContext).FillWidth().MinWidth(0).Height(rowHeight).Shrink(0).
					AlignItems(native.Center).Padding(0, 4, 0, 0).Radius(6)
				if isSelected {
					row.Background(theme.SurfacePressed)
				}
				row.Children(func() {
					choose := native.ButtonBase(rowContext.Key("select")).Label(title).Tooltip(entry.Command).Grow(1).MinWidth(0).
						FillHeight().Padding(0, 4, 0, 6).Gap(6).AlignItems(native.Center).Justify(native.Start)
					selectedButtonFace(rowContext, choose, isSelected, 6, 0)
					choose.Children(func() {
						native.Text(rowContext, title).Font(a.codeFontFamily()).FontSize(12).SingleLine().MinWidth(0).Grow(1)
						if stopping {
							native.Text(rowContext, "停止中").FontSize(11).Shrink(0).TextColor(theme.TextMuted)
						} else {
							native.Text(rowContext, "●").FontSize(8).Shrink(0).TextColor(theme.Success)
							native.Text(rowContext, "运行中").FontSize(11).Shrink(0).TextColor(theme.TextMuted)
						}
					})
					if choose.Clicked() && !isSelected {
						p.selected, p.stopError = entry.ProcessID, ""
						c.Invalidate()
					}
					if canStop && backgroundTerminalStopButton(rowContext.Key("stop"), title, stopping).
						Disabled(p.stopping != "" || p.waitingForExit != "").Clicked() {
						a.stopBackgroundTerminal(entry)
						c.Invalidate()
					}
				})
			}
		})
	})
	native.Divider(c).Shrink(0)
	native.Text(c, selected.Cwd).Label("工作目录").Tooltip(selected.Cwd).FontSize(11).
		TextColor(theme.TextMuted).SingleLine().MinWidth(0).Shrink(0).Padding(0, 4)
	if p.stopError != "" {
		native.Text(c, p.stopError).FontSize(11).TextColor(theme.Danger).SingleLine().Tooltip(p.stopError).Padding(0, 4)
	}
	a.backgroundTerminalLogView(c.Key(selected.ProcessID), p, selected, height)
}

func backgroundTerminalStopButton(c *native.Context, title string, stopping bool) native.Element {
	label := "停止 " + title
	if stopping {
		label = "正在停止 " + title
	}
	danger := c.Theme().Danger
	button := native.ButtonBase(c).Label(label).Tooltip(label).
		Size(20, 20).Shrink(0).Padding(0).AlignItems(native.Center).Justify(native.Center).
		Radius(4).TextColor(danger)
	buttonFace(c, button, native.Color{}, danger.Alpha(.15), danger.Alpha(.23), 4, 0)
	button.Children(func() {
		native.Icon(c, stopIcon).Size(12, 12).Shrink(0)
	})
	return button
}

func (a *App) backgroundTerminalLogView(c *native.Context, p *backgroundTerminalDrawer, selected agent.BackgroundTerminal, height float32) {
	theme := c.Theme()
	output, truncated := "", false
	if tool := a.session.backgroundTerminalTool(selected.ItemID); tool != nil {
		output, truncated = tool.Output, tool.Truncated
	}
	if log := p.claudeOutput; log != nil && log.process == selected.ProcessID && log.receipt == output && log.recognized {
		output, truncated = log.text, false
	}
	log := &p.log
	if log.process != selected.ProcessID {
		*log = backgroundTerminalLog{process: selected.ProcessID}
	}
	atEnd := log.scroll.Y >= log.scroll.MaxY-1
	if atEnd {
		log.unread = false
	}
	if log.text != output {
		log.text = output
		log.unread = !atEnd
	}
	if atEnd {
		log.scroll.Y = math.MaxFloat32
	}
	native.Box(c).FillWidth().MinHeight(0).MaxHeight(height).Children(func() {
		native.Scroll(c.Key("log")).Label("后台终端输出").FillWidth().MinHeight(0).MaxHeight(height).TrackScroll(&log.scroll).Children(func() {
			native.Column(c).FillWidth().Gap(4).Padding(4, 6).Children(func() {
				if selected.Command != "" {
					native.Text(c, "$ "+selected.Command).Label("完整命令").Selectable().Font(a.codeFontFamily()).FontSize(12).FillWidth()
				}
				if output == "" {
					native.Text(c, "等待输出").FontSize(11).TextColor(theme.TextMuted)
				} else {
					native.Text(c, output).Selectable().Font(a.codeFontFamily()).FontSize(12).FillWidth()
				}
				if truncated {
					native.Text(c, "输出已截断").FontSize(11).TextColor(theme.TextMuted)
				}
			})
		})
		if log.unread && actionButton(c.Key("latest"), "跳到最新").Absolute().Right(8).Bottom(6).Clicked() {
			log.scroll.Y = math.MaxFloat32
			log.unread = false
			c.Invalidate()
		}
	})
}
