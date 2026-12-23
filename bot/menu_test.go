package bot

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"vpnbot/database"

	qrcode "github.com/skip2/go-qrcode"
	tele "gopkg.in/telebot.v3"
)

func markup(p map[string]any) string { return fmt.Sprint(p["reply_markup"]) }

// Клавиатура без is_persistent на телефоне прячется, и человек остаётся без кнопок.
func TestStart_SendsPersistentKeyboard(t *testing.T) {
	newTestDB(t)
	addUser(t, 11, "active")
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	for id, button := range map[int64]string{11: "🔑 Подключиться", 99: "📝 Подать заявку"} {
		b.ProcessUpdate(textUpdate(id, "/start"))
		sent := f.params("sendMessage")
		m := markup(sent[len(sent)-1])
		if !strings.Contains(m, `"is_persistent":true`) || !strings.Contains(m, button) {
			t.Errorf("id %d: клавиатура %s", id, m)
		}
	}
}

// Любой текст и кнопка, которой больше нет, возвращают меню, а не тишину.
func TestUnknownInput_BringsMenuBack(t *testing.T) {
	newTestDB(t)
	addUser(t, 11, "active")
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	b.ProcessUpdate(textUpdate(11, "где кнопки?"))
	b.ProcessUpdate(callbackUpdate(11, "health_bcast"))
	sent := f.params("sendMessage")
	if len(sent) != 2 {
		t.Fatalf("сообщений %d, ждали 2", len(sent))
	}
	for _, p := range sent {
		if !strings.Contains(markup(p), "🔑 Подключиться") {
			t.Errorf("нет меню: %s", markup(p))
		}
	}

	group := textUpdate(11, "разговор в группе")
	group.Message.Chat = &tele.Chat{ID: -5, Type: tele.ChatGroup}
	b.ProcessUpdate(group)
	if n := len(f.params("sendMessage")); n != 2 {
		t.Error("бот отвечает на обычный текст в группе")
	}
}

func TestCommands_RegisteredAndWork(t *testing.T) {
	newTestDB(t)
	setAdmin(t, 1)
	addUser(t, 11, "active")
	database.DB.Create(&database.InboundConfig{Tag: "DE", DisplayName: "DE", Protocol: "vless", Enabled: true})
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	setupCommands(b)
	set := f.params("setMyCommands")
	if len(set) != 2 {
		t.Fatalf("setMyCommands вызван %d раз, ждали 2 (все и админ)", len(set))
	}
	if all := fmt.Sprint(set[0]["commands"]); strings.Contains(all, "broadcast") || !strings.Contains(all, "connect") {
		t.Errorf("команды для всех: %s", all)
	}
	if adm := fmt.Sprint(set[1]["commands"]); !strings.Contains(adm, "broadcast") || !strings.Contains(adm, "connect") {
		t.Errorf("команды админа: %s", adm)
	}

	for cmd, want := range map[string]string{"/connect": "Подключение к VPN", "/status": "Ваш профиль", "/help": "Как подключиться"} {
		b.ProcessUpdate(textUpdate(11, cmd))
		got := f.texts(11)
		if len(got) == 0 || !strings.Contains(got[len(got)-1], want) {
			t.Errorf("%s: %q", cmd, got)
		}
	}
}

// Человек без доступа видит причину, а не меню и ссылки, которые не заработают.
func TestInactiveUser_SeesReasonEverywhere(t *testing.T) {
	for status, reason := range map[string]string{"expired": "Лимит трафика", "banned": "заблокирован"} {
		t.Run(status, func(t *testing.T) {
			newTestDB(t)
			addUser(t, 11, status)
			database.DB.Create(&database.InboundConfig{ID: 5, Tag: "DE", DisplayName: "DE", Protocol: "vless", Enabled: true})
			f := newFakeAPI(t)
			b := newTestBot(t, f)
			registerHandlers(b)

			updates := []tele.Update{
				textUpdate(11, "/start"), textUpdate(11, "/request"),
				textUpdate(11, "🔑 Подключиться"), textUpdate(11, "📊 Статус"),
				callbackUpdate(11, "conn_sub"), callbackUpdate(11, "conn_sub_qr"),
				callbackUpdate(11, "conn_link|5"), callbackUpdate(11, "conn_qr|5"),
				callbackUpdate(11, "status_refresh"),
			}
			for i, u := range updates {
				b.ProcessUpdate(u)
				got := f.texts(11)
				if len(got) != i+1 || !strings.Contains(got[i], reason) {
					t.Fatalf("действие %d: %q", i, got)
				}
			}
			if n := len(f.params("sendPhoto")); n != 0 {
				t.Errorf("отправлено QR-кодов: %d", n)
			}
		})
	}
}

// Кнопки живут в старых сообщениях: снятый сервер не должен выдавать мёртвую ссылку.
func TestConnLink_RetiredInboundIsRefused(t *testing.T) {
	newTestDB(t)
	addUser(t, 11, "active")
	database.DB.Create(&database.InboundConfig{ID: 5, Tag: "OFF", DisplayName: "OFF", Protocol: "vless"})
	database.DB.Model(&database.InboundConfig{}).Where("id = 5").Update("enabled", false)
	database.DB.Create(&database.InboundConfig{ID: 6, Tag: "HID", DisplayName: "HID", Protocol: "vless", Enabled: true, Hidden: true})
	database.DB.Create(&database.InboundConfig{ID: 7, Tag: "ON", DisplayName: "ON", Protocol: "vless", Enabled: true, ServerAddress: "192.0.2.1"})
	oldIP := ServerIP
	ServerIP = "192.0.2.2"
	t.Cleanup(func() { ServerIP = oldIP })
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	for _, data := range []string{"conn_link|5", "conn_qr|5", "conn_link|6", "conn_qr|6"} {
		b.ProcessUpdate(callbackUpdate(11, data))
		got := f.texts(11)
		if last := got[len(got)-1]; strings.Contains(last, "vless://") || !strings.Contains(last, "отключён") {
			t.Errorf("%s: %q", data, last)
		}
	}
	if n := len(f.params("sendPhoto")); n != 0 {
		t.Errorf("отправлено QR-кодов: %d", n)
	}
	b.ProcessUpdate(callbackUpdate(11, "conn_link|7"))
	got := f.texts(11)
	if !strings.Contains(got[len(got)-1], "vless://") {
		t.Errorf("рабочий сервер не выдал ссылку: %q", got[len(got)-1])
	}
}

func TestRequest_RepeatDoesNotSpamAdmin(t *testing.T) {
	newTestDB(t)
	setAdmin(t, 1)
	f := newFakeAPI(t)
	fail := true
	f.on("sendMessage", func(p map[string]any) (int, string) {
		if fail && sameChat(p["chat_id"], 1) {
			return http.StatusOK, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`
		}
		return http.StatusOK, defaultMessageJSON
	})
	b := newTestBot(t, f)
	registerHandlers(b)

	b.ProcessUpdate(textUpdate(99, "📝 Подать заявку")) // админ недоступен
	fail = false
	b.ProcessUpdate(textUpdate(99, "📝 Подать заявку")) // неудачная попытка не мешает повтору
	b.ProcessUpdate(textUpdate(99, "📝 Подать заявку")) // а вот это уже лишнее
	if n := len(f.texts(1)); n != 2 {
		t.Fatalf("админу ушло %d сообщений, ждали 2", n)
	}
	got := f.texts(99)
	if len(got) != 3 || !strings.Contains(got[2], "уже отправлена") {
		t.Fatalf("человеку: %q", got)
	}
}

// Удалённый из панели человек остаётся в базе (мягкое удаление) и держит имя
// user_<id>: новая запись не создавалась, а бот поздравлял с доступом.
func TestApprove_DeletedUserIsRestored(t *testing.T) {
	newTestDB(t)
	setAdmin(t, 1)
	full, _ := stubApply(t)
	old := database.User{Username: "user_99", UUID: "old", SubscriptionToken: "old", TelegramID: 99, Status: "expired", TrafficUsed: 5}
	database.DB.Create(&old)
	database.DB.Delete(&old)
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	b.ProcessUpdate(callbackUpdate(1, "approve|99"))
	eventually(t, func() bool { return full.Load() == 1 && countContaining(f.texts(1), "одобрен") == 1 })

	var u database.User
	if err := database.DB.Where("telegram_id = ?", 99).First(&u).Error; err != nil {
		t.Fatalf("пользователь не создан: %v", err)
	}
	if u.ID != old.ID || u.Status != "active" || u.TrafficUsed != 0 || u.UUID == "old" || u.SubscriptionToken == "old" {
		t.Fatalf("после одобрения: %+v", u)
	}
}

func TestApprove_SaveFailureIsReported(t *testing.T) {
	newTestDB(t)
	setAdmin(t, 1)
	full, _ := stubApply(t)
	// Имя занято живым пользователем с другим telegram_id.
	database.DB.Create(&database.User{Username: "user_99", UUID: "x", SubscriptionToken: "x", TelegramID: 5, Status: "active"})
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	b.ProcessUpdate(callbackUpdate(1, "approve|99"))
	if got := f.texts(1); len(got) != 1 || !strings.Contains(got[0], "Не удалось") {
		t.Fatalf("админу: %q", got)
	}
	if len(f.texts(99)) != 0 || full.Load() != 0 {
		t.Fatal("человека поздравили, хотя запись не создана")
	}
}

// QR и первая ссылка в тексте ведут на один и тот же вход прокси.
func TestTelemetPrimary_PrefersOwnCert(t *testing.T) {
	if got := (telemetLinks{OwnCert: "own", FakeTLS: "fake"}).primary(); got != "own" {
		t.Errorf("primary = %q", got)
	}
	if got := (telemetLinks{FakeTLS: "fake"}).primary(); got != "fake" {
		t.Errorf("primary = %q", got)
	}
}

// Звёздочки без разметки человек видит буквально, а ** в старом Markdown не жирнит.
func TestTexts_NoDoubleAsterisks(t *testing.T) {
	newTestDB(t)
	setAdmin(t, 1)
	addUser(t, 11, "active")
	database.DB.Create(&database.InboundConfig{Tag: "DE", DisplayName: "DE", Protocol: "vless", Enabled: true})
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)
	for _, u := range []tele.Update{
		textUpdate(99, "/start"), textUpdate(99, "/request"),
		textUpdate(11, "/connect"), textUpdate(11, "/status"),
	} {
		b.ProcessUpdate(u)
	}
	for _, s := range append(f.texts(99), f.texts(11)...) {
		if strings.Contains(s, "**") {
			t.Errorf("двойные звёздочки: %q", s)
		}
	}
}

// Ссылка и QR ведут на сайт, который открывается из России; пока адрес сайта
// не задан, бот выдаёт прежнюю ссылку.
func TestConnSub_LinkAndQRAddress(t *testing.T) {
	for host, want := range map[string]string{
		"www.site.test": "https://www.site.test/subscription/tok-u11-active",
		"":              "https://api.test:8443/sub/tok-u11-active",
	} {
		t.Run("host="+host, func(t *testing.T) {
			t.Setenv("SUBSCRIPTION_HOST", host)
			t.Setenv("SERVER_DOMAIN", "api.test:8443")
			newTestDB(t)
			addUser(t, 11, "active")
			f := newFakeAPI(t)
			b := newTestBot(t, f)
			registerHandlers(b)

			b.ProcessUpdate(callbackUpdate(11, "conn_sub"))
			b.ProcessUpdate(callbackUpdate(11, "conn_sub_qr"))

			if got := f.texts(11); len(got) != 1 || got[0] != "`"+want+"`" {
				t.Errorf("ссылка %q, ждали %s", got, want)
			}
			qr, err := qrcode.Encode(want, qrcode.Medium, 256)
			if err != nil {
				t.Fatal(err)
			}
			photos := f.params("sendPhoto")
			if len(photos) != 1 {
				t.Fatalf("отправлено QR-кодов: %d", len(photos))
			}
			if photos[0]["photo"] != string(qr) {
				t.Errorf("в QR не %s", want)
			}
		})
	}
}
