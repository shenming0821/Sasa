package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/peer"
)

func (a *App) peerRounds() int {
	if n := a.preferences.PeerRounds; n > 0 && n <= 8 {
		return n
	}
	return 3
}

func (a *App) peerRoundSetting(c *native.Context) {
	settingsFieldLabel(c, "智能体往返次数", "每个协作对象分别计数，包含首次派发。可在面板操作中单独设置下一轮。")
	native.Row(c).Gap(6).Children(func() {
		for n := 1; n <= 8; n++ {
			label := fmt.Sprint(n)
			b := selectableActionButton(c, label, n == a.peerRounds()).Padding(6, 10)
			b.Children(func() { native.Text(c, label).FontSize(12) })
			if b.Clicked() {
				previous := a.preferences
				a.preferences.PeerRounds = n
				a.savePreferences(previous)
			}
		}
	})
}

func (a *App) preferredPartner(s *session) string {
	if target := a.findPeer(s.saved.PeerPartner); target != nil && target.reachable() && a.workspaceRoot(target.State.Cwd) == a.workspaceRoot(s.State.Cwd) {
		return s.saved.PeerPartner
	}
	return a.selectedPeers[a.workspaceRoot(s.State.Cwd)]
}

func (a *App) jumpPeer(target *session) {
	if w := a.peerWindows[target]; w != nil {
		if w.IsMinimized() {
			w.Restore()
		}
		w.Show()
		w.Focus()
		return
	}
	a.selectSession(target)
}

func (a *App) duplicatePeer(s *session) {
	bound := a.forSession(s)
	fresh := a.makeSide(s.State.Cwd, s.kind, bound.turnModel())
	fresh.runtimeKey = s.runtimeKey
	fresh.peer.permissions = agent.ThreadPermissions{Policy: s.State.Policy, Sandbox: s.State.Sandbox}
	if fresh.selectedModel == "" {
		fresh.selectedModel = s.State.Model
	}
	fresh.selectedEffort = bound.chosenModelEffort()
	fresh.selectedTier = bound.chosenModelTier()
	fresh.selectedMode = s.selectedMode
	a.sessions = append(a.sessions, fresh)
	a.placeSide(fresh, s)
	a.selectSession(fresh)
	a.startSide(fresh)
}

func (s *session) recordPeerTokens(e agent.Event) {
	var event struct {
		ThreadID, TurnID string
		TokenUsage       struct {
			Total, Last struct{ TotalTokens int64 }
		}
	}
	if json.Unmarshal(e.Params, &event) != nil || event.ThreadID == "" || event.ThreadID != s.State.ThreadID {
		return
	}
	if total := event.TokenUsage.Total.TotalTokens; total > 0 {
		s.saved.TokenTotal = total
	} else if last := event.TokenUsage.Last.TotalTokens; last > 0 && event.TurnID != "" && event.TurnID != s.saved.TokenTurn {
		s.saved.TokenTotal += last
		s.saved.TokenTurn = event.TurnID
	}
}

func peerStatusText(status string) string {
	switch status {
	case "idle":
		return "空闲"
	case "sleeping":
		return "休眠"
	case "starting":
		return "正在连接"
	case "queued":
		return "排队中"
	case "running", "working":
		return "执行中"
	case "unread":
		return "未读"
	case "blocked":
		return "待处理"
	case "replied":
		return "已回复"
	case "failed":
		return "失败"
	case "interrupted":
		return "已中断"
	case "cancelled":
		return "已取消"
	default:
		return "离线"
	}
}

func (a *App) peerOverview(c *native.Context) {
	s := a.board
	if s == nil {
		return
	}
	open := s.open
	native.Modal(c.Key("peer-board"), &open, func() {
		native.Column(c).Width(540).MaxHeight(480).Padding(18).Gap(12).Background(c.Theme().Background).Radius(14).Children(func() {
			native.Row(c).FillWidth().AlignItems(native.Center).Children(func() {
				native.Text(c, "智能体协作").FontSize(16)
				native.Spacer(c)
				if quietButtonText(c, "完成") || c.Shortcut(0, native.KeyEscape) {
					open = false
				}
			})
			native.Scroll(c).FillWidth().MaxHeight(385).Children(func() {
				native.Column(c).FillWidth().Gap(8).Children(func() {
					for _, target := range a.sessions {
						if !target.open || a.workspaceRoot(target.State.Cwd) != a.workspaceRoot(s.State.Cwd) {
							continue
						}
						a.ensurePeer(target)
						row := c.Key(target.id)
						native.Row(row).FillWidth().Gap(6).AlignItems(native.Center).Children(func() {
							native.Column(row).Grow(1).MinWidth(0).Gap(3).Children(func() {
								native.Text(row, target.saved.Alias+" · "+target.title()).FontSize(13).SingleLine()
								usage := "Token 暂无数据"
								if target.saved.TokenTotal > 0 {
									usage = fmt.Sprintf("%d tokens", target.saved.TokenTotal)
								}
								native.Text(row, peerStatusText(target.peerStatus())+" · "+target.peerModelID()+" · "+usage).FontSize(11).TextColor(c.Theme().TextMuted).SingleLine()
							})
							if target != s {
								label := "设为协作对象"
								if s.saved.PeerPartner == target.saved.PeerID {
									label = "取消指定"
								}
								if quietButtonText(row, label) {
									if s.saved.PeerPartner == target.saved.PeerID {
										s.saved.PeerPartner = ""
									} else {
										s.saved.PeerPartner = target.saved.PeerID
									}
								}
								if quietButtonText(row, "@ 提及") {
									a.forSession(s).addDraftPeer(target)
									s.completion.caret = len([]rune(s.State.Draft))
									s.completion.focus = true
									a.jumpPeer(s)
									open = false
								}
							}
							if quietButtonText(row, "前往") {
								a.jumpPeer(target)
								open = false
							}
						})
					}
					native.Text(c, "添加到当前草稿").FontSize(13).Padding(8, 0, 0, 0)
					native.Row(c).Gap(6).Children(func() {
						for _, n := range []int{1, 3, 5, 10} {
							if quietButtonText(c, fmt.Sprintf("最近 %d 轮", n)) {
								a.appendContext(s, fmt.Sprintf("最近 %d 轮", n), &peer.ContextSelection{RecentTurns: n})
								open = false
							}
						}
					})
					for _, ref := range s.peerReferences() {
						native.Row(c.Key(ref.ID)).FillWidth().Gap(6).AlignItems(native.Center).Children(func() {
							native.Text(c, ref.Preview).FontSize(12).SingleLine().Grow(1).MinWidth(0)
							if quietButtonText(c, "引用消息") {
								a.appendContext(s, "消息 · "+ref.Preview, &peer.ContextSelection{Messages: []string{ref.ID}})
								open = false
							}
							if ref.Images > 0 && quietButtonText(c, "引用图片") {
								a.appendContext(s, "", &peer.ContextSelection{Images: []string{ref.ID}})
								open = false
							}
						})
					}
					for _, tab := range a.tabs {
						d := a.files[tab.ID]
						if d == nil || d.root != a.workspaceRoot(s.State.Cwd) || !d.loaded {
							continue
						}
						path, err := filepath.Rel(d.root, d.path)
						if err != nil || !filepath.IsLocal(path) {
							continue
						}
						selection := &peer.ContextSelection{Files: []string{path}}
						label := "文件 " + path
						if d.gitReview != nil {
							selection = &peer.ContextSelection{Diff: d.gitReview.Patch}
							label = "Diff " + path
						}
						if quietButtonText(c.Key(tab.ID), "引用 "+label) {
							a.appendContext(s, label, selection)
							open = false
						}
					}
				})
			})
		})
	})
	if !open {
		a.board = nil
	}
}

func (a *App) mentionItems(q completionQuery) []completionItem {
	if a.endpoint == nil {
		return nil
	}
	var items []completionItem
	for _, addr := range a.addresses(a.session, true) {
		if !addr.Self && !a.hasDraftPeer(addr.ID) && strings.Contains(strings.ToLower(addr.Alias), strings.ToLower(q.query)) {
			items = append(items, completionItem{name: addr.Alias, description: "智能体 · " + addr.Model + " · " + peerStatusText(addr.Status), peerID: addr.ID})
		}
	}
	return items
}

// Chips bind to a stable peer ID. Keep accepting typed aliases at the start
// of a task, with @alias: disambiguating a file with the same name.
func (a *App) dispatchMention() bool {
	root := a.application()
	text := strings.TrimSpace(a.State.Draft)
	if len(a.saved.DraftPeers) == 0 && (root.endpoint == nil || !strings.HasPrefix(text, "@")) {
		return false
	}
	addresses := root.addresses(a.session, true)
	var targets []*session
	for _, recipient := range a.saved.DraftPeers {
		if root.endpoint == nil || !slices.ContainsFunc(addresses, func(addr peer.Address) bool { return !addr.Self && addr.ID == recipient.ID }) {
			a.State.Error = "协作对象不可用：" + recipient.Alias + "，请移除或重新选择"
			return true
		}
		targets = append(targets, root.findPeer(recipient.ID))
	}
	for strings.HasPrefix(text, "@") {
		runes := []rune(text)
		end := fileReferenceTokenEnd(runes, 0)
		name := unescapeFileReferencePath(string(runes[1:end]))
		alias, explicit := strings.CutSuffix(name, ":")
		index := slices.IndexFunc(addresses, func(addr peer.Address) bool { return !addr.Self && strings.EqualFold(addr.Alias, alias) })
		if index < 0 {
			if explicit {
				a.State.Error = "找不到协作对象 " + alias
				return true
			}
			break
		}
		if !explicit {
			if _, err := os.Stat(filepath.Join(a.State.Cwd, name)); err == nil {
				break
			}
		}
		target := root.findPeer(addresses[index].ID)
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
		text = strings.TrimSpace(string(runes[end:]))
	}
	if len(targets) == 0 {
		return false
	}
	if a.State.Busy || len(a.pendingInputs) > 0 {
		a.State.Error = "请在当前任务结束后发送协作请求"
		return true
	}
	task := text
	text, err := a.draftPrompt(text)
	if err != nil {
		a.State.Error = err.Error()
		return true
	}
	if text == "" && len(a.State.DraftImages) > 0 {
		text = "请查看所附图片。"
	}
	if text == "" || len(text) > 64<<10 {
		a.State.Error = "请输入 64 KiB 以内的协作任务"
		return true
	}
	var skills []string
	for _, skill := range a.draftSkills(a.State.Draft) {
		skills = append(skills, skill.Name)
	}
	a.beginHumanBudget()
	for i, target := range targets {
		call := peer.Call{Name: "agent_ask", Arguments: peer.Arguments{Message: text}}
		if len(skills) > 0 {
			call.Context = &peer.ContextSelection{Skills: skills}
		}
		job, _, err := root.acceptPeer(a.session, target, peer.Target{Alias: target.saved.Alias}, call)
		if err != nil || job == nil {
			for _, accepted := range targets[:i] {
				root.drainPeer(accepted)
			}
			a.State.Error = fmt.Sprintf("%d 个请求已受理，%s 派发失败：%v", i, target.saved.Alias, err)
			if i > 0 {
				a.saved.DraftPeers = nil
				for _, dest := range targets[i:] {
					a.addDraftPeer(dest)
				}
				a.State.Draft = task
			}
			return true
		}
		job.images = slices.Clone(a.State.DraftImages)
		job.direct = true
	}
	a.State.Draft, a.State.DraftImages, a.saved.DraftComments = "", nil, nil
	a.saved.DraftPeers, a.saved.DraftReferences = nil, nil
	a.peer.previewReference, a.expandedCodeComment = 0, 0
	a.scheduleSave()
	a.State.Error = ""
	for _, target := range targets {
		root.drainPeer(target)
	}
	return true
}
