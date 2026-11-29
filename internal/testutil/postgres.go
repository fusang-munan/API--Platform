package testutil

import "path/filepath"

// LegacySchemaMigrationPaths is for fixtures that apply business SQL directly,
// without the migration runner or its schema_migrations table. Checksum
// enforcement starts at 0078 and is exercised separately through the runner.
func LegacySchemaMigrationPaths(pattern string) ([]string, error) {
	paths, err := filepath.Glob(pattern)
	if err != nil {
		return nil, err
	}
	business := paths[:0]
	for _, path := range paths {
		if filepath.Base(path) != "0078_migration_checksums.sql" {
			business = append(business, path)
		}
	}
	return business, nil
}

// IsIsolatedPostgresDatabase checks the disposable database names allowed by
// the local PostgreSQL fixtures. Callers also validate the connection.
func IsIsolatedPostgresDatabase(name string) bool {
	switch name {
	case "nebula_test", "nebula_test_hjb", "nebula_test_hjc1", "nebula_test_hjc2",
		"nebula_test_mentor_fix",
		"nebula_test_mentor_rework_2",
		"nebula_test_rev_b", "nebula_test_rev_c1", "nebula_test_rev_c1_2",
		"nebula_test_integration", "nebula_test_rev_integration", "nebula_test_rev_state":
		return true
	default:
		return false
	}
}
