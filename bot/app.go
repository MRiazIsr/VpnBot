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

// appButtonText — кнопка закреплённой клавиатуры: выдаёт тот же код, что /app.
const appButtonText = "📲 Вход в приложение"

// registerAppHandlers — код для входа в своё приложение (service/dispatcher),
// человеку с действующим доступом: команда /app и кнопка закреплённой клавиатуры.
func registerAppHandlers(b *tele.Bot) {
	b.Handle("/app", sendAppCode)
	b.Handle(appButtonText, sendAppCode)
	registerAppFileHandlers(b)
}

// appReady — раздел приложения включён. Та же проверка, что у адресов /app/v1:
// код, который сервер не примет, не выдаём и кнопку для него не показываем.
func appReady() bool {
	return dispatcher.Ready(dispatcher.SettingsFromEnv(), probe.EnvSecret())
}

func sendAppCode(c tele.Context) error {
	if !appReady() {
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
	code, err := dispatcher.IssueCode(database.DB, probe.EnvSecret(), user.ID, dispatcher.CodeTTLBot, now)
	if err != nil {
		log.Printf("bot: app code failed: %v", err)
		return c.Send("Не получилось выдать код. Попробуйте ещё раз.")
	}
	// Моноширинный текст Telegram копирует одним нажатием, поэтому код без дефиса
	// и один в теге. В коде только знаки алфавита: экранировать для HTML нечего.
	opts := []any{tele.ModeHTML}
	if rm := appFileMarkup(); rm != nil { // человеку без приложения один код не поможет
		opts = append(opts, rm)
	}
	return c.Send("Код для входа в приложение:\n<code>"+code+"</code>\nНажмите на код, чтобы скопировать. Действует 7 дней, сработает один раз.", opts...)
}
