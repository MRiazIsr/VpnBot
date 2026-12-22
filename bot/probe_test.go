package bot

import (
	"strings"
	"testing"
	"time"

	"vpnbot/database"
	"vpnbot/service/probe"
)

const probeBotSecret = "0123456789abcdef0123456789abcdef"

func seedProbeUser(t *testing.T, telegramID int64, status string) database.User {
	t.Helper()
	u := database.User{UUID: "uuid-probe", Username: "user_probe", TelegramID: telegramID, Status: status, SubscriptionToken: "tok-probe"}
	if err := database.DB.Create(&u).Error; err != nil {
		t.Fatal(err)
	}
	return u
}

// /check выдаёт человеку его личную ссылку на страницу-зонд.
func TestCheck_SendsPersonalLink(t *testing.T) {
	newTestDB(t)
	t.Setenv("PROBE_HOST", "www.site.test")
	t.Setenv("JWT_SECRET", probeBotSecret)
	user := seedProbeUser(t, 11, "active")
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	b.ProcessUpdate(textUpdate(11, "/check"))

	got := f.texts(11)
	if len(got) != 1 {
		t.Fatalf("ждали одно сообщение, получили %d: %q", len(got), got)
	}
	want := "https://www.site.test/check/" + probe.Key([]byte(probeBotSecret), user.ID) + "/"
	if !strings.Contains(got[0], want) {
		t.Errorf("в сообщении нет ссылки %s:\n%s", want, got[0])
	}
	if !strings.Contains(got[0], "Wi-Fi") {
		t.Errorf("в сообщении нет подсказки про Wi-Fi:\n%s", got[0])
	}
	// Ссылка с подчёркиванием или звёздочкой в Markdown ломается: шлём обычным текстом.
	if pm := f.params("sendMessage")[0]["parse_mode"]; pm != nil && pm != "" {
		t.Errorf("parse_mode = %v, ждали обычный текст", pm)
	}
}

func TestCheck_DisabledOrStranger(t *testing.T) {
	cases := []struct {
		name, host, secret, status string
		sender                     int64
		want                       string
	}{
		{"зонд не включён", "", probeBotSecret, "active", 11, "пока не включена"},
		{"короткий секрет", "www.site.test", "short", "active", 11, "пока не включена"},
		{"незнакомый человек", "www.site.test", probeBotSecret, "active", 12, "только подключённым"},
		{"заблокированный", "www.site.test", probeBotSecret, "banned", 11, "только подключённым"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			newTestDB(t)
			t.Setenv("PROBE_HOST", c.host)
			t.Setenv("JWT_SECRET", c.secret)
			seedProbeUser(t, 11, c.status)
			f := newFakeAPI(t)
			b := newTestBot(t, f)
			registerHandlers(b)

			b.ProcessUpdate(textUpdate(c.sender, "/check"))

			got := f.texts(c.sender)
			if len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Fatalf("ждали одно сообщение с %q, получили %q", c.want, got)
			}
			if strings.Contains(got[0], "/check/") {
				t.Errorf("ссылка выдана, хотя не должна: %s", got[0])
			}
		})
	}
}

// Сводку замеров видит только владелец.
func TestProbes_AdminOnly(t *testing.T) {
	newTestDB(t)
	old := AdminID
	AdminID = 99
	t.Cleanup(func() { AdminID = old })
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	b.ProcessUpdate(textUpdate(11, "/probes"))
	if got := f.texts(11); len(got) != 0 {
		t.Fatalf("не админ получил ответ: %q", got)
	}

	b.ProcessUpdate(textUpdate(99, "/probes"))
	if got := f.texts(99); len(got) != 1 || got[0] != "Замеров нет." {
		t.Fatalf("пустая сводка: %q", got)
	}

	report := probe.Report{RunID: "run-00000001", TakenAt: time.Now().Unix(), Operator: "МТС", Results: []probe.ReportResult{
		{ID: "ru:ya.ru", Mode: probe.ModeReach, Kind: probe.KindRU, OK: true},
	}}
	if _, err := probe.Save(database.DB, 1, report, time.Now()); err != nil {
		t.Fatal(err)
	}
	b.ProcessUpdate(textUpdate(99, "/probes 3"))
	got := f.texts(99)
	if len(got) != 2 || !strings.Contains(got[1], "МТС") || !strings.Contains(got[1], "ru:ya.ru") {
		t.Fatalf("сводка с замером: %q", got)
	}
}
