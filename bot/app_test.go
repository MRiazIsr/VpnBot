package bot

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"vpnbot/database"
	"vpnbot/service/dispatcher"
)

var appCodeMessage = regexp.MustCompile(`^Код для входа в приложение: ([A-Z2-9]{4}-[A-Z2-9]{4})\nДействует 7 дней, сработает один раз\.$`)

// resetAppCodeCap — счётчик кодов общий на процесс: каждому тесту — свой.
func resetAppCodeCap(t *testing.T) {
	t.Helper()
	appCodeCap = dispatcher.NewKeyCap(appCodesPerHour, time.Hour)
}

func appCodes(t *testing.T) []database.AppLoginCode {
	t.Helper()
	var codes []database.AppLoginCode
	if err := database.DB.Find(&codes).Error; err != nil {
		t.Fatal(err)
	}
	return codes
}

// /app выдаёт человеку с доступом одноразовый код для входа в приложение.
func TestApp_IssuesCodeToActiveUser(t *testing.T) {
	newTestDB(t)
	resetAppCodeCap(t)
	t.Setenv("APP_HOSTS", "https://www.site.test")
	t.Setenv("JWT_SECRET", probeBotSecret)
	user := seedProbeUser(t, 11, "active")
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	b.ProcessUpdate(textUpdate(11, "/app"))

	got := f.texts(11)
	if len(got) != 1 {
		t.Fatalf("ждали одно сообщение, получили %d: %q", len(got), got)
	}
	m := appCodeMessage.FindStringSubmatch(got[0])
	if m == nil {
		t.Fatalf("текст ответа: %q", got[0])
	}
	// Обычный текст: разметка в ответе с кодом не нужна и может его испортить.
	if pm := f.params("sendMessage")[0]["parse_mode"]; pm != nil && pm != "" {
		t.Errorf("parse_mode = %v, ждали обычный текст", pm)
	}

	codes := appCodes(t)
	if len(codes) != 1 || codes[0].UserID != user.ID || codes[0].UsedAt != nil {
		t.Fatalf("коды в базе: %+v", codes)
	}
	if left := time.Until(codes[0].ExpiresAt); left < 7*24*time.Hour-time.Minute || left > 7*24*time.Hour+time.Minute {
		t.Errorf("срок кода %v, ждали около 7 суток", left)
	}
	if strings.Contains(codes[0].CodeHash, strings.ReplaceAll(m[1], "-", "")) {
		t.Error("код лежит в базе открытым текстом")
	}
	// Код из сообщения — настоящий: по нему входит устройство этого человека.
	key, err := dispatcher.Login(database.DB, []byte(probeBotSecret), m[1], "device-aaaaaaaaaaaa", dispatcher.Meta{}, time.Now())
	if err != nil {
		t.Fatalf("вход по коду из бота: %v", err)
	}
	if _, owner, err := dispatcher.Auth(database.DB, []byte(probeBotSecret), key, time.Now()); err != nil || owner.ID != user.ID {
		t.Errorf("устройство записано на пользователя %d, %v; ждали %d", owner.ID, err, user.ID)
	}
}

func TestApp_OffWithoutHosts(t *testing.T) {
	for name, env := range map[string][2]string{
		"раздел не включён": {"", probeBotSecret},
		"короткий секрет":   {"https://www.site.test", "short"},
	} {
		t.Run(name, func(t *testing.T) {
			newTestDB(t)
			resetAppCodeCap(t)
			t.Setenv("APP_HOSTS", env[0])
			t.Setenv("JWT_SECRET", env[1])
			seedProbeUser(t, 11, "active")
			f := newFakeAPI(t)
			b := newTestBot(t, f)
			registerHandlers(b)

			b.ProcessUpdate(textUpdate(11, "/app"))

			if got := f.texts(11); len(got) != 1 || got[0] != "Приложение пока не выдаётся." {
				t.Fatalf("ответ: %q", got)
			}
			if codes := appCodes(t); len(codes) != 0 {
				t.Errorf("кодов в базе %d, ждали 0", len(codes))
			}
		})
	}
}

func TestApp_InactiveUserGetsNoCode(t *testing.T) {
	cases := []struct {
		name, status string
		sender       int64
		want         string
	}{
		{"заблокированный", "banned", 11, "заблокирован"},
		{"лимит исчерпан", "expired", 11, "Лимит трафика"},
		{"незнакомый человек", "active", 12, "не найден"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			newTestDB(t)
			resetAppCodeCap(t)
			t.Setenv("APP_HOSTS", "https://www.site.test")
			t.Setenv("JWT_SECRET", probeBotSecret)
			seedProbeUser(t, 11, c.status)
			f := newFakeAPI(t)
			b := newTestBot(t, f)
			registerHandlers(b)

			b.ProcessUpdate(textUpdate(c.sender, "/app"))

			got := f.texts(c.sender)
			if len(got) != 1 || !strings.Contains(got[0], c.want) || strings.Contains(got[0], "Код для входа") {
				t.Fatalf("ждали одно сообщение с %q и без кода, получили %q", c.want, got)
			}
			if codes := appCodes(t); len(codes) != 0 {
				t.Errorf("кодов в базе %d, ждали 0", len(codes))
			}
		})
	}
}

// Каждый код — запись в базу: человек не может просить их без счёта.
func TestApp_CodeRateLimit(t *testing.T) {
	newTestDB(t)
	resetAppCodeCap(t)
	t.Setenv("APP_HOSTS", "https://www.site.test")
	t.Setenv("JWT_SECRET", probeBotSecret)
	seedProbeUser(t, 11, "active")
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	for i := 0; i <= appCodesPerHour; i++ {
		b.ProcessUpdate(textUpdate(11, "/app"))
	}
	got := f.texts(11)
	if len(got) != appCodesPerHour+1 {
		t.Fatalf("ответов %d, ждали %d", len(got), appCodesPerHour+1)
	}
	for i, text := range got[:appCodesPerHour] {
		if !appCodeMessage.MatchString(text) {
			t.Errorf("ответ %d: %q", i+1, text)
		}
	}
	if last := got[appCodesPerHour]; !strings.Contains(last, "Слишком много") || strings.Contains(last, "Код для входа") {
		t.Errorf("ответ сверх предела: %q", last)
	}
	if codes := appCodes(t); len(codes) != appCodesPerHour {
		t.Errorf("кодов в базе %d, ждали %d", len(codes), appCodesPerHour)
	}
}
