package bot

import (
	"testing"

	"vpnbot/database"
)

// Заблокированный пользователь нажимал «Telegram Proxy» в старом меню и
// получал рабочую ссылку: статус не проверялся, а секрет создавался заново.
func TestTelemetLinksFor_RefusesNonActiveUser(t *testing.T) {
	for _, status := range []string{"banned", "expired"} {
		t.Run(status, func(t *testing.T) {
			newTestDB(t)
			database.DB.Create(&database.TelemetConfig{Enabled: true, Port: 9443, TLSDomain: "lk.rt.ru"})
			database.DB.Create(&database.User{Username: "bob", UUID: "u", SubscriptionToken: "t", TelegramID: 42, Status: status})

			if _, _, err := telemetLinksFor(42); err == nil {
				t.Fatalf("%s user must not get proxy links", status)
			}
			var n int64
			database.DB.Model(&database.TelemetUser{}).Count(&n)
			if n != 0 {
				t.Fatalf("a proxy secret was created for a %s user", status)
			}
		})
	}
}

func TestTelemetLinksFor_ActiveUserGetsLinks(t *testing.T) {
	newTestDB(t)
	database.DB.Create(&database.TelemetConfig{Enabled: true, Port: 9443, TLSDomain: "lk.rt.ru", ServerAddress: "cdn.example.org"})
	database.DB.Create(&database.User{Username: "alice", UUID: "u", SubscriptionToken: "t", TelegramID: 7, Status: "active"})

	if _, created, err := telemetLinksFor(7); err != nil || !created {
		t.Fatalf("active user must get links and a new secret: created=%v err=%v", created, err)
	}
}
