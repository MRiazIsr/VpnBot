package bot

import (
	"log"

	tele "gopkg.in/telebot.v3"
)

// setupCommands заполняет кнопку «Меню» Telegram. Она видна всегда, даже когда
// нижняя клавиатура потерялась (новый телефон, очищенный чат).
func setupCommands(b *tele.Bot) {
	cmds := []tele.Command{
		{Text: "connect", Description: "🔑 Подключиться"},
		{Text: "status", Description: "📊 Статус"},
		{Text: "help", Description: "🆘 Помощь"},
		{Text: "start", Description: "Показать кнопки"},
	}
	if err := b.SetCommands(cmds); err != nil {
		log.Printf("bot: set commands failed: %v", err)
	}
	if AdminID == 0 {
		return
	}
	admin := append(cmds,
		tele.Command{Text: "traffic", Description: "Трафик за месяц"},
		tele.Command{Text: "broadcast", Description: "Рассылка: /broadcast текст"},
		tele.Command{Text: "probes", Description: "Замеры связи по операторам"},
		tele.Command{Text: "check", Description: "Моя ссылка на замер связи"},
	)
	if err := b.SetCommands(admin, tele.CommandScope{Type: tele.CommandScopeChat, ChatID: AdminID}); err != nil {
		log.Printf("bot: set admin commands failed: %v", err)
	}
}
