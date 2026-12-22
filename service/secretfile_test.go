package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// Конфиг sing-box хранит ключи Reality и UUID всех пользователей. Читать его
// может владелец и группа каталога (под ней работает sing-box), остальные — нет.
func TestWriteCheckedConfig_NotReadableByOthers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	// Остаток прошлого запуска с открытыми правами не должен их навязать.
	os.WriteFile(path+".new", []byte("stale"), 0644)

	if err := writeCheckedConfig(path, []byte("new"), func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	perm := info.Mode().Perm()
	if perm&0o007 != 0 {
		t.Fatalf("config is accessible to others: %o", perm)
	}
	if perm&0o040 == 0 {
		t.Fatalf("config is not readable by the group sing-box runs under: %o", perm)
	}
	dirInfo, _ := os.Stat(dir)
	if got, want := info.Sys().(*syscall.Stat_t).Gid, dirInfo.Sys().(*syscall.Stat_t).Gid; got != want {
		t.Fatalf("config group %d, want the directory's group %d", got, want)
	}
}

// Команду исполняет настоящий shell: проверяются права и содержимое файла,
// а не текст команды.
func TestSecretFileCmd_WritesOwnerOnlyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.json.new")
	os.MkdirAll(filepath.Dir(path), 0755)
	os.WriteFile(path, []byte("stale"), 0644)

	content := "{\n  \"private_key\": \"k\"\n}"
	if out, err := exec.Command("bash", "-c", secretFileCmd(path, []byte(content))).CombinedOutput(); err != nil {
		t.Fatalf("command failed: %v: %s", err, out)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != content+"\n" {
		t.Fatalf("content = %q", got)
	}
	info, _ := os.Stat(path)
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("file with keys must be owner-only, got %o", perm)
	}
}

func TestSecretFileCmd_CreatesMissingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "etc", "xray", "config.json.new")
	if out, err := exec.Command("bash", "-c", secretFileCmd(path, []byte("{}"))).CombinedOutput(); err != nil {
		t.Fatalf("command failed: %v: %s", err, out)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}
