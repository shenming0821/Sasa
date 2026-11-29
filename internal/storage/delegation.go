package storage

import (
	"encoding/json"
	"fmt"

	"github.com/shenming0821/Sasa/internal/delegation"
)

func (s *Store) migrateV7() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
		CREATE TABLE IF NOT EXISTS delegated_tasks (id TEXT PRIMARY KEY, payload BLOB NOT NULL);
		PRAGMA user_version=7;
	`); err != nil {
		return fmt.Errorf("创建委派任务表：%w", err)
	}
	return tx.Commit()
}

func (s *Store) SaveDelegatedTask(task delegation.Task) error {
	payload, err := json.Marshal(task)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO delegated_tasks(id, payload) VALUES(?, ?)
		ON CONFLICT(id) DO UPDATE SET payload=excluded.payload`, task.ID, payload)
	return err
}

func (s *Store) DelegatedTasks() ([]delegation.Task, error) {
	rows, err := s.db.Query("SELECT payload FROM delegated_tasks ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []delegation.Task
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var task delegation.Task
		if err := json.Unmarshal(payload, &task); err != nil {
			return nil, fmt.Errorf("读取委派任务：%w", err)
		}
		tasks = append(tasks, task)
	}
	return tasks, rows.Err()
}
