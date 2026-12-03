package storage

import "fmt"

func (s *Store) migrateV10() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Remove only application-owned scheduling state. Former worker sessions
	// can still be opened as ordinary sessions through their native history.
	if _, err := tx.Exec(`
		DROP TABLE IF EXISTS orchestration_dispatches;
		DROP TABLE IF EXISTS orchestration_bindings;
		DROP TABLE IF EXISTS orchestration_tasks;
		DROP TABLE IF EXISTS orchestration_runs;
		DROP TABLE IF EXISTS delegated_tasks;
		UPDATE settings SET payload = CAST(json_remove(CAST(payload AS TEXT),
			'$.Preferences.DelegationDisabled', '$.Preferences.DelegationCodexModel',
			'$.Preferences.DelegationClaudeModel') AS BLOB)
		WHERE json_type(CAST(payload AS TEXT), '$.Preferences.DelegationDisabled') IS NOT NULL
			OR json_type(CAST(payload AS TEXT), '$.Preferences.DelegationCodexModel') IS NOT NULL
			OR json_type(CAST(payload AS TEXT), '$.Preferences.DelegationClaudeModel') IS NOT NULL;
		UPDATE sessions SET payload = CAST(json_remove(CAST(payload AS TEXT),
			'$.DelegationInputs', '$.AgentMessages') AS BLOB)
		WHERE json_type(CAST(payload AS TEXT), '$.DelegationInputs') IS NOT NULL
			OR json_type(CAST(payload AS TEXT), '$.AgentMessages') IS NOT NULL;
		UPDATE sessions SET payload = CAST(json_set(CAST(payload AS TEXT), '$.PendingInputs', (
			SELECT json_group_array(json(value) ORDER BY key)
			FROM json_each(CAST(sessions.payload AS TEXT), '$.PendingInputs')
			WHERE NOT coalesce(value ->> '$.Delegated', 0) AND NOT coalesce(value ->> '$.AgentMail', 0)
		)) AS BLOB)
		WHERE EXISTS (
			SELECT 1 FROM json_each(CAST(sessions.payload AS TEXT), '$.PendingInputs')
			WHERE value ->> '$.Delegated' OR value ->> '$.AgentMail'
		);
		PRAGMA user_version=10;
	`); err != nil {
		return fmt.Errorf("清理旧调度数据：%w", err)
	}
	return tx.Commit()
}
