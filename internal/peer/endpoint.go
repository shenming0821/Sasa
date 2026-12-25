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
	Pinned          atomic.Bool
	Ready           atomic.Bool
	ReadOnlyCapable atomic.Bool
	endpoint        *Endpoint
	token           string
	ID              string
	mu              sync.Mutex
	proofs          map[string]Proof
	changed         chan struct{}
}

type Proof struct{ Thread, Turn, Name string }
type linkKey struct{}
type readKey struct{}
type contextKey struct{}

// Keep queued notes separate from the user's text, commands and attachments.
func WithNotes(ctx context.Context, text string) context.Context {
	return context.WithValue(ctx, contextKey{}, text)
}
func Notes(ctx context.Context) string {
	value, _ := ctx.Value(contextKey{}).(string)
	return value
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
func ReadOnly(ctx context.Context) context.Context { return context.WithValue(ctx, readKey{}, true) }
func Restricted(ctx context.Context) bool          { return ctx.Value(readKey{}) == true }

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
	To                                   json.RawMessage
	Message, ClientRequestID, Action, ID string
	WaitMS, MaxAutoRounds                *int
}

func tools() []any {
	str := map[string]string{"type": "string"}
	launch := map[string]any{"type": "object", "properties": map[string]any{
		"runtime": map[string]any{"enum": []string{"claude", "codex"}},
		"model":   map[string]string{"type": "string", "description": "模型 ID 或唯一简称，如 gpt-6.3。省略时沿用默认或上次模型"},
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
	add("agent_list", "列出同工作区在线和连接中的会话、别名、模型与推理强度", map[string]any{})
	add("agent_open", "用户要求另开、新建或分屏时优先用此工具直接新开右侧会话。指定 to.runtime、to.model、to.effort。省略 message 只开窗口，提供 message 同时按 agent_ask 权限异步派发。已受理后用 agent_list 查看进度。", map[string]any{"to": launch, "message": str, "clientRequestId": str}, "to")
	add("agent_ask", "请求其他会话审核或回答。默认只读，受理后不要重复提交。", map[string]any{"to": target, "message": str, "clientRequestId": str, "waitMs": map[string]any{"type": "integer", "minimum": 0, "maximum": 45000}, "maxAutoRounds": map[string]any{"type": "integer", "minimum": 1, "maximum": 3}}, "to", "message")
	add("agent_note", "给在线会话留言，下一轮读取", map[string]any{"to": target, "message": str, "clientRequestId": str}, "to", "message")
	add("agent_inbox", "列出、读取或确认收件箱消息", map[string]any{"action": map[string]any{"enum": []string{"list", "read", "ack"}}, "id": str}, "action")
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
