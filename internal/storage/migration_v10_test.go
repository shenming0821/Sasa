package storage

import (
	"fmt"
	"reflect"
	"testing"
)

func TestV10RemovesRetiredSchedulingData(t *testing.T) {
	for _, version := range []int{7, 8, 9} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			dir := t.TempDir()
			store, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			if err := store.Save(Snapshot{Sessions: []Session{{ID: 1, ThreadID: "native-thread", Cwd: "/repo"}}}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.Exec(fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
				t.Fatal(err)
			}
			if _, err := store.db.Exec(`
				CREATE TABLE delegated_tasks (id TEXT PRIMARY KEY);
				CREATE TABLE orchestration_runs (id TEXT PRIMARY KEY);
				CREATE TABLE orchestration_bindings (id TEXT PRIMARY KEY);
				CREATE TABLE orchestration_tasks (id TEXT PRIMARY KEY);
				CREATE TABLE orchestration_dispatches (id TEXT PRIMARY KEY);
				UPDATE settings SET payload = CAST('{"Preferences":{"Theme":"dark","DelegationDisabled":true,"DelegationCodexModel":"codex","DelegationClaudeModel":"claude"}}' AS BLOB);
				UPDATE sessions SET payload = CAST('{"ID":1,"ThreadID":"native-thread","Cwd":"/repo","Draft":"my draft","DelegationInputs":{"turn":"task"},"AgentMessages":[{}],"PendingInputs":[{"ID":"first","Text":"user follow-up"},{"ID":"worker","Delegated":true},{"ID":"mail","AgentMail":true},{"ID":"last","Text":"another follow-up"}]}' AS BLOB);
			`); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			migrated, err := Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer migrated.Close()
			var tables int
			if err := migrated.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND (name='delegated_tasks' OR name LIKE 'orchestration_%')`).Scan(&tables); err != nil || tables != 0 {
				t.Fatalf("remaining scheduling tables=%d, err=%v", tables, err)
			}
			var settings, session string
			if err := migrated.db.QueryRow("SELECT payload FROM settings").Scan(&settings); err != nil || settings != `{"Preferences":{"Theme":"dark"}}` {
				t.Fatalf("unexpected settings %s, err=%v", settings, err)
			}
			if err := migrated.db.QueryRow("SELECT payload FROM sessions WHERE id=1").Scan(&session); err != nil ||
				session != `{"ID":1,"ThreadID":"native-thread","Cwd":"/repo","Draft":"my draft","PendingInputs":[{"ID":"first","Text":"user follow-up"},{"ID":"last","Text":"another follow-up"}]}` {
				t.Fatalf("unexpected session %s, err=%v", session, err)
			}
			snapshot, err := migrated.Load()
			if err != nil {
				t.Fatal(err)
			}
			want := []PendingInput{{ID: "first", Text: "user follow-up"}, {ID: "last", Text: "another follow-up"}}
			if len(snapshot.Sessions) != 1 || snapshot.Sessions[0].ThreadID != "native-thread" || !reflect.DeepEqual(snapshot.Sessions[0].PendingInputs, want) {
				t.Fatalf("unexpected restored sessions: %+v", snapshot.Sessions)
			}
		})
	}
}
