package ui

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/shenming0821/Sasa/internal/agent"
	"github.com/shenming0821/Sasa/internal/app"
	"github.com/shenming0821/Sasa/internal/peer"
)

func (a *App) preferredPeerModel(kind agent.AgentKind) string {
	key := modelPreferenceKey(kind, a.agentRuntime(kind))
	if model := a.peerDefaults[key]; model != "" {
		return model
	}
	return a.lastModels[key]
}

// Match the provider ID first. A shorthand must identify one visible model,
// even when two providers use the same display name.
func peerModel(models []agent.Model, name string) (agent.Model, error) {
	var exact, family []agent.Model
	var available []string
	separators := strings.NewReplacer("-", "", "_", "", " ", "")
	normalize := func(value string) string {
		return strings.ToLower(separators.Replace(value))
	}
	query := normalize(name)
	for _, model := range models {
		if !availableModel(model) {
			continue
		}
		if model.Model == name {
			return model, nil
		}
		available = append(available, model.Model)
		short := shortModel(model.Model)
		label := modelButtonLabel(model.DisplayName)
		base, _, _ := strings.Cut(label, " ")
		familyID := short
		if suffix := strings.LastIndexAny(short, "-_ "); suffix > 0 {
			familyID = short[:suffix]
		}
		switch {
		case query != "" && (normalize(short) == query || normalize(label) == query || normalize(model.DisplayName) == query):
			exact = append(exact, model)
		case strings.Contains(query, ".") && (normalize(base) == query || normalize(familyID) == query):
			family = append(family, model)
		}
	}
	if len(exact) == 0 {
		exact = family
	}
	if len(exact) == 1 {
		return exact[0], nil
	}
	if len(exact) > 1 {
		available = nil
		for _, model := range exact {
			available = append(available, model.Model)
		}
		return agent.Model{}, fmt.Errorf("模型 %q 有多个匹配，请指定完整 ID：%s", name, strings.Join(available, ", "))
	}
	return agent.Model{}, fmt.Errorf("找不到模型 %q，可用模型：%s", name, strings.Join(available, ", "))
}

// A cold catalog uses the same asynchronous request as the model picker. The
// caller rechecks the originating thread and turn before creating any tabs.
func (a *App) resolvePeerTarget(root string, t peer.Target, resume func()) (peer.Target, bool, error) {
	kind := agent.AgentKind(t.Runtime)
	key := agent.CacheKey{Agent: kind, Runtime: a.agentRuntime(kind), Cwd: root}
	bound := a.forSession(&session{kind: kind, runtimeKey: key.Runtime, State: app.New(root)})
	backend := bound.sessionBackend()
	if backend == nil {
		return t, false, errors.New("目标 Runtime 不可用")
	}
	entry := a.modelCatalogs[key.ModelCatalogKey()]
	if resume != nil && (entry == nil || !entry.loaded) {
		bound.loadModels()
		entry = a.modelCatalogs[key.ModelCatalogKey()]
		if entry != nil && entry.loading {
			entry.onLoaded = append(entry.onLoaded, resume)
			return t, true, nil
		}
	}
	if entry == nil || !entry.loaded {
		if entry != nil && entry.error != "" {
			return t, false, errors.New(entry.error)
		}
		return t, false, errors.New("目标模型列表尚不可用")
	}
	if t.Model == "" {
		t.Model = a.preferredPeerModel(kind)
	}
	if t.Model == "" {
		t.Model = catalogDefaultModel(entry.models)
		if t.Model == "" && kind == agent.Claude {
			for _, model := range entry.models {
				if availableModel(model) {
					t.Model = model.Model
					break
				}
			}
		}
	}
	model, err := peerModel(entry.models, t.Model)
	if err != nil {
		return t, false, err
	}
	t.Model = model.Model
	if t.Effort != "" {
		var levels []string
		for _, option := range model.SupportedReasoningEfforts {
			levels = append(levels, option.ReasoningEffort)
		}
		if !slices.Contains(levels, t.Effort) {
			return t, false, fmt.Errorf("%s 不支持推理强度 %q，可用选项：%s", t.Model, t.Effort, strings.Join(levels, ", "))
		}
		if pinner, ok := backend.(interface{ PinnedEffort(string) string }); ok {
			if pin := pinner.PinnedEffort(root); pin != "" && pin != t.Effort {
				return t, false, fmt.Errorf("目标 Runtime 已固定推理强度为 %s", pin)
			}
		}
	}
	return t, false, nil
}
