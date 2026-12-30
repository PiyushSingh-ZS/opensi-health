package migrations

// usageKey makes the tables behind /admin/usage: how much each part of the
// site is used.
//
// GoFr skips a key at or below the newest one it has run: a migration merged
// after this one needs a higher key.
const usageKey = 20261231090001

// usage_days: a number per UTC day and measure (package usage), and no column
// for who. n can go down again: what an operator's own browser counted for is
// taken back. A nought is a day on which a measure was counted and nobody did
// it; the first row of a measure is the day its counting began.
//
// usage_people: a UTC day on which somebody used their account, to tell
// whether people come back. It goes with the account.
var usageTables = []string{
	`CREATE TABLE IF NOT EXISTS usage_days (
		day  DATE        NOT NULL,
		what VARCHAR(24) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
		n    BIGINT      NOT NULL DEFAULT 0,
		PRIMARY KEY (day, what)
	)` + tableOpts,
	`CREATE TABLE IF NOT EXISTS usage_people (
		day     DATE            NOT NULL,
		user_id BIGINT UNSIGNED NOT NULL,
		PRIMARY KEY (day, user_id),
		KEY ix_usage_people_user (user_id),
		CONSTRAINT fk_usage_people_user FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE
	)` + tableOpts,
}
