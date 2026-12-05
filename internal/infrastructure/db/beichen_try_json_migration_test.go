package db

import "testing"

func TestBeichenTryJSONMigrationPostgres(t *testing.T) {
	ctx, conn := openIsolatedMigrationSchema(t)
	migration, err := migrationFiles.ReadFile("migrations/0094_beichen_try_json.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(migration)); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name        string
		input, want any
	}{
		{"null", nil, nil},
		{"empty", "", nil},
		{"whitespace", " \t\n\r", nil},
		{"maintenance text", "item_retry", nil},
		{"array", "[{}]", nil},
		{"scalar", "true", nil},
		{"truncated object", " {", nil},
		{"invalid unicode", `{"code":"\u0000"}`, nil},
		{"numeric overflow", `{"group_id":1e1000000}`, nil},
		{"valid object", " \t\r\n{\"group_id\":42,\"code\":\"GROUP_NOT_ALLOWED\"}", `{"code":"GROUP_NOT_ALLOWED","group_id":42}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			var matches bool
			err := conn.QueryRowContext(ctx, "SELECT beichen_try_json($1) IS NOT DISTINCT FROM $2::jsonb", test.input, test.want).Scan(&matches)
			if err != nil || !matches {
				t.Fatalf("unexpected parse result for %q: matches=%v, err=%v", test.input, matches, err)
			}
		})
	}
}
