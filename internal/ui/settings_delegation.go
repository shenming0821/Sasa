package ui

import (
	"os"

	native "github.com/egoist/mygo/ui"
	"github.com/shenming0821/Sasa/internal/agent"
)

func (a *App) delegationEnabledSetting(c *native.Context) {
	native.Row(c).FillWidth().Gap(16).AlignItems(native.Center).Children(func() {
		native.Column(c).Grow(1).MinWidth(0).Gap(5).Children(func() {
			settingsFieldLabel(c, "启用本机委派", "允许会话创建本机子任务。已创建的任务可继续执行。")
		})
		enabled := !a.preferences.DelegationDisabled
		if native.Switch(c, &enabled).Label("切换启用本机委派").Changed() {
			previous := a.preferences
			a.preferences.DelegationDisabled = !enabled
			a.savePreferences(previous)
		}
	})
}

func (a *App) delegationModelPreference(kind agent.AgentKind) *string {
	if kind == agent.Claude {
		return &a.preferences.DelegationClaudeModel
	}
	return &a.preferences.DelegationCodexModel
}

func (a *App) delegationModelSetting(c *native.Context, kind agent.AgentKind) {
	title := "Codex 默认委派模型"
	if kind == agent.Claude {
		title = "Claude 默认委派模型"
	}
	var target delegationTarget
	for _, candidate := range a.delegationRuntimes() {
		if candidate.kind == kind {
			target = candidate
			break
		}
	}
	cwd := a.workspaceCwd()
	if cwd == "" {
		cwd, _ = os.UserHomeDir()
	}
	key := agent.CacheKey{Agent: kind, Runtime: target.runtime, Cwd: cwd}
	backend := target.backend
	entry := a.modelCatalogs[key.ModelCatalogKey()]
	var models []agent.Model
	if entry != nil {
		models = entry.models
	}
	value := a.delegationModelPreference(kind)
	label := "自动选择"
	if *value != "" {
		label = modelDisplayName(models, *value)
	}
	native.Row(c).FillWidth().Gap(12).AlignItems(native.Center).Children(func() {
		native.Column(c).Grow(1).MinWidth(0).Gap(5).Children(func() {
			settingsFieldLabel(c, title, "")
		})
		trigger := treeButton(c, "选择"+title).Width(190).Shrink(0).Height(32).Padding(0, 10).Border(1, c.Theme().Border)
		trigger.Children(func() {
			native.Text(c, label).FontSize(12).SingleLine().Grow(1).MinWidth(0)
			native.Icon(c, chevron).Size(12, 12)
		})
		open := a.delegationPicker == kind
		if trigger.Clicked() {
			a.resetSettingsPickers()
			open = !open
			if open {
				a.delegationPicker = kind
				a.loadModelCatalogFor(key, backend, false, nil)
				entry = a.modelCatalogs[key.ModelCatalogKey()]
			}
		}
		native.PopoverBase(c, trigger, &open, func(panel native.Element) {
			theme := c.Theme()
			panel.Width(280).Padding(4).Margin(4, 0, 0, 0).Radius(8).Background(theme.Background).
				Border(1, theme.Border).Shadow(0, 6, 20, 0, native.RGBA(0, 0, 0, .18))
			native.Column(c).FillWidth().Gap(4).Children(func() {
				a.delegationModelMenu(c, key, backend, entry, value)
			})
		})
		if !open && a.delegationPicker == kind {
			a.delegationPicker = ""
		}
	})
}

func (a *App) delegationModelMenu(c *native.Context, key agent.CacheKey, backend Backend, entry *modelCatalogEntry, value *string) {
	theme := c.Theme()
	_, connected := backend.(modelCatalog)
	loading := entry != nil && entry.loading
	native.Row(c).FillWidth().Padding(0, 4, 0, 8).AlignItems(native.Center).Children(func() {
		native.Text(c, "委派模型").FontSize(12).TextColor(theme.TextMuted).Grow(1)
		refresh := quietIconButton(c.Key("refresh"), "刷新委派模型").Size(26, 26).Disabled(!connected || loading)
		refresh.Children(func() {
			if loading {
				native.Spinner(c).Size(14, 14)
			} else {
				native.Icon(c, refreshProjectIcon).Size(14, 14)
			}
		})
		if refresh.Clicked() {
			a.loadModelCatalogFor(key, backend, true, nil)
		}
	})
	row := func(id, name string) {
		button := treeButton(c.Key("delegation-model:"+id), "委派模型 "+name).FillWidth().Padding(8).Gap(6)
		button.Children(func() {
			native.Text(c, name).FontSize(12).Grow(1).MinWidth(0).SingleLine()
			if *value == id {
				native.Icon(c, checkIcon).Size(14, 14)
			}
		})
		if button.Clicked() {
			previous := a.preferences
			*value = id
			a.delegationPicker = ""
			a.savePreferences(previous)
			c.Invalidate()
		}
	}
	row("", "自动选择")
	if !connected {
		native.Text(c, "运行时未连接").FontSize(11).TextColor(theme.TextMuted).Padding(4, 8)
		return
	}
	if entry == nil {
		return
	}
	if entry.error != "" {
		native.Text(c, entry.error).FillWidth().FontSize(11).TextColor(theme.Danger).Padding(4, 8)
	}
	native.Scroll(c).FillWidth().MaxHeight(240).Children(func() {
		native.Column(c).FillWidth().Children(func() {
			for _, model := range entry.models {
				if availableModel(model) {
					name := model.DisplayName
					if name == "" {
						name = model.Model
					}
					row(model.Model, name)
				}
			}
		})
	})
}

func (a *App) delegationOpenSetting(c *native.Context) {
	selection := 0
	if a.preferences.DelegationOpenInMain {
		selection = 1
	}
	native.Row(c).FillWidth().Gap(12).AlignItems(native.Center).Children(func() {
		native.Column(c).Grow(1).MinWidth(0).Gap(5).Children(func() {
			settingsFieldLabel(c, "子会话打开位置", "")
		})
		theme := c.Theme()
		control := native.SegmentedBase(c.Key("delegation-open-location"), &selection, 2)
		control.Track.Label("子会话打开位置").Shrink(0).Padding(2).Gap(2).Radius(8).
			Background(theme.Text.Alpha(.05)).Border(1, theme.Border).Children(func() {
			for index, label := range []string{"侧栏", "主视图"} {
				button := control.Segment(index).Label(label).Height(28).Padding(0, 9).Radius(5).TextColor(theme.TextMuted)
				settingsSelectionFace(button, theme, index == selection)
				button.Children(func() { native.Text(c, label).FontSize(12).SingleLine() })
			}
		})
	})
	if openInMain := selection == 1; openInMain != a.preferences.DelegationOpenInMain {
		previous := a.preferences
		a.preferences.DelegationOpenInMain = openInMain
		a.savePreferences(previous)
		c.Invalidate()
	}
}
