package codex

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	_ "modernc.org/sqlite"
)

const storedTurnsCursor = "sasa-stored-turns:"

func openHistoryDB(home, name string) (*sql.DB, error) {
	if !filepath.IsAbs(home) {
		return nil, fmt.Errorf("Codex 数据目录不可用")
	}
	path := filepath.Join(home, name)
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	location := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	return sql.Open("sqlite", location.String())
}

// Only consider Sasa's known threads that Codex still marks unarchived.
func (c *Client) MissingHistoryThreads(ctx context.Context, ids []string) ([]ThreadMeta, error) {
	if len(ids) == 0 || c.codexHome == "" {
		return nil, nil
	}
	db, err := openHistoryDB(c.codexHome, "state_5.sqlite")
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer db.Close()
	keys, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id, cwd, preview, name, updated_at, rollout_path
		FROM threads WHERE id IN (SELECT value FROM json_each(?))
		AND archived = 0 AND attached_thread_parent_id IS NULL`, string(keys))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var threads []ThreadMeta
	for rows.Next() {
		var thread ThreadMeta
		var path string
		if err := rows.Scan(&thread.ID, &thread.Cwd, &thread.Preview, &thread.Name, &thread.UpdatedAt, &path); err != nil {
			return nil, err
		}
		if filepath.IsAbs(path) {
			if _, err := os.Stat(path); os.IsNotExist(err) {
				thread.Status.Type = "notLoaded"
				threads = append(threads, thread)
			}
		}
	}
	return threads, rows.Err()
}

func (c *Client) listStoredTurns(ctx context.Context, id, cursor string) (TurnsPage, error) {
	const pageSize = 20
	before := int64(math.MaxInt64)
	if cursor != "" {
		var err error
		before, err = strconv.ParseInt(strings.TrimPrefix(cursor, storedTurnsCursor), 10, 64)
		if err != nil {
			return TurnsPage{}, err
		}
	}
	db, err := openHistoryDB(c.codexHome, "thread_history_1.sqlite")
	if err != nil {
		return TurnsPage{}, fmt.Errorf("读取 Codex 历史数据库：%w", err)
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `WITH page AS (
			SELECT thread_id, turn_id, rollout_ordinal, status, error_json, started_at
			FROM thread_turns WHERE thread_id = ? AND rollout_ordinal < ?
			ORDER BY rollout_ordinal DESC LIMIT ?
		)
		SELECT p.turn_id, p.rollout_ordinal, p.status, p.error_json, p.started_at, i.item_json
		FROM page p LEFT JOIN thread_items i ON i.thread_id = p.thread_id AND i.turn_id = p.turn_id
		ORDER BY p.rollout_ordinal DESC, i.rollout_ordinal ASC`, id, before, pageSize+1)
	if err != nil {
		return TurnsPage{}, err
	}
	defer rows.Close()
	page := TurnsPage{ReadOnly: true}
	var lastOrdinal int64
	for rows.Next() {
		var turn HistoryTurn
		var ordinal int64
		var errorJSON []byte
		var rawItem sql.NullString
		if err := rows.Scan(&turn.ID, &ordinal, &turn.Status, &errorJSON, &turn.StartedAt, &rawItem); err != nil {
			return TurnsPage{}, err
		}
		if len(page.Data) == 0 || page.Data[len(page.Data)-1].ID != turn.ID {
			if len(page.Data) == pageSize {
				next := storedTurnsCursor + strconv.FormatInt(lastOrdinal, 10)
				page.NextCursor = &next
				break
			}
			turn.ItemsView = "full"
			turn.Error = errorJSON
			page.Data = append(page.Data, turn)
			lastOrdinal = ordinal
		}
		if rawItem.Valid {
			current := &page.Data[len(page.Data)-1]
			current.Items = append(current.Items, json.RawMessage(rawItem.String))
		}
	}
	if err := rows.Err(); err != nil {
		return TurnsPage{}, err
	}
	if cursor == "" && len(page.Data) == 0 {
		return TurnsPage{}, fmt.Errorf("原始会话文件缺失，数据库中也没有可读取的对话")
	}
	return page, nil
}
