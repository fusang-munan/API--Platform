package scripts

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAccountsOnlyLoadExplicitLocalOptIn(t *testing.T) {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(filename), ".."))
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.ReplaceAll(string(data), "\r\n", "\n")
	}
	shared, production := read("compose.yaml"), read("compose.production.yaml")
	for _, compose := range []string{shared, production} {
		if strings.Contains(compose, "TEST_STUDENT_") || strings.Contains(compose, "TEST_MENTOR_") ||
			strings.Contains(compose, "ALLOW_TEST_ACCOUNT_BOOTSTRAP") {
			t.Fatal("shared or production Compose must not forward test account configuration")
		}
	}
	overlay := read("compose.test-accounts.yaml")
	if !strings.Contains(overlay, `ALLOW_TEST_ACCOUNT_BOOTSTRAP: "1"`) ||
		!strings.Contains(overlay, "TEST_STUDENT_1_EMAIL:") || !strings.Contains(overlay, "TEST_MENTOR_1_EMAIL:") {
		t.Fatal("explicit test account overlay is incomplete")
	}
	linux := read("scripts/compose-local.sh")
	windows := read("scripts/compose.ps1")
	for name, script := range map[string]string{"Linux": linux, "Windows": windows} {
		if !strings.Contains(script, "ALLOW_TEST_ACCOUNT_BOOTSTRAP") ||
			!strings.Contains(script, "compose.test-accounts.yaml") ||
			(!strings.Contains(script, `== "1"`) && !strings.Contains(script, `-eq "1"`)) {
			t.Fatalf("%s wrapper does not gate the test account overlay on the explicit switch", name)
		}
	}
	initializer := read("scripts/init-local-env.sh")
	if !strings.Contains(initializer, "ALLOW_TEST_ACCOUNT_BOOTSTRAP=0") {
		t.Fatal("the local initializer must leave test account bootstrap off")
	}
}
