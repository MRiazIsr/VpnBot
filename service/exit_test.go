package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"vpnbot/database"

	"github.com/v2fly/v2ray-core/v4/app/stats/command"
)

func setExitEnv(t *testing.T, n, ip string) {
	t.Helper()
	_, line := testHostKeyLine(t)
	t.Setenv("EXIT"+n+"_IP", ip)
	t.Setenv("EXIT"+n+"_HOST_KEY", line)
	t.Setenv("EXIT"+n+"_SSH_USER", "")
	t.Setenv("EXIT"+n+"_SSH_PORT", "")
	t.Setenv("EXIT"+n+"_SSH_KEY_PATH", "/root/.ssh/ruvds_key")
}

func TestRemoteExits_NoneWithoutEnv(t *testing.T) {
	t.Setenv("EXIT2_IP", "")
	if got := remoteExits(); len(got) != 0 {
		t.Fatalf("без EXIT2_IP выходов быть не должно, получили %+v", got)
	}
}

func TestRemoteExits_ReadsNumberedBlocks(t *testing.T) {
	setExitEnv(t, "2", "203.0.113.2")
	setExitEnv(t, "3", "203.0.113.3")
	t.Setenv("EXIT4_IP", "")

	got := remoteExits()
	if len(got) != 2 {
		t.Fatalf("ожидали два выхода, получили %+v", got)
	}
	if got[0].Name != "exit2" || got[0].target.ip != "203.0.113.2" {
		t.Errorf("первый выход: %+v", got[0])
	}
	if got[1].Name != "exit3" || got[1].target.ip != "203.0.113.3" {
		t.Errorf("второй выход: %+v", got[1])
	}
	if got[0].target.user != "root" || got[0].target.port != "22" {
		t.Errorf("пользователь и порт по умолчанию — root и 22, получили %q и %q", got[0].target.user, got[0].target.port)
	}
}

// Выход получает ключи Reality и UUID всех пользователей: без закреплённого
// ключа хоста их получил бы любой сервер, ответивший на этом адресе.
func TestRemoteExit_HostKeyIsRequired(t *testing.T) {
	setExitEnv(t, "2", "203.0.113.2")
	t.Setenv("EXIT2_HOST_KEY", "")

	_, err := sshDial(remoteExits()[0].target)
	if err == nil || !strings.Contains(err.Error(), "EXIT2_HOST_KEY") {
		t.Fatalf("ожидали отказ с именем переменной EXIT2_HOST_KEY, получили %v", err)
	}
}

// Второй выход — копия локального: те же входы, ключи, пользователи и правила.
// Иначе профиль, который работает через один выход, не заработает через другой.
func TestBuildExitConfig_IsLocalConfigWithQuietLog(t *testing.T) {
	t.Setenv("JWT_SECRET", "test-secret-test-secret-test-secret")
	inbounds, users := xrayEntryFixture()

	local := buildSingBoxConfig(inbounds, users, nil, "")
	// На чужой площадке журнал соединений (кто и куда ходил) не ведём.
	local.Log.Level = "warn"
	want, _ := json.Marshal(local)

	got, _ := json.Marshal(buildExitConfig(inbounds, users))
	if string(got) != string(want) {
		t.Fatalf("конфиг выхода расходится с локальным:\nвыход:    %s\nлокальный: %s", got, want)
	}
	if !strings.Contains(string(got), `"tag":"xray-exit"`) {
		t.Fatal("на выходе нет внутреннего входа xray-exit: профили на Xray через него не пойдут")
	}
}

// Выход, до которого не дошёл конфиг, остаётся со старым списком людей:
// заблокированный продолжает ходить, новый не может войти. Такой выход
// помечается и получает конфиг при следующем опросе.
func TestExitSyncer_FailedDeliveryStaysStaleUntilSuccess(t *testing.T) {
	ex := RemoteExit{Name: "exit2"}
	fail := true
	s := &exitSyncer{push: func(RemoteExit, []byte) error {
		if fail {
			return errors.New("i/o timeout")
		}
		return nil
	}}

	if s.isStale("exit2") {
		t.Fatal("до первой доставки выход не считается отставшим")
	}
	if err := s.deliver(ex, []byte("{}")); err == nil {
		t.Fatal("ошибка доставки должна вернуться вызывающему")
	}
	if !s.isStale("exit2") {
		t.Fatal("после неудачной доставки выход должен быть помечен")
	}
	fail = false
	if err := s.deliver(ex, []byte("{}")); err != nil {
		t.Fatalf("повторная доставка: %v", err)
	}
	if s.isStale("exit2") {
		t.Fatal("после удачной доставки пометка должна сняться")
	}
}

// Первое чтение счётчиков после старта выбрасывается (см. statsPoller). Новый
// опросчик на каждый тик выбрасывал бы весь трафик выхода.
func TestExitPoller_IsReusedBetweenTicks(t *testing.T) {
	ex := RemoteExit{Name: "exit-test"}
	a, b := exitPoller(ex), exitPoller(ex)
	if a != b {
		t.Fatal("на каждый опрос создаётся новый statsPoller: трафик выхода не будет учтён")
	}
	if a.server != "exit-test" {
		t.Fatalf("трафик выхода должен писаться под его именем, получили %q", a.server)
	}
}

// Доставка конфига перечитывает sing-box и рвёт соединения. Пока один выход
// недоступен, исправный не должен получать конфиг заново каждую минуту.
func TestExitSyncer_RetryTouchesOnlyStaleExits(t *testing.T) {
	var pushed []string
	down := map[string]bool{"exit3": true}
	s := &exitSyncer{push: func(ex RemoteExit, _ []byte) error {
		pushed = append(pushed, ex.Name)
		if down[ex.Name] {
			return errors.New("i/o timeout")
		}
		return nil
	}}
	exits := []RemoteExit{{Name: "exit2"}, {Name: "exit3"}}
	for _, ex := range exits {
		s.deliver(ex, []byte("{}"))
	}

	pushed = nil
	builds := 0
	build := func() ([]byte, error) { builds++; return []byte("{}"), nil }
	s.retryStale(exits, build)
	if len(pushed) != 1 || pushed[0] != "exit3" {
		t.Fatalf("повтор должен идти только на отставший exit3, получили %v", pushed)
	}

	down["exit3"] = false
	s.retryStale(exits, build)
	pushed = nil
	s.retryStale(exits, build)
	if len(pushed) != 0 {
		t.Fatalf("после удачного повтора доставлять больше нечего, получили %v", pushed)
	}
	if builds != 2 {
		t.Fatalf("конфиг собирается только когда есть отставшие: ожидали 2 сборки, получили %d", builds)
	}
}

// Счётчики выхода читает только vpnbot и всегда со сбросом: всё, что в них
// лежит, ещё не учтено. Пока vpnbot не работал (перезагрузка управляющего
// сервера — ровно тот случай, ради которого нужен второй выход), люди ходили
// через выход. Первое чтение после старта этот трафик терять не должно.
func TestExitPoller_CountsTrafficFromFirstRead(t *testing.T) {
	newTrafficTestDB(t)
	database.DB.Create(&database.User{Username: "alice", UUID: "u1"})

	p := newExitPoller("exit2", func(ctx context.Context, reset bool) ([]*command.Stat, error) {
		return []*command.Stat{stat("user>>>alice>>>traffic>>>downlink", 500)}, nil
	})
	if err := p.poll(); err != nil {
		t.Fatal(err)
	}

	var row database.TrafficDaily
	if err := database.DB.Where("server = ?", "exit2").First(&row).Error; err != nil {
		t.Fatalf("трафик первого чтения не записан под сервером exit2: %v", err)
	}
	if row.Download != 500 {
		t.Fatalf("ожидали 500 байт, получили %d", row.Download)
	}
}
