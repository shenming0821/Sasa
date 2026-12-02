package ui

import (
	"fmt"
	"reflect"

	"github.com/shenming0821/Sasa/internal/agent"
)

type backendKey struct {
	kind    agent.AgentKind
	runtime string
}

// RegisterBackend is called on the UI thread before Run. Each event stream is
// consumed once; sessions select their transport by Agent and runtime identity.
func (a *App) RegisterBackend(kind agent.AgentKind, runtime string, backend Backend) error {
	kind = kind.Normalized()
	if err := kind.Validate(); err != nil {
		return err
	}
	if backend == nil {
		return fmt.Errorf("Agent 连接不能为空")
	}
	root := a.application()
	if root.win != nil {
		return fmt.Errorf("请在启动窗口前注册 Agent")
	}
	key := backendKey{kind: kind, runtime: runtime}
	if _, exists := root.backends[key]; exists || kind == agent.Codex && runtime == "" {
		return fmt.Errorf("Agent 运行时已注册")
	}
	if reflect.TypeOf(backend).Comparable() && root.backend == backend {
		return fmt.Errorf("同一连接不能注册到多个运行时")
	}
	for _, existing := range root.backends {
		if reflect.TypeOf(existing).Comparable() && existing == backend {
			return fmt.Errorf("同一连接不能注册到多个运行时")
		}
	}
	if root.backends == nil {
		root.backends = make(map[backendKey]Backend)
	}
	root.backends[key] = backend
	return nil
}

func (a *App) sessionBackend() Backend {
	root := a.application()
	kind := a.kind.Normalized()
	if backend := root.backends[backendKey{kind: kind, runtime: a.runtimeKey}]; backend != nil {
		return backend
	}
	if kind == agent.Codex && a.runtimeKey == "" {
		return a.backend
	}
	return nil
}

func (s *session) accepts(e agent.Event) bool {
	return s.acceptsScope(e.Session) && (e.Generation == 0 || e.Generation == s.generation)
}

func (s *session) acceptsScope(key agent.SessionKey) bool {
	if key.Agent == "" && (s.kind.Normalized() != agent.Codex || s.runtimeKey != "") {
		return false
	}
	if key.Agent != "" && (key.Agent.Normalized() != s.kind.Normalized() || key.Runtime != s.runtimeKey) {
		return false
	}
	if key.Runtime != "" && key.Runtime != s.runtimeKey {
		return false
	}
	return key.SessionID == "" || key.SessionID == s.State.ThreadID
}
