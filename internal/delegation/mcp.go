package delegation

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/shenming0821/Sasa/internal/agent"
)

const (
	defaultWait = 30 * time.Second
	maximumWait = 45 * time.Second
)

//go:embed skills/sasa/SKILL.md
var delegationSkill string

type Call func(context.Context, int, string, json.RawMessage) (any, error)

type Server struct {
	http     *http.Server
	address  string
	call     Call
	mu       sync.RWMutex
	tokens   map[string]int
	sessions map[int]string
}

func Listen(call Call) (*Server, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	server := &Server{address: listener.Addr().String(), call: call, tokens: map[string]int{}, sessions: map[int]string{}}
	server.http = &http.Server{
		Handler: server, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 60 * time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 8 << 10,
	}
	go func() { _ = server.http.Serve(listener) }()
	return server, nil
}

func (server *Server) Close() { _ = server.http.Close() }

func (server *Server) Launch(session int) agent.ThreadLaunch {
	server.mu.Lock()
	defer server.mu.Unlock()
	token := server.sessions[session]
	if token == "" {
		var value [32]byte
		rand.Read(value[:])
		token = hex.EncodeToString(value[:])
		server.tokens[token], server.sessions[session] = session, token
	}
	return agent.ThreadLaunch{
		MCPURL: "http://" + server.address + "/mcp", MCPAuthorization: "Bearer " + token,
	}
}

func (server *Server) Revoke(session int) {
	server.mu.Lock()
	defer server.mu.Unlock()
	delete(server.tokens, server.sessions[session])
	delete(server.sessions, session)
}

type rpcRequest struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func (server *Server) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if request.URL.Path != "/mcp" || request.Host != server.address || request.Header.Get("Origin") != "" {
		http.NotFound(writer, request)
		return
	}
	token, bearer := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer ")
	server.mu.RLock()
	session, allowed := server.tokens[token]
	server.mu.RUnlock()
	if !bearer || !allowed {
		writer.WriteHeader(http.StatusUnauthorized)
		return
	}
	if request.Method != http.MethodPost {
		writer.Header().Set("Allow", http.MethodPost)
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var input rpcRequest
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, 96<<10))
	if err := decoder.Decode(&input); err != nil || input.Version != "2.0" || decoder.Decode(new(any)) != io.EOF {
		writeRPC(writer, json.RawMessage("null"), nil, -32600, "Invalid request")
		return
	}
	if len(input.ID) == 0 {
		writer.WriteHeader(http.StatusAccepted)
		return
	}
	switch input.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(input.Params, &params)
		version := params.ProtocolVersion
		switch version {
		case "2025-03-26", "2025-06-18", "2025-11-25":
		default:
			version = "2025-11-25"
		}
		writeRPC(writer, input.ID, map[string]any{
			"protocolVersion": version, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]string{"name": "sasa", "version": "1"},
		}, 0, "")
	case "ping":
		writeRPC(writer, input.ID, map[string]any{}, 0, "")
	case "tools/list":
		writeRPC(writer, input.ID, map[string]any{"tools": tools}, 0, "")
	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if json.Unmarshal(input.Params, &params) != nil || !toolExists(params.Name) {
			writeRPC(writer, input.ID, nil, -32602, "Unknown tool or invalid arguments")
			return
		}
		if params.Name == "load_delegation_skill" {
			writeRPC(writer, input.ID, map[string]any{
				"content": []map[string]string{{"type": "text", "text": delegationSkill}},
			}, 0, "")
			return
		}
		ctx, cancel := context.WithTimeout(request.Context(), 55*time.Second)
		defer cancel()
		result, err := server.call(ctx, session, params.Name, params.Arguments)
		var text string
		if err == nil {
			raw, encodeErr := json.Marshal(result)
			text, err = string(raw), encodeErr
		}
		if err != nil {
			text = err.Error()
		}
		writeRPC(writer, input.ID, map[string]any{
			"content": []map[string]string{{"type": "text", "text": text}}, "isError": err != nil,
		}, 0, "")
	default:
		writeRPC(writer, input.ID, nil, -32601, "Method not found")
	}
}

func WaitDuration(milliseconds int) time.Duration {
	if milliseconds <= 0 {
		return defaultWait
	}
	return time.Duration(min(milliseconds, int(maximumWait/time.Millisecond))) * time.Millisecond
}

func DecodeArguments(raw json.RawMessage, target any) error {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("无效的工具参数：%w", err)
	}
	return nil
}

func writeRPC(writer http.ResponseWriter, id json.RawMessage, result any, code int, message string) {
	response := map[string]any{"jsonrpc": "2.0", "id": id}
	if code == 0 {
		response["result"] = result
	} else {
		response["error"] = map[string]any{"code": code, "message": message}
	}
	writer.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(writer).Encode(response)
}
