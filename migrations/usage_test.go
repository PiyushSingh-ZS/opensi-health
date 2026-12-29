package migrations

import (
	"strings"
	"testing"
)

func TestTheCountsOfUseNameNobody(t *testing.T) {
	if _, ok := All()[usageKey]; !ok {
		t.Fatalf("migration %d has to be there", usageKey)
	}

	days, people := usageTables[0], usageTables[1]
	for _, never := range []string{"user", "team", "ip", "hash", "visitor"} {
		if strings.Contains(days, never) {
			t.Errorf("usage_days has a column that could say who: %q", never)
		}
	}

	if !strings.Contains(people, "ON DELETE CASCADE") {
		t.Error("the days on which an account was used have to go with it")
	}
}
