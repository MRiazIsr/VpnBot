package database

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// GORM печатает SQL при ошибке и при медленном запросе. Значения в нём —
// токены подписки и UUID, в journald они не попадают.
func TestInit_SQLLogHidesValues(t *testing.T) {
	const token = "11111111-2222-3333-4444-555555555555" // выдуманный
	if path := os.Getenv("SQL_LOG_TEST_DB"); path != "" {
		Init(path)
		DB.Where("subscription_token = ?", token).First(&User{})
		return
	}
	// Отдельный процесс: GORM берёт os.Stdout при загрузке пакета, подменить его в тесте поздно.
	cmd := exec.Command(os.Args[0], "-test.run=^TestInit_SQLLogHidesValues$")
	cmd.Env = append(os.Environ(), "SQL_LOG_TEST_DB="+filepath.Join(t.TempDir(), "t.db"))
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	if !strings.Contains(string(b), "record not found") || !strings.Contains(string(b), "subscription_token = ") {
		t.Fatalf("SQL log line is lost: %s", b)
	}
	if strings.Contains(string(b), token) {
		t.Fatalf("token in SQL log: %s", b)
	}
}
