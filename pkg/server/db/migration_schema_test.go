package db_test

import (
	"database/sql"
	"strings"
	"testing"
)

// TestMigrationEventsTable__hasNoTargetColumn pins AC-44's storage shape: a
// migration event fans out to one target per job, so the target lives in
// job_redistributions, never as a single column on migration_events.
func TestMigrationEventsTable__hasNoTargetColumn(t *testing.T) {
	database, cleanup := setupDBTest(t)
	defer cleanup()

	eventColumns := tableColumns(t, database.GetDB(), "migration_events")
	for _, column := range eventColumns {
		if strings.Contains(strings.ToLower(column), "target") {
			t.Errorf("migration_events carries target column %q; targets are per job", column)
		}
	}

	redistributionColumns := tableColumns(t, database.GetDB(), "job_redistributions")
	for _, want := range []string{"target_worker_id", "target_worker_name"} {
		found := false
		for _, column := range redistributionColumns {
			if column == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("job_redistributions has no %s column: %v", want, redistributionColumns)
		}
	}
}

// tableColumns returns the column names of a table through PRAGMA table_info.
func tableColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatalf("table_info(%s): %v", table, err)
	}
	defer rows.Close()

	var columns []string
	for rows.Next() {
		var (
			cid        int
			name       string
			ctype      string
			notNull    int
			defaultV   sql.NullString
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &ctype, &notNull, &defaultV, &primaryKey); err != nil {
			t.Fatalf("scan table_info(%s): %v", table, err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate table_info(%s): %v", table, err)
	}
	return columns
}
