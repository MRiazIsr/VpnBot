package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Скрипт доставки выполняется по-настоящему: sh во временном каталоге,
// systemctl и chgrp — заглушки в PATH. Лишний перезапуск telemt рвёт сессии
// людей, поэтому он допустим только при изменившемся конфиге.
func TestTelemtDeliverScript_RestartsOnlyOnChange(t *testing.T) {
	dir := t.TempDir()
	stubs := filepath.Join(dir, "stubs")
	if err := os.Mkdir(stubs, 0o755); err != nil {
		t.Fatal(err)
	}
	calls := filepath.Join(dir, "calls.log")
	stub := func(name, body string) {
		if err := os.WriteFile(filepath.Join(stubs, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	stub("systemctl", `echo "$*" >> '`+calls+`'`)
	stub("chgrp", "exit 0")

	path := filepath.Join(dir, "etc", "telemt.toml")
	run := func(body string) {
		t.Helper()
		cmd := exec.Command("sh", "-c", telemtDeliverScript(path, "telemt", []byte(body)))
		cmd.Env = append(os.Environ(), "PATH="+stubs+":"+os.Getenv("PATH"))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("скрипт доставки: %v\n%s", err, out)
		}
	}

	run("a = 1") // первая доставка: файла ещё нет
	run("a = 1") // тот же конфиг: перезапуска быть не должно
	run("a = 2") // конфиг изменился

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "a = 2" {
		t.Fatalf("конфиг на месте = %q, ожидался последний доставленный", got)
	}
	if _, err := os.Stat(path + ".new"); !os.IsNotExist(err) {
		t.Fatal("временный файл .new остался после доставки")
	}
	log, _ := os.ReadFile(calls)
	if n := strings.Count(string(log), "restart telemt"); n != 2 {
		t.Fatalf("перезапусков telemt = %d, ожидалось 2 (первая доставка и изменение):\n%s", n, log)
	}
}

func swapTelemtExitSync(t *testing.T, push func(RemoteExit, []byte) error) {
	t.Helper()
	old := telemtExitSync
	telemtExitSync = &exitSyncer{push: push}
	t.Cleanup(func() { telemtExitSync = old })
}

// Без удалённых выходов vpnbot работает как раньше: никуда не ходит.
func TestDeployExitsTelemt_NoExitsIsNoop(t *testing.T) {
	t.Setenv("EXIT2_IP", "")
	cfg := newTelemtTestDB(t)
	swapTelemtExitSync(t, func(RemoteExit, []byte) error {
		t.Fatal("доставка вызвана без удалённых выходов")
		return nil
	})
	if err := deployExitsTelemt(cfg); err != nil {
		t.Fatal(err)
	}
}

// Недоступный выход не мешает остальным и остаётся помеченным: он получит
// конфиг при следующем опросе.
func TestDeployExitsTelemt_FailedExitIsStaleOthersDelivered(t *testing.T) {
	setExitEnv(t, "2", "203.0.113.2")
	setExitEnv(t, "3", "203.0.113.3")
	t.Setenv("EXIT4_IP", "")
	cfg := newTelemtTestDB(t)

	delivered := map[string][]byte{}
	swapTelemtExitSync(t, func(ex RemoteExit, bundle []byte) error {
		if ex.Name == "exit2" {
			return errors.New("i/o timeout")
		}
		delivered[ex.Name] = bundle
		return nil
	})

	err := deployExitsTelemt(cfg)
	if err == nil || !strings.Contains(err.Error(), "exit2") {
		t.Fatalf("ошибка должна назвать отставший выход, получено: %v", err)
	}
	if !strings.Contains(string(delivered["exit3"]), `"main"`) {
		t.Fatalf("исправный выход не получил набор конфигов: %q", delivered["exit3"])
	}
	if !telemtExitSync.isStale("exit2") || telemtExitSync.isStale("exit3") {
		t.Fatal("отставшим должен быть помечен только exit2")
	}
}
