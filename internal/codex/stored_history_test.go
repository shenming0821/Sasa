package codex

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMissingRolloutCatalogAndStoredTurns(t *testing.T) {
	ctx := context.Background()
	client := &Client{codexHome: t.TempDir()}
	openFixture := func(name, schema string) *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", filepath.Join(client.codexHome, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		if _, err := db.Exec(schema); err != nil {
			t.Fatal(err)
		}
		return db
	}
	state := openFixture("state_5.sqlite", `CREATE TABLE threads (
		id TEXT PRIMARY KEY, cwd TEXT, preview TEXT, name TEXT, updated_at INTEGER,
		rollout_path TEXT, archived INTEGER, attached_thread_parent_id TEXT
	)`)
	present := filepath.Join(client.codexHome, "present.jsonl")
	if err := os.WriteFile(present, nil, 0600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(client.codexHome, "missing.jsonl")
	if _, err := state.Exec(`INSERT INTO threads VALUES
		('missing', '/work', 'Saved history', NULL, 123, ?, 0, NULL),
		('archived', '/work', 'Archived history', NULL, 122, ?, 1, NULL),
		('present', '/work', 'Native history', NULL, 121, ?, 0, NULL),
		('child', '/work', 'Attached history', NULL, 120, ?, 0, 'parent'),
		('unknown-to-sasa', '/work', 'Other history', NULL, 119, ?, 0, NULL)`,
		missing, missing, present, missing, missing); err != nil {
		t.Fatal(err)
	}
	threads, err := client.MissingHistoryThreads(ctx, []string{"missing", "archived", "present", "child"})
	if err != nil || len(threads) != 1 || threads[0].ID != "missing" || threads[0].Preview != "Saved history" {
		t.Fatalf("catalog = %+v, err = %v", threads, err)
	}

	history := openFixture("thread_history_1.sqlite", `
		CREATE TABLE thread_turns (thread_id TEXT, turn_id TEXT, rollout_ordinal INTEGER,
			status TEXT, error_json TEXT, started_at INTEGER);
		CREATE TABLE thread_items (thread_id TEXT, turn_id TEXT, rollout_ordinal INTEGER, item_json TEXT);
	`)
	for ordinal := 1; ordinal <= 21; ordinal++ {
		turn := fmt.Sprintf("turn-%d", ordinal)
		if _, err := history.Exec(`INSERT INTO thread_turns VALUES ('missing', ?, ?, 'completed', NULL, NULL)`, turn, ordinal); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := history.Exec(`INSERT INTO thread_items VALUES
		('missing', 'turn-21', 103, '{"type":"agentMessage","id":"reply","text":"saved reply"}'),
		('other', 'turn-21', 102, '{"type":"agentMessage","id":"unrelated"}'),
		('missing', 'turn-21', 101, '{"type":"userMessage","id":"question","content":[]}')`); err != nil {
		t.Fatal(err)
	}
	head, err := client.listStoredTurns(ctx, "missing", "")
	if err != nil || !head.ReadOnly || len(head.Data) != 20 || head.NextCursor == nil {
		t.Fatalf("first page: turns = %d, readOnly = %t, cursor = %v, err = %v", len(head.Data), head.ReadOnly, head.NextCursor, err)
	}
	latest := head.Data[0]
	if latest.ID != "turn-21" || len(latest.Items) != 2 || string(latest.Items[0]) != `{"type":"userMessage","id":"question","content":[]}` {
		t.Fatalf("latest turn = %+v", latest)
	}
	tail, err := client.ListTurns(ctx, "missing", head.NextCursor)
	if err != nil || !tail.ReadOnly || tail.NextCursor != nil || len(tail.Data) != 1 || tail.Data[0].ID != "turn-1" {
		t.Fatalf("last page = %+v, err = %v", tail, err)
	}
}
