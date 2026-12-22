package bot

import (
	"strconv"
	"strings"
	"time"

	"vpnbot/database"
	"vpnbot/service/probe"

	tele "gopkg.in/telebot.v3"
)

// Москва живёт без перевода часов: постоянной зоны достаточно.
var probeMSK = time.FixedZone("MSK", 3*60*60)

// checkText — ответ на /check. Обычный текст: в Markdown ссылка с «_» ломает
// отправку целиком.
func checkText(link string) string {
	return "Проверка связи\n\n" +
		"1. Откройте ссылку в браузере телефона:\n" + link + "\n\n" +
		"2. Выберите своего оператора.\n" +
		"3. Выключите Wi-Fi и нажмите «Проверить». Проверка идёт 1–2 минуты и тратит до 5 МБ.\n\n" +
		"Ссылка личная. Сохраните её в закладки: страница открывается и без интернета."
}

// registerProbeHandlers — команды страницы-зонда (service/probe):
//
//	/check         — личная ссылка на страницу, любому активному пользователю
//	/probes [дней] — сводка замеров по операторам, только админу (1..90, по умолчанию 7)
func registerProbeHandlers(b *tele.Bot) {
	b.Handle("/check", func(c tele.Context) error {
		var user database.User
		if err := database.DB.Where("telegram_id = ?", c.Sender().ID).First(&user).Error; err != nil || user.Status != "active" {
			return c.Send("Проверка связи доступна только подключённым пользователям.")
		}
		cfg := probe.ConfigFromEnv()
		secret := probe.EnvSecret()
		key := probe.Key(secret, user.ID)
		// ParseKey отклоняет слишком короткий секрет: такую ссылку сервер не примет.
		if _, ok := probe.ParseKey(secret, key); !cfg.Enabled() || !ok {
			return c.Send("Проверка связи пока не включена.")
		}
		return c.Send(checkText("https://" + cfg.Host + "/check/" + key + "/"))
	})

	b.Handle("/probes", func(c tele.Context) error {
		if c.Sender().ID != AdminID {
			return nil
		}
		days, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(c.Text(), "/probes")))
		if err != nil || days < 1 || days > 90 {
			days = 7
		}
		rows := probe.Load(database.DB, time.Now().AddDate(0, 0, -days))
		for _, msg := range probe.FormatSummary(probe.Summarize(rows), probeMSK) {
			if err := c.Send(msg); err != nil {
				return err
			}
		}
		return nil
	})
}
