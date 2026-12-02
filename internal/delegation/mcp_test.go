package delegation

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMCPUsesSessionCredentialAndRejectsUntrustedOrigin(t *testing.T) {
	var calls atomic.Int32
	server, err := Listen(func(_ context.Context, session int, name string, _ json.RawMessage) (any, error) {
		calls.Add(1)
		return map[string]any{"session": session, "tool": name}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	launch := server.Launch(42)
	post := func(auth, origin, body string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, launch.MCPURL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", auth)
		req.Header.Set("Origin", origin)
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		result, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(result)
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_status","arguments":{"taskId":"a"}}}`
	if status, _ := post("", "", body); status != 401 {
		t.Fatalf("missing credential: %d", status)
	}
	if status, _ := post(launch.MCPAuthorization, "https://example.test", body); status != 404 {
		t.Fatalf("untrusted origin: %d", status)
	}
	if status, result := post(launch.MCPAuthorization, "", body); status != 200 || !strings.Contains(result, `\"session\":42`) {
		t.Fatalf("authorized call: %d %s", status, result)
	}
	list := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	if status, result := post(launch.MCPAuthorization, "", list); status != 200 ||
		!strings.Contains(result, `"load_delegation_skill"`) ||
		strings.Contains(result, "Continue independent work") {
		t.Fatalf("skill discovery should expose only its tool metadata: %d %s", status, result)
	}
	load := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"load_delegation_skill","arguments":{}}}`
	if status, _ := post("", "", load); status != 401 {
		t.Fatalf("loading the skill without a credential: %d", status)
	}
	if status, result := post(launch.MCPAuthorization, "", load); status != 200 ||
		!strings.Contains(result, `\nname: sasa\n`) || !strings.Contains(result, "Continue independent work") {
		t.Fatalf("loading the bundled skill: %d %s", status, result)
	}
	server.Revoke(42)
	if status, _ := post(launch.MCPAuthorization, "", body); status != 401 {
		t.Fatalf("revoked credential: %d", status)
	}
	if calls.Load() != 1 {
		t.Fatalf("tool called %d times", calls.Load())
	}
}
