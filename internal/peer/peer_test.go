package peer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestAddressResolution(t *testing.T) {
	addrs := []Address{{ID: "a", Self: true, Alias: "codex-main", Runtime: "codex"}, {ID: "b", Runtime: "claude", Location: "right", Model: "one", Alias: "claude-1"}, {ID: "c", Runtime: "claude", Location: "right", Model: "two", Alias: "claude-2"}}
	for _, test := range []struct {
		target       Target
		active, want string
		fail         bool
	}{
		{Target{Alias: "CODEX-MAIN"}, "", "", true},
		{Target{Alias: "absent"}, "", "", true},
		{Target{Alias: "Claude-1"}, "c", "b", false},
		{Target{Runtime: "claude"}, "c", "c", false},
		{Target{Runtime: "claude"}, "", "bc", false},
		{Target{Runtime: "claude", Model: "one"}, "c", "b", false},
		{Target{Runtime: "claude", Model: "unknown"}, "c", "", false},
	} {
		found, err := Select(test.target, addrs, test.active)
		var ids string
		for _, item := range found {
			ids += item.ID
		}
		if ids != test.want || (err != nil) != test.fail {
			t.Errorf("%+v got %s %v", test, ids, err)
		}
	}
}

func TestLedgerRecoveryAndBoundaries(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a, b := Address{ID: "a", Alias: "sender"}, Address{ID: "b", Alias: "target"}
	call := Call{Name: "agent_ask", Arguments: Arguments{To: json.RawMessage(`"target"`), ClientRequestID: "key", Message: strings.Repeat("好", 21845) + "!"}}
	target, err := call.Target()
	if err != nil {
		t.Fatal(err)
	}
	call.Message += "!"
	if _, err := call.Target(); err == nil {
		t.Fatal("oversized message accepted")
	}
	call.Message = strings.TrimSuffix(call.Message, "!")
	r, err := l.Accept(a, b, call, target, "budget", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = l.Change(r, "replied", "", "old", "previous"); err == nil {
		t.Fatal("unbound result")
	}
	for _, status := range []string{"running", "blocked", "running", "blocked"} {
		if _, err = l.Change(r, status, "", "turn", ""); err != nil {
			t.Fatal(err)
		}
	}
	reply := strings.Repeat("中", 10000)
	if _, err = l.Change(r, "replied", "", "wrong", reply); err == nil {
		t.Fatal("wrong turn")
	}
	if _, err = l.Change(r, "replied", "", "turn", reply); err != nil {
		t.Fatal(err)
	}
	if _, err = l.Change(r, "failed", "", "turn", ""); err == nil {
		t.Fatal("duplicate completion")
	}
	receipt, err := l.Replay(a.ID, call, target)
	if err != nil || !receipt.Truncated || len(receipt.Body) > 16384 || !utf8.ValidString(receipt.Body) {
		t.Fatal("preview", err)
	}
	if _, err = l.Read(b.ID, r.Reply, false); err == nil {
		t.Fatal("cross-owner read")
	}
	var body string
	for id := r.Reply; id != ""; {
		page, err := l.Inbox(a.ID, Arguments{Action: "read", ID: id})
		if err != nil {
			t.Fatal(err)
		}
		data := page.(map[string]any)
		body += data["message"].(Message).Body
		id = data["next"].(string)
	}
	if body != reply {
		t.Fatal("lost text")
	}
	call.Message = "changed"
	if _, err = l.Replay(a.ID, call, target); err == nil {
		t.Fatal("missing conflict")
	}
	call.ClientRequestID = "other"
	if _, err = l.Accept(a, b, call, target, "budget", 1); err == nil {
		t.Fatal("budget")
	}
	if _, err = l.Accept(a, b, call, target, "other", 1); err != nil {
		t.Fatal(err)
	}
	if err = l.Close(); err != nil {
		t.Fatal(err)
	}
	l, err = Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	got, err := l.Replay(a.ID, call, target)
	if err != nil || got.Status != "interrupted" {
		t.Fatal(got, err)
	}
	if interrupted, err := l.Read(a.ID, got.Reply, false); err != nil || interrupted.Kind != "notice" || interrupted.Request != got.Request {
		t.Fatal("missing interruption notice", interrupted, err)
	}
	msg, err := l.Read(a.ID, r.Reply, false)
	if err != nil || msg.Ack || msg.Body != reply {
		t.Fatal("reply lost")
	}
}

func TestEndpointIdentity(t *testing.T) {
	n := 0
	e, err := Listen(func(ctx context.Context, c *Connection, call Call) (any, error) { n++; return call.Name, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	link := e.Issue("session")
	run := func(host, origin, token, turn string) *httptest.ResponseRecorder {
		raw := fmt.Sprintf(`{"id":1,"method":"tools/call","params":{"name":"agent_list","arguments":{},"_meta":{"callId":"id","x-codex-turn-metadata":{"thread_id":"t","turn_id":%q}}}}`, turn)
		request := httptest.NewRequest("POST", "http://"+host+"/mcp", strings.NewReader(raw))
		request.Header.Set("Authorization", "Bearer "+token)
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		res := httptest.NewRecorder()
		e.ServeHTTP(res, request)
		return res
	}
	addr := e.server.Addr
	if run("localhost", "", link.token, "turn").Code != 403 || run(addr, "https://example.org", link.token, "turn").Code != 403 || run(addr, "", "bad", "turn").Code != 401 {
		t.Fatal("invalid caller accepted")
	}
	for _, turn := range []string{"wrong", "turn"} {
		link.Confirm("id", Proof{Thread: "t", Turn: "turn", Name: "agent_list"})
		run(addr, "", link.token, turn)
	}
	if n != 1 {
		t.Fatal(n)
	}
	link.Revoke()
	if run(addr, "", link.token, "turn").Code != 401 || link.Valid() {
		t.Fatal("revocation")
	}
}

func TestPeerLedgerLatency(t *testing.T) {
	l, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	from, to := Address{ID: "a"}, Address{ID: "b"}
	for _, size := range []int{512, 65536} {
		call := Call{Name: "agent_ask", Arguments: Arguments{Message: strings.Repeat("a", size)}}
		var accept, complete []time.Duration
		for i := 0; i < 100; i++ {
			call.ClientRequestID = fmt.Sprintf("%d-%d", size, i)
			start := time.Now()
			r, err := l.Accept(from, to, call, Target{Alias: "b"}, call.ClientRequestID, 1)
			if err != nil {
				t.Fatal(err)
			}
			accept = append(accept, time.Since(start))
			if _, err = l.Change(r, "running", "", "turn", ""); err != nil {
				t.Fatal(err)
			}
			start = time.Now()
			if _, err = l.Change(r, "replied", "", "turn", call.Message); err != nil {
				t.Fatal(err)
			}
			complete = append(complete, time.Since(start))
		}
		for name, samples := range map[string][]time.Duration{"accept": accept, "complete": complete} {
			slices.Sort(samples)
			t.Logf("%s bytes=%d n=%d p50=%v p95=%v max=%v", name, size, len(samples), samples[49], samples[94], samples[99])
		}
	}
}
