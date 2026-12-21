package ui

import (
	"fmt"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
)

func (a *App) mcpElicitationCard(c *native.Context, r *app.Interaction) {
	t := c.Theme()
	request := r.Request
	approval, isApproval := request.MCPApproval()
	title := "MCP 服务请求输入"
	switch {
	case isApproval:
		title = "需要批准 MCP 工具调用"
	case request.Mode == agent.ElicitationURL:
		title = "MCP 服务需要打开链接"
	}
	card := native.Column(c.Key("mcp-elicitation")).Label(title).FillWidth().Gap(10).Padding(14).Radius(12).
		Border(1, t.Border.Alpha(.6)).Background(t.Surface).Clip()
	if r.Active() {
		card.DrawOver(func(painter *native.Painter, bounds native.Rect) {
			painter.Fill(native.Rect{X: bounds.X, Y: bounds.Y, W: 3, H: bounds.H}, t.Warning, 0)
		})
	}
	card.Children(func() {
		native.Row(c.Key("header")).FillWidth().Gap(8).Children(func() {
			native.Text(c, title).FontSize(14).FontWeight(600).Grow(1)
			native.Text(c, r.Status).FontSize(11).TextColor(t.TextMuted)
		})
		detailText(c, "MCP 服务", request.ServerName)
		if isApproval {
			tool := approval.ToolName
			if approval.ToolTitle != "" && approval.ToolTitle != approval.ToolName {
				tool = approval.ToolTitle + " (" + approval.ToolName + ")"
			}
			detailText(c, "工具", tool)
			detailText(c, "工具说明", approval.ToolDescription)
			detailText(c, "请求说明", request.Message)
			a.mcpApprovalParams(c, approval)
		} else if request.Mode == agent.ElicitationForm {
			detailText(c, "请求说明", request.Message)
		}
		if !r.Active() && r.Status != "发送待核验" {
			detailText(c, "处理结果", r.Outcome)
			if r.Outcome == "" {
				native.Text(c, "此请求已结束。").FontSize(12).TextColor(t.TextMuted)
			}
			return
		}
		disabled := r.Status != "待处理"
		switch request.Mode {
		case agent.ElicitationForm:
			if isApproval {
				a.mcpApprovalActions(c, r, approval, disabled)
			} else {
				a.mcpFormActions(c, r, disabled)
			}
		case agent.ElicitationURL:
			a.mcpURLActions(c, r, disabled)
		}
		if r.Error != "" && r.InvalidQuestion == "" {
			native.Text(c, r.Error).FontSize(12).TextColor(t.Danger)
		}
	})
}

func (a *App) mcpApprovalParams(c *native.Context, approval agent.MCPApproval) {
	t := c.Theme()
	if len(approval.Params) > 0 {
		native.Text(c, "工具参数").FontSize(11).TextColor(t.TextMuted)
		native.Scroll(c).Label("工具参数").FillWidth().MaxHeight(180).Children(func() {
			native.Column(c).FillWidth().Gap(8).Children(func() {
				for index, param := range approval.Params {
					native.Column(c.Key(fmt.Sprintf("param-%d", index))).FillWidth().Gap(2).Children(func() {
						native.Text(c, param.DisplayName).FontSize(11).FontWeight(600).TextColor(t.TextMuted)
						native.Text(c, pretty(param.Value)).Selectable().Font(a.codeFontFamily()).FontSize(12).FillWidth()
					})
				}
			})
		})
		return
	}
	if len(approval.ToolParams) > 0 && string(approval.ToolParams) != "null" {
		native.Scroll(c).Label("工具参数").FillWidth().MaxHeight(180).Children(func() {
			native.Column(c).FillWidth().Gap(4).Children(func() {
				native.Text(c, "工具参数").FontSize(11).TextColor(t.TextMuted)
				native.Text(c, pretty(approval.ToolParams)).Selectable().Font(a.codeFontFamily()).FontSize(12).FillWidth()
			})
		})
	}
}

func (a *App) mcpApprovalActions(c *native.Context, r *app.Interaction, approval agent.MCPApproval, disabled bool) {
	actions := []struct {
		label, detail string
		response      any
	}{
		{"允许本次", "只允许本次工具调用", map[string]any{"action": "accept", "content": map[string]any{}}},
	}
	if approval.AllowsSession {
		actions = append(actions, struct {
			label, detail string
			response      any
		}{"本会话允许", "在当前会话中记住对此工具的允许", map[string]any{
			"action": "accept", "content": map[string]any{},
			"_meta": map[string]any{"persist": "session"},
		}})
	}
	if approval.AllowsAlways {
		actions = append(actions, struct {
			label, detail string
			response      any
		}{"始终允许", "请求保存此工具的持久允许规则，以 Codex 写入结果为准", map[string]any{
			"action": "accept", "content": map[string]any{},
			"_meta": map[string]any{"persist": "always"},
		}})
	}
	actions = append(actions,
		struct {
			label, detail string
			response      any
		}{"拒绝本次", "拒绝本次调用，任务可以继续", map[string]any{"action": "decline"}},
		struct {
			label, detail string
			response      any
		}{"拒绝并停止", "拒绝本次调用并中断当前任务", map[string]any{"action": "cancel"}},
	)
	t := c.Theme()
	for _, action := range actions {
		native.Column(c).FillWidth().Gap(2).Children(func() {
			if actionButton(c, action.label).Disabled(disabled).Clicked() {
				a.respond(r, action.response)
			}
			native.Text(c, action.detail).FontSize(11).TextColor(t.TextMuted)
		})
	}
}

func (a *App) mcpFormActions(c *native.Context, r *app.Interaction, disabled bool) {
	t := c.Theme()
	if len(r.Request.Questions) == 0 {
		native.Text(c, "此请求无需填写字段，请确认或拒绝。").FontSize(12).TextColor(t.TextMuted)
	}
	native.Column(c.Key("mcp-fields")).FillWidth().Gap(12).Children(func() {
		for index, question := range r.Request.Questions {
			a.questionItem(c, r, index, question, disabled)
		}
	})
	native.Row(c.Key("mcp-actions")).FillWidth().Justify(native.End).AlignItems(native.Center).Gap(6).Children(func() {
		cancel := quietButton(c, "取消请求").Height(30).Padding(0, 9).Disabled(disabled)
		cancel.Children(func() {
			native.Text(c, "取消请求").FontSize(12).TextColor(t.TextMuted)
		})
		if cancel.Clicked() {
			a.respond(r, map[string]any{"action": "cancel"})
		}
		decline := quietButton(c, "拒绝").Height(30).Padding(0, 9).Disabled(disabled)
		decline.Children(func() {
			native.Text(c, "拒绝").FontSize(12).TextColor(t.TextMuted)
		})
		if decline.Clicked() {
			a.respond(r, map[string]any{"action": "decline"})
		}
		submit := native.ButtonBase(c).Label("提交回答").Tooltip("提交回答").Height(32).Padding(0, 14).
			Radius(8).Disabled(disabled)
		submit = buttonFace(c, submit, t.Text, t.Text.Mix(t.Background, .12),
			t.Text.Mix(t.Background, .22), 8, 0)
		submit.Children(func() {
			native.Text(c, "提交回答").FontSize(12).FontWeight(600).TextColor(t.Background).SingleLine()
		})
		if submit.Clicked() {
			a.respond(r, nil)
		}
	})
}

func (a *App) mcpURLActions(c *native.Context, r *app.Interaction, disabled bool) {
	t := c.Theme()
	detailText(c, "请求说明", r.Request.Message)
	detailText(c, "链接", r.Request.URL)
	if native.SafeToOpen(r.Request.URL) {
		if actionButton(c, "打开链接").Disabled(disabled).Clicked() {
			c.OpenURLThen(r.Request.URL, func(err error) {
				if err != nil {
					r.Error = "打开链接失败：" + err.Error()
				}
			})
		}
	} else {
		native.Text(c, "此链接协议不受支持，请核验链接内容后再决定是否继续。").FontSize(11).TextColor(t.Danger)
	}
	native.Row(c.Key("mcp-url-actions")).FillWidth().Justify(native.End).AlignItems(native.Center).Gap(6).Children(func() {
		cancel := quietButton(c, "取消请求").Height(30).Padding(0, 9).Disabled(disabled)
		cancel.Children(func() {
			native.Text(c, "取消请求").FontSize(12).TextColor(t.TextMuted)
		})
		if cancel.Clicked() {
			a.respond(r, map[string]any{"action": "cancel"})
		}
		decline := quietButton(c, "拒绝").Height(30).Padding(0, 9).Disabled(disabled)
		decline.Children(func() {
			native.Text(c, "拒绝").FontSize(12).TextColor(t.TextMuted)
		})
		if decline.Clicked() {
			a.respond(r, map[string]any{"action": "decline"})
		}
		accept := native.ButtonBase(c).Label("已完成").Tooltip("已完成链接流程").Height(32).Padding(0, 14).
			Radius(8).Disabled(disabled)
		accept = buttonFace(c, accept, t.Text, t.Text.Mix(t.Background, .12),
			t.Text.Mix(t.Background, .22), 8, 0)
		accept.Children(func() {
			native.Text(c, "已完成").FontSize(12).FontWeight(600).TextColor(t.Background).SingleLine()
		})
		if accept.Clicked() {
			a.respond(r, map[string]any{"action": "accept"})
		}
	})
}
