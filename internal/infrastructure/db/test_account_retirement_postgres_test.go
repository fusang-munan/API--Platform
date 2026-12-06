package db

import (
	"database/sql"
	"os"
	"testing"

	"github.com/google/uuid"
)

func TestOptionalTestAccountRetirement0101Postgres(t *testing.T) {
	ctx, database := openIsolatedMigrationSchema(t)
	if err := Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("optional_migrations/0101_retire_local_test_accounts.sql")
	if err != nil {
		t.Fatal(err)
	}
	apply0101 := func() int {
		t.Helper()
		rows, err := database.QueryContext(ctx, string(script))
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		changed := 0
		for rows.Next() {
			var userID uuid.UUID
			var affected sql.NullString
			var audit sql.NullInt64
			if err := rows.Scan(&userID, &affected, &audit); err != nil {
				t.Fatal(err)
			}
			if audit.Valid {
				changed++
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return changed
	}
	if changed := apply0101(); changed != 0 {
		t.Fatalf("empty database changed %d accounts", changed)
	}
	seed := func(query string, args ...any) {
		t.Helper()
		if _, err := database.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	student, mentor, namedPeer, teacher, similarName := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	seed(`INSERT INTO users(id,name,email,password_hash,role,created_at,updated_at) VALUES
		($1,'Test Student','student@megaflow','fixture','student',now(),now()),
		($2,'Test Mentor','mentor@megaflow','fixture','student',now(),now()),
		($3,'Test Mentor','colleague@example.test','fixture','student',now(),now()),
		($4,'Test Student','teacher@example.test','fixture','teacher',now(),now()),
		($5,'Test Student - real student','another@example.test','fixture','student',now(),now())`, student, mentor, namedPeer, teacher, similarName)
	seed(`INSERT INTO student_profiles(id,user_id,created_at,updated_at)
		SELECT gen_random_uuid(),id,now(),now() FROM users WHERE role='student'`)
	seed(`INSERT INTO mentor_profiles(id,user_id,granted_by,granted_at,created_at,updated_at)
		VALUES(gen_random_uuid(),$1,$2,now(),now(),now())`, mentor, teacher)
	// Exercise an exact email under a different name, and an exact name/email
	// with a teacher-granted profile before changing them into the local shape.
	seed("UPDATE users SET name='Real Student' WHERE id=$1", student)
	if changed := apply0101(); changed != 0 {
		t.Fatalf("near matches changed %d accounts", changed)
	}
	seed("UPDATE users SET name='Test Student' WHERE id=$1", student)
	seed("UPDATE mentor_profiles SET granted_by=NULL WHERE user_id=$1", mentor)
	if err := Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := database.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE status='active'`).Scan(&count); err != nil || count != 5 {
		t.Fatalf("normal migrator unexpectedly retired a fixture: active=%d, %v", count, err)
	}
	if first, second := apply0101(), apply0101(); first != 2 || second != 0 {
		t.Fatalf("optional migration changed %d and %d accounts", first, second)
	}
	var auditCount int
	err = database.QueryRowContext(ctx, `SELECT count(*) FROM test_account_retirement_audits
		WHERE source='0101' AND user_id IN ($1,$2) AND auth_version_after=1`, student, mentor).Scan(&auditCount)
	if err != nil || auditCount != 2 {
		t.Fatalf("unexpected optional audit count %d: %v", auditCount, err)
	}
	for _, id := range []uuid.UUID{namedPeer, teacher, similarName} {
		var status string
		if err := database.QueryRowContext(ctx, "SELECT status FROM users WHERE id=$1", id).Scan(&status); err != nil || status != "active" {
			t.Fatalf("unrelated account state %s: %v", status, err)
		}
	}
}
