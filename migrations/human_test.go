package migrations

import (
	"strings"
	"testing"
)

func TestHumanMigration(t *testing.T) {
	ddl := strings.Join(humanTables, " ")
	if _, ok := All()[humanKey]; !ok || humanKey <= freeProWordsKey || strings.Count(ddl, "ON DELETE CASCADE") != 3 || !strings.Contains(ddl, "PRIMARY KEY(user_id,opening)") || !strings.Contains(ddl, "UNIQUE KEY daily(user_id,bucket,ordinal)") {
		t.Fatal("missing appointment constraints")
	}
}
