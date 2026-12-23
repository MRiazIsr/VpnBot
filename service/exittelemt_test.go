package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// deliverSandbox выполняет скрипт доставки по-настоящему: sh во временном
// каталоге, а systemctl, chgrp и id — заглушки в PATH.
type deliverSandbox struct {
	t     *testing.T
	stubs string
	path  string // куда скрипт кладёт конфиг
	calls string // журнал вызовов systemctl
	fail  string // пока этот файл есть, systemctl завершается ошибкой
}

func newDeliverSandbox(t *testing.T) *deliverSandbox {
	t.Helper()
	dir := t.TempDir()
	sb := &deliverSandbox{
		t:     t,
		stubs: filepath.Join(dir, "stubs"),
		path:  filepath.Join(dir, "etc", "telemt.toml"),
		calls: filepath.Join(dir, "calls.log"),
		fail:  filepath.Join(dir, "systemctl-fails"),
	}
	if err := os.Mkdir(sb.stubs, 0o755); err != nil {
		t.Fatal(err)
	}
	sb.stub("systemctl", `echo "$*" >> '`+sb.calls+`'; [ ! -e '`+sb.fail+`' ]`)
	sb.stub("chgrp", "exit 0")
	sb.stub("id", "exit 0") // пользователь telemt на выходе есть
	return sb
}

func (sb *deliverSandbox) stub(name, body string) {
	sb.t.Helper()
	if err := os.WriteFile(filepath.Join(sb.stubs, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		sb.t.Fatal(err)
	}
}

func (sb *deliverSandbox) deliver(body string) error {
	cmd := exec.Command("sh", "-c", telemtDeliverScript(sb.path, "telemt", []byte(body)))
	cmd.Env = append(os.Environ(), "PATH="+sb.stubs+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		return errors.New(err.Error() + ": " + string(out))
	}
	return nil
}

func (sb *deliverSandbox) restarts() int {
	log, _ := os.ReadFile(sb.calls)
	return strings.Count(string(log), "restart telemt")
}

// Лишний перезапуск telemt рвёт сессии людей, поэтому он допустим только при
// изменившемся конфиге: vpnbot отдаёт конфиг при каждом своём старте.
func TestTelemtDeliverScript_RestartsOnlyOnChange(t *testing.T) {
	sb := newDeliverSandbox(t)
	for _, body := range []string{
		"a = 1", // первая доставка: файла ещё нет
		"a = 1", // тот же конфиг: перезапуска быть не должно
		"a = 2", // конфиг изменился
	} {
		if err := sb.deliver(body); err != nil {
			t.Fatalf("доставка %q: %v", body, err)
		}
	}

	got, err := os.ReadFile(sb.path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(got)) != "a = 2" {
		t.Fatalf("конфиг на месте = %q, ожидался последний доставленный", got)
	}
	if _, err := os.Stat(sb.path + ".new"); !os.IsNotExist(err) {
		t.Fatal("временный файл .new остался после доставки")
	}
	if n := sb.restarts(); n != 2 {
		t.Fatalf("перезапусков telemt = %d, ожидалось 2 (первая доставка и изменение)", n)
	}
}

// telemt не перезапустился — значит, он работает со старым списком людей, и
// заблокированный продолжает ходить. Повтор доставки обязан перезапустить
// снова, хотя файл на диске уже новый.
func TestTelemtDeliverScript_RetriesRestartAfterFailure(t *testing.T) {
	sb := newDeliverSandbox(t)
	if err := os.WriteFile(sb.fail, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := sb.deliver("a = 1"); err == nil {
		t.Fatal("неудачный перезапуск telemt должен вернуться ошибкой: иначе выход не пометят отставшим")
	}

	os.Remove(sb.fail)
	if err := sb.deliver("a = 1"); err != nil {
		t.Fatalf("повтор доставки: %v", err)
	}
	if n := sb.restarts(); n != 2 {
		t.Fatalf("вызовов перезапуска = %d, ожидалось 2: повтор обязан перезапустить telemt", n)
	}
	if err := sb.deliver("a = 1"); err != nil {
		t.Fatal(err)
	}
	if n := sb.restarts(); n != 2 {
		t.Fatalf("после удачного перезапуска тот же конфиг снова перезапустил telemt (%d вызовов)", n)
	}
}

// Выход без telemt MTProto не обслуживает: секреты людей туда писать незачем.
func TestTelemtDeliverScript_WritesNothingWithoutTelemtUser(t *testing.T) {
	sb := newDeliverSandbox(t)
	sb.stub("id", "exit 1")
	if err := sb.deliver("a = 1"); err == nil {
		t.Fatal("доставка на выход без telemt должна вернуться ошибкой")
	}
	if _, err := os.Stat(filepath.Dir(sb.path)); !os.IsNotExist(err) {
		t.Fatal("на выходе без telemt создан каталог с конфигом")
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
