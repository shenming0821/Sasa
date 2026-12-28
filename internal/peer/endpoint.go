// Package peer routes local agent messages. The HTTP transport never owns a UI
// selection. A credential belongs to exactly one connection.
package peer

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Endpoint struct {
	server  *http.Server
	mu      sync.RWMutex
	clients map[string]*Connection
	invoke  func(context.Context, *Connection, Call) (any, error)
}

type Connection struct {
	Pinned   atomic.Bool
	Ready    atomic.Bool
	endpoint *Endpoint
	token    string
	ID       string
	mu       sync.Mutex
	proofs   map[string]Proof
	changed  chan struct{}
}

type Proof struct{ Thread, Turn, Name string }
type linkKey struct{}
type contextKey struct{}

// Keep queued notes separate from the user's text, commands and attachments.
func WithNotes(ctx context.Context, text string) context.Context {
	return context.WithValue(ctx, contextKey{}, text)
}
func Notes(ctx context.Context) string {
	value, _ := ctx.Value(contextKey{}).(string)
	return value
}

type automaticKey struct{}

func WithAutomatic(ctx context.Context) context.Context {
	return context.WithValue(ctx, automaticKey{}, true)
}

func IsAutomatic(ctx context.Context) bool {
	automatic, _ := ctx.Value(automaticKey{}).(bool)
	return automatic
}

func WithConnection(ctx context.Context, c *Connection) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, linkKey{}, c)
}
func Link(ctx context.Context) *Connection {
	c, _ := ctx.Value(linkKey{}).(*Connection)
	return c
}

func Listen(invoke func(context.Context, *Connection, Call) (any, error)) (*Endpoint, error) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	e := &Endpoint{clients: make(map[string]*Connection), invoke: invoke}
	e.server = &http.Server{Addr: l.Addr().String(), Handler: e, ReadTimeout: 5 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 8192}
	go e.server.Serve(l)
	return e, nil
}

func (e *Endpoint) Close() {
	e.mu.Lock()
	clear(e.clients)
	e.mu.Unlock()
	_ = e.server.Close()
}

func (e *Endpoint) Issue(id string) *Connection {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := &Connection{endpoint: e, token: rand.Text() + rand.Text(), ID: id, proofs: map[string]Proof{}, changed: make(chan struct{})}
	e.clients[c.token] = c
	return c
}
func (c *Connection) Revoke() {
	if c == nil {
		return
	}
	c.endpoint.mu.Lock()
	delete(c.endpoint.clients, c.token)
	c.endpoint.mu.Unlock()
	c.Ready.Store(false)
}
func (c *Connection) Valid() bool {
	if c == nil {
		return false
	}
	c.endpoint.mu.RLock()
	defer c.endpoint.mu.RUnlock()
	return c.endpoint.clients[c.token] == c
}
func (c *Connection) Config(claude bool) map[string]any {
	cfg := map[string]any{"url": "http://" + c.endpoint.server.Addr + "/mcp"}
	headers := map[string]string{"Authorization": "Bearer " + c.token}
	if claude {
		cfg["headers"] = headers
		cfg["type"] = "http"
	} else {
		cfg["http_headers"] = headers
		cfg["tool_timeout_sec"] = 55
	}
	return cfg
}
func (c *Connection) Confirm(id string, p Proof) {
	if c == nil || id == "" || p.Thread == "" || p.Turn == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.proofs) >= 256 {
		clear(c.proofs)
	}
	c.proofs[id] = p
	close(c.changed)
	c.changed = make(chan struct{})
}

// The native item and the HTTP call travel over independent transports.
func (c *Connection) proof(ctx context.Context, id string) (Proof, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for id != "" {
		c.mu.Lock()
		p, ok := c.proofs[id]
		delete(c.proofs, id)
		ch := c.changed
		c.mu.Unlock()
		if ok {
			return p, nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return Proof{}, errors.New("无法核验工具调用来源")
		}
	}
	return Proof{}, errors.New("缺少原生调用标识")
}

type Call struct {
	Name  string
	Proof Proof
	Arguments
}
type Arguments struct {
	Context                  *ContextSelection
	To                       json.RawMessage
	Message, ClientRequestID string
	WaitMS, MaxAutoRounds    *int
}

type ContextSelection struct {
	Messages    []string `json:"messages,omitempty"`
	RecentTurns int      `json:"recentTurns,omitempty"`
	Images      []string `json:"images,omitempty"`
	Files       []string `json:"files,omitempty"`
	Code        string   `json:"code,omitempty"`
	Diff        string   `json:"diff,omitempty"`
	Skills      []string `json:"skills,omitempty"`
}

func tools() []any {
	str := map[string]string{"type": "string"}
	launch := map[string]any{"type": "object", "properties": map[string]any{
		"runtime": map[string]any{"enum": []string{"claude", "codex"}},
		"model":   map[string]string{"type": "string", "description": "模型 ID 或唯一简称，如 gpt-6.3。省略时优先沿用同工作区、同 Runtime 的原子代理模型"},
		"effort":  map[string]string{"type": "string", "description": "该模型支持的推理强度，如 low。仅用于目标会话"},
	}, "required": []string{"runtime"}, "additionalProperties": false}
	target := map[string]any{"oneOf": []any{str, launch}}
	var list []any
	add := func(name, description string, props map[string]any, required ...string) {
		schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		list = append(list, map[string]any{"name": name, "description": description, "inputSchema": schema, "annotations": map[string]bool{"readOnlyHint": name == "agent_list", "destructiveHint": false, "openWorldHint": false}})
	}
	names := map[string]any{"type": "array", "items": str, "maxItems": 20}
	selection := map[string]any{"type": "object", "additionalProperties": false,
		"description": "可选。messages 引用 agent_list 中本会话的消息 ID，images 引用带图片的消息 ID。files 传工作区相对路径，code / diff 传正文，skills 传目标技能名。",
		"properties": map[string]any{"messages": names, "images": names, "files": names, "skills": names,
			"code": str, "diff": str, "recentTurns": map[string]any{"type": "integer", "minimum": 1, "maximum": 10}}}
	rounds := map[string]any{"type": "integer", "minimum": 1, "maximum": 8, "description": "该协作任务的双向发问总次数，含首次"}
	add("agent_list", "列出同工作区会话、状态和本会话可引用的消息。休眠会话收到任务自动唤醒。", map[string]any{})
	add("agent_open", "按要求新开右侧会话。省略 message 只开窗口，携带 message 异步派发。并行时为每个任务分别调用，全部完成后自动回传并汇总。", map[string]any{"to": launch, "message": str, "clientRequestId": str, "maxAutoRounds": rounds, "context": selection}, "to")
	add("agent_ask", "向其他会话派发任务或反向澄清。并行时对不同目标分别传 waitMs=0，结果自动回传。受理后不要重复提交。", map[string]any{"to": target, "message": str, "clientRequestId": str, "waitMs": map[string]any{"type": "integer", "minimum": 0, "maximum": 45000}, "maxAutoRounds": rounds, "context": selection}, "to", "message")
	add("agent_note", "给在线会话留言，下一轮读取", map[string]any{"to": target, "message": str, "clientRequestId": str}, "to", "message")
	return list
}

func (e *Endpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != e.server.Addr || r.URL.Path != "/mcp" || len(r.Header.Values("Origin")) > 0 && r.Header.Get("Origin") != "http://"+r.Host {
		w.WriteHeader(403)
		return
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	e.mu.RLock()
	c := e.clients[token]
	e.mu.RUnlock()
	if !ok || c == nil {
		w.WriteHeader(401)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	var req struct {
		ID     json.RawMessage
		Method string
		Params struct {
			ProtocolVersion, Name string
			Arguments             json.RawMessage
			Meta                  struct {
				CallID string
				Claude string `json:"claudecode/toolUseId"`
				Codex  struct {
					Thread string `json:"thread_id"`
					Turn   string `json:"turn_id"`
				} `json:"x-codex-turn-metadata"`
			} `json:"_meta"`
		}
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 512<<10)).Decode(&req) != nil {
		w.WriteHeader(400)
		return
	}
	if len(req.ID) == 0 {
		w.WriteHeader(202)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	switch req.Method {
	case "initialize":
		reply["result"] = map[string]any{"protocolVersion": req.Params.ProtocolVersion, "capabilities": map[string]any{"tools": struct{}{}}, "serverInfo": map[string]string{"name": "sasa", "version": "1"}}
	case "ping":
		reply["result"] = struct{}{}
	case "tools/list":
		c.Ready.Store(true)
		reply["result"] = map[string]any{"tools": tools()}
	case "tools/call":
		args := Call{Name: req.Params.Name}
		meta := req.Params.Meta
		id := meta.CallID
		if id == "" {
			id = meta.Claude
		}
		p, err := c.proof(r.Context(), id)
		if err == nil && (p.Name != args.Name || !c.Valid() || meta.CallID != "" && (p.Thread != meta.Codex.Thread || p.Turn != meta.Codex.Turn)) {
			err = errors.New("工具调用与原生轮次不匹配")
		}
		args.Proof = p
		if err == nil && len(req.Params.Arguments) > 0 {
			decoder := json.NewDecoder(strings.NewReader(string(req.Params.Arguments)))
			decoder.DisallowUnknownFields()
			err = decoder.Decode(&args.Arguments)
		}
		var result any
		if err == nil {
			result, err = e.invoke(r.Context(), c, args)
		}
		if err != nil {
			result = map[string]any{"error": fmt.Sprint(err), "accepted": false}
		}
		raw, _ := json.Marshal(result)
		reply["result"] = map[string]any{"isError": err != nil, "content": []any{map[string]string{"type": "text", "text": string(raw)}}}
	default:
		reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
	}
	_ = json.NewEncoder(w).Encode(reply)
}
