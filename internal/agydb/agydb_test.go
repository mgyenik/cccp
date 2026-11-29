package agydb

import (
	"database/sql"
	"net/url"
	"path/filepath"
	"testing"
)

func summaries(t *testing.T, schema string, rows ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "conversation_summaries.db")
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: p}).EscapedPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range append([]string{schema}, rows...) {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return p
}

// A subagent's row names its parent (agy 1.5.x).
func TestReadNamesASubagentsParent(t *testing.T) {
	p := summaries(t,
		"CREATE TABLE conversation_summaries (conversation_id text, title text, preview text, workspace_uris text, last_modified_time datetime, status text NOT NULL DEFAULT '', parent_conversation_id text NOT NULL DEFAULT '', not_fully_idle numeric NOT NULL DEFAULT false)",
		`INSERT INTO conversation_summaries VALUES ('p1', 'Review', 'Review', '["file:///w"]', '2026-11-27 18:00:00+00:00', 'CASCADE_RUN_STATUS_IDLE', '', 1)`,
		`INSERT INTO conversation_summaries VALUES ('s1', '', '', '["file:///w"]', '2026-11-27 18:17:40+00:00', 'CASCADE_RUN_STATUS_RUNNING', 'p1', 0)`)
	rows := NewCache(p).All()
	if rows["p1"].Parent != "" || rows["s1"].Parent != "p1" || rows["s1"].Workspaces[0] != "/w" || rows["s1"].LastModified.IsZero() {
		t.Fatalf("%+v", rows)
	}
	// The parent idle at its prompt while its subagent runs.
	if r, known := rows["p1"].Running(); r || !known || !rows["p1"].NotFullyIdle {
		t.Fatalf("parent: %+v", rows["p1"])
	}
	if r, known := rows["s1"].Running(); !r || !known || rows["s1"].NotFullyIdle {
		t.Fatalf("subagent: %+v", rows["s1"])
	}
}

// An older agy's table has none of the optional columns: its conversations
// are read.
func TestReadWithoutTheParentColumn(t *testing.T) {
	p := summaries(t,
		"CREATE TABLE conversation_summaries (conversation_id text, title text, preview text, workspace_uris text, last_modified_time datetime)",
		`INSERT INTO conversation_summaries VALUES ('p1', 'Review', 'Review', '["file:///w"]', '2026-11-27 18:00:00+00:00')`)
	rows := NewCache(p).All()
	if len(rows) != 1 || rows["p1"].Title != "Review" || rows["p1"].Parent != "" || rows["p1"].NotFullyIdle {
		t.Fatalf("%+v", rows)
	}
	if _, known := rows["p1"].Running(); known {
		t.Fatalf("no status column, yet known: %+v", rows["p1"])
	}
}
