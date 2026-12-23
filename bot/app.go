package bot

import (
	"log"
	"strconv"
	"time"

	"vpnbot/database"
	"vpnbot/service/dispatcher"
	"vpnbot/service/probe"

	tele "gopkg.in/telebot.v3"
)

// appCodesPerHour — сколько кодов в час бот выдаёт одному человеку: каждый код —
// запись в базу.
const appCodesPerHour = 5

var appCodeCap = dispatcher.NewKeyCap(appCodesPerHour, time.Hour)

// registerAppHandlers — команда своего приложения (service/dispatcher):
//
//	/app — одноразовый код для входа в приложение, человеку с действующим доступом
//
// Ответы — обычный текст: код не должен зависеть от разметки.
func registerAppHandlers(b *tele.Bot) {
	b.Handle("/app", func(c tele.Context) error {
		secret := probe.EnvSecret()
		// Та же проверка, что у адресов /app/v1: код, который сервер не примет, не выдаём.
		if !dispatcher.Ready(dispatcher.SettingsFromEnv(), secret) {
			return c.Send("Приложение пока не выдаётся.")
		}
		user, err := activeUser(c.Sender().ID)
		if err != nil {
			return c.Send(err.Error())
		}
		now := time.Now()
		if !appCodeCap.Allow(strconv.FormatUint(uint64(user.ID), 10), now) {
			return c.Send("Слишком много кодов за час. Возьмите код из прошлых сообщений или попробуйте позже.")
		}
		code, err := dispatcher.IssueCode(database.DB, secret, user.ID, dispatcher.CodeTTLBot, now)
		if err != nil {
			log.Printf("bot: app code failed: %v", err)
			return c.Send("Не получилось выдать код. Попробуйте ещё раз.")
		}
		return c.Send("Код для входа в приложение: " + dispatcher.FormatCode(code) + "\nДействует 7 дней, сработает один раз.")
	})
}
