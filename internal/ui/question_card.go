package ui

import (
	"fmt"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

func (a *App) questionCard(c *native.Context, r *app.Interaction) {
	t := c.Theme()
	request := r.Request
	disabled := r.Status != "待处理"
	native.Column(c.Key("question-card")).Label("提问卡片").FillWidth().Gap(11).Padding(14).Radius(14).
		Border(1, t.Border.Alpha(.75)).Background(t.Surface).
		Shadow(0, 2, 12, 0, native.RGBA(0, 0, 0, .04)).Children(func() {
		native.Row(c.Key("head")).FillWidth().Gap(8).AlignItems(native.Center).Children(func() {
			markBackground := t.Accent.Alpha(.08)
			if a.kind.Normalized() == agent.Claude {
				markBackground = native.Hex("#D97757").Alpha(.12)
			}
			native.Box(c.Key("agent-mark")).Size(26, 26).Radius(8).Background(markBackground).
				AlignItems(native.Center).Justify(native.Center).Children(func() {
				agentBadge(c, a.kind, 16, markBackground, nil)
			})
			native.Column(c.Key("title")).Grow(1).MinWidth(0).Gap(1).Children(func() {
				native.Text(c, a.kind.String()+" 向你提问").FontSize(14).FontWeight(600).LineHeight(1.3).SingleLine()
				subtitle := "需要回答后继续"
				if !request.IsBlocking {
					subtitle = "可稍后回答，任务可以继续"
				}
				native.Text(c, subtitle).FontSize(10.5).TextColor(t.TextMuted).LineHeight(1.3).SingleLine()
			})
			a.questionStatusPill(c, r.Status)
		})

		if request.Cwd != "" {
			native.Row(c.Key("cwd")).FillWidth().Height(32).Padding(0, 4, 0, 10).Gap(6).
				AlignItems(native.Center).Radius(8).Border(1, t.Border.Alpha(.65)).
				Background(t.SurfacePressed.Alpha(.28)).Children(func() {
				native.Icon(c, folderIcon).Size(13, 13).TextColor(t.TextMuted)
				native.Text(c, "工作目录").FontSize(10.5).FontWeight(500).TextColor(t.TextMuted).SingleLine()
				native.Text(c, request.Cwd).Label("工作目录路径").Font(a.codeFontFamily()).
					FontSize(10.5).FontWeight(500).TextColor(t.TextMuted.Mix(t.Text, .38)).
					Grow(1).MinWidth(0).SingleLine().Selectable().Tooltip(request.Cwd)
				copy := quietIconButton(c, "复制工作目录").Size(24, 24)
				copy.Children(func() { native.Icon(c, copyIcon).Size(13, 13) })
				if copy.Clicked() {
					c.WriteClipboard(request.Cwd)
				}
			})
		}

		native.Box(c).FillWidth().Height(1).Background(t.Border.Alpha(.55))

		native.Column(c.Key("questions")).FillWidth().Gap(12).Children(func() {
			for i, q := range request.Questions {
				a.questionItem(c, r, i, q, disabled)
			}
		})

		native.Box(c).FillWidth().Height(1).Background(t.Border.Alpha(.55))

		native.Row(c.Key("actions")).FillWidth().Justify(native.End).AlignItems(native.Center).Gap(6).Children(func() {
			cancel := quietButton(c, "取消").Height(30).Padding(0, 9).Disabled(disabled)
			cancel.Children(func() {
				native.Text(c, "取消").FontSize(12).TextColor(t.TextMuted)
			})
			if cancel.Clicked() {
				a.respond(r, map[string]any{"answers": map[string]any{}})
			}

			submit := native.ButtonBase(c).Label("提交").Tooltip("提交").Height(32).Padding(0, 14).
				Radius(8).Disabled(disabled)
			submit = buttonFace(c, submit, t.Text, t.Text.Mix(t.Background, .12),
				t.Text.Mix(t.Background, .22), 8, 0)
			submit.Children(func() {
				native.Text(c, "提交").FontSize(12).FontWeight(600).TextColor(t.Background).SingleLine()
			})
			if submit.Clicked() {
				a.respond(r, nil)
			}
		})

		if r.Error != "" && r.InvalidQuestion == "" {
			native.Text(c, r.Error).FontSize(11.5).TextColor(t.Danger)
		}
	})
}

func (a *App) questionStatusPill(c *native.Context, status string) native.Element {
	t := c.Theme()
	return native.Row(c.Key("status")).AlignItems(native.Center).Gap(5).Padding(3, 8).
		Radius(99).Background(t.Warning.Alpha(.12)).Children(func() {
		native.Box(c).Size(6, 6).Radius(99).Background(t.Warning)
		native.Text(c, status).FontSize(10.5).FontWeight(600).TextColor(t.Warning).LineHeight(1).SingleLine()
	})
}

func (a *App) questionItem(c *native.Context, r *app.Interaction, index int, q agent.Question, disabled bool) {
	t := c.Theme()
	native.Column(c.Key(q.ID)).FillWidth().Gap(8).Children(func() {
		if q.Header != "" {
			header := q.Header
			if q.Required {
				header += " *"
			}
			native.Text(c, header).FontSize(10).FontWeight(600).TextColor(t.TextMuted).LineHeight(1.4).SingleLine()
		}
		if q.Question != "" {
			native.Text(c, q.Question).FontSize(14).FontWeight(500).LineHeight(1.55).FillWidth()
		}

		if len(q.Options) > 0 {
			role := native.RoleRadioGroup
			if q.MultiSelect {
				role = native.RoleGroup
			}
			native.Column(c.Key("options")).Role(role).FillWidth().Gap(6).Children(func() {
				for optionIndex, option := range q.Options {
					a.questionOption(c, r, index, optionIndex, q, option, disabled)
				}
			})
		}

		if len(q.Options) == 0 || q.IsOther {
			label := "自定义回答"
			if len(q.Options) == 0 {
				label = "回答"
			}
			native.Column(c.Key("answer")).FillWidth().Gap(4).Children(func() {
				native.Text(c, label).FontSize(11).FontWeight(600).
					TextColor(t.TextMuted.Mix(t.Text, .38)).LineHeight(1.4).SingleLine()

				field := native.Column(c.Key("answer-field")).FillWidth().Radius(9).
					Border(1, t.Border).Background(t.Background).FocusRing(false)
				if field.FocusWithin() {
					field.Border(1, t.Accent).DrawOver(func(painter *native.Painter, bounds native.Rect) {
						painter.Stroke(native.Rect{X: bounds.X - 2, Y: bounds.Y - 2, W: bounds.W + 4, H: bounds.H + 4},
							t.Accent.Alpha(.14), 11, 3)
					})
				}
				field.Children(func() {
					placeholder := "输入回答…"
					if q.Type == "number" || q.Type == "integer" {
						placeholder = "输入数字…"
					}
					label := q.Header
					if label == "" {
						label = q.Question
					}
					if label == "" {
						label = q.ID
					}
					input := native.TextInputBase(c, &r.Answers[index]).Label(label+"的回答").
						Placeholder(placeholder).FillWidth().FontSize(13).Padding(8, 10).Radius(9).Disabled(disabled)
					if q.IsSecret {
						input.Password()
					}
					if r.FocusInvalid && r.InvalidQuestion == q.ID {
						input.Focus()
						r.FocusInvalid = false
					}
					if input.Changed() && r.InvalidQuestion == q.ID {
						r.Error, r.InvalidQuestion = "", ""
					}
				})
			})
		}

		if r.InvalidQuestion == q.ID && r.Error != "" {
			native.Text(c, r.Error).FontSize(11.5).TextColor(t.Danger).LineHeight(1.4)
		}
	})
}

func (a *App) questionOption(c *native.Context, r *app.Interaction, questionIndex, optionIndex int,
	q agent.Question, option agent.Option, disabled bool) {
	t := c.Theme()
	selected := r.AnswerSelected(q, option.Label)
	background, hover, pressed := t.Background, t.SurfaceHover, t.SurfacePressed
	border := t.Border.Alpha(.85)
	if selected {
		background, hover, pressed = t.Accent.Alpha(.08), t.Accent.Alpha(.12), t.Accent.Alpha(.16)
		border = t.Accent.Alpha(.72)
	}
	role := native.RoleRadio
	if q.MultiSelect {
		role = native.RoleCheckBox
	}
	button := native.ButtonBase(c.Key(fmt.Sprintf("option-%d", optionIndex))).
		Label(option.Label).Tooltip(option.Label).Role(role).Checked(selected).
		FillWidth().Padding(8, 10).Radius(9).Border(1, border).Disabled(disabled)
	button = buttonFace(c, button, background, hover, pressed, 9, 0)
	button.Children(func() {
		native.Row(c).FillWidth().Gap(8).AlignItems(native.Start).Children(func() {
			questionIndicator(c, q.MultiSelect, selected)
			native.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				native.Text(c, option.Label).FontSize(12.5).FontWeight(600).LineHeight(1.38).FillWidth()
				if option.Description != "" {
					native.Text(c, option.Description).FontSize(11.5).TextColor(t.TextMuted).
						LineHeight(1.45).FillWidth()
				}
			})
		})
	})
	if r.FocusInvalid && r.InvalidQuestion == q.ID && !q.IsOther && optionIndex == 0 {
		button.Focus()
		r.FocusInvalid = false
	}
	if button.Clicked() {
		r.ToggleAnswer(questionIndex, option.Label)
	}
}

func questionIndicator(c *native.Context, multi, selected bool) native.Element {
	t := c.Theme()
	radius := float32(99)
	if multi {
		radius = 4
	}
	background, border := t.Background, t.Border.Mix(t.Text, .22)
	if selected {
		background, border = t.Accent, t.Accent
	}
	indicator := native.Box(c).Size(15, 15).Shrink(0).Margin(1, 0, 0, 0).Radius(radius).
		Border(1.5, border).Background(background).AlignItems(native.Center).Justify(native.Center)
	if selected {
		indicator.Children(func() {
			if multi {
				native.Icon(c, checkIcon).Size(10, 10).TextColor(t.AccentText)
				return
			}
			native.Box(c).Size(5, 5).Radius(99).Background(t.AccentText)
		})
	}
	return indicator
}
