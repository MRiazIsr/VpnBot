package bot

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"time"
	"vpnbot/database"
	"vpnbot/service"

	"github.com/google/uuid"
	"github.com/skip2/go-qrcode"
	tele "gopkg.in/telebot.v3"
	"gopkg.in/telebot.v3/middleware"
)

var AdminID int64 = 0
var ServerIP string

// Делаем переменную Bot глобальной, чтобы main.go мог к ней обращаться
var Bot *tele.Bot

func Start(token string, adminID int64) {
	AdminID = adminID

	ServerIP = os.Getenv("SERVER_IP")
	if ServerIP == "" {
		log.Println("WARNING: SERVER_IP is not set, connection links will be broken")
	}

	pref := tele.Settings{
		Token:   token,
		Poller:  newPoller(10 * time.Second),
		OnError: onBotError,
	}

	b := connectWithRetry(func() (*tele.Bot, error) { return tele.NewBot(pref) },
		newBackoff(connectMinPause, connectMaxPause), time.Sleep)

	// Сохраняем экземпляр бота в глобальную переменную
	Bot = b

	registerHandlers(b)
	go func() { // в фоне: медленный ответ Telegram не задерживает приём нажатий
		setupCommands(b)
		syncMenuButtons(b)
	}()

	b.Start()
}

// registerHandlers регистрирует меню и все обработчики. Сети и базы при
// регистрации не трогает (обработчики могут, когда их вызовут).
func registerHandlers(b *tele.Bot) {
	// Middleware запоминается в момент Handle, поэтому Use стоит до любого Handle.
	b.Use(middleware.Recover(func(err error) {
		log.Printf("bot: handler panic: %v\n%s", err, debug.Stack())
	}), ackCallback, dropRepeats(newPressGuard(repeatWindow, time.Now)))

	br := &broadcaster{} // одна рассылка за раз
	registerProbeHandlers(b)
	registerAppHandlers(b)

	// Медленные перегенерации настроек идут в фоне, а не в обработчике нажатия.
	apply := newApplier(func() error { return applyFull() }, func() error { return applyTelemt() })

	// --- Menus ---

	// Главное меню
	menu := &tele.ReplyMarkup{ResizeKeyboard: true, IsPersistent: true}
	btnStatus := menu.Text("📊 Статус")
	btnConnect := menu.Text("🔑 Подключиться")
	btnHelp := menu.Text("🆘 Помощь")
	menu.Reply(menu.Row(btnStatus, btnConnect), menu.Row(btnHelp))

	// Гостевое меню
	guestMenu := &tele.ReplyMarkup{ResizeKeyboard: true, IsPersistent: true}
	btnRequest := guestMenu.Text("📝 Подать заявку")
	btnCheck := guestMenu.Text("🔄 Проверить статус")
	guestMenu.Reply(guestMenu.Row(btnRequest), guestMenu.Row(btnCheck))

	// --- Handlers ---

	checkStatus := func(c tele.Context) error {
		var user database.User
		result := database.DB.Where("telegram_id = ?", c.Sender().ID).First(&user)

		if result.Error != nil {
			var existingUser database.User
			if c.Sender().ID == AdminID {
				if err := database.DB.Where("username = 'MRiaz' AND telegram_id = 0").First(&existingUser).Error; err == nil {
					existingUser.TelegramID = c.Sender().ID
					database.DB.Save(&existingUser)
					return c.Send("✅ Ваш профиль администратора успешно привязан!", menu)
				}
			}
			return c.Send("👋 Вы не зарегистрированы в системе.\n\nНажмите «📝 Подать заявку», чтобы запросить доступ.", guestMenu)
		}

		defer setMenuButton(b, c.Sender().ID) // после ответа: доступ могли поменять из панели
		if _, err := activeUser(c.Sender().ID); err != nil {
			return c.Send(err.Error())
		}

		return c.Send("✅ Выберите действие:", menu)
	}

	b.Handle("/start", checkStatus)
	b.Handle(&btnCheck, checkStatus)
	b.Handle(tele.OnCallback, checkStatus) // кнопки, обработчика которых уже нет
	b.Handle(tele.OnText, func(c tele.Context) error {
		if !c.Message().Private() {
			return nil
		}
		return checkStatus(c)
	})

	requests := newPressGuard(requestWindow, time.Now)
	handleRequest := func(c tele.Context) error {
		var user database.User
		if database.DB.Where("telegram_id = ?", c.Sender().ID).First(&user).Error == nil {
			return checkStatus(c)
		}
		key := strconv.FormatInt(c.Sender().ID, 10)
		if !requests.allow(key) {
			return c.Send("⏳ Заявка уже отправлена. Ожидайте ответа администратора.", guestMenu)
		}

		// Красивое имя пользователя в уведомлении админу
		userLink := c.Sender().Username
		if userLink == "" {
			firstName := escapeMarkdown(c.Sender().FirstName)
			userLink = fmt.Sprintf("[%s](tg://user?id=%d)", firstName, c.Sender().ID)
		} else {
			userLink = "@" + escapeMarkdown(userLink)
		}

		msg := fmt.Sprintf("🔔 *Новая заявка!*\nUser: %s\nID: `%d`", userLink, c.Sender().ID)

		approveBtn := &tele.ReplyMarkup{}
		btnApprove := approveBtn.Data("✅ Одобрить", "approve", fmt.Sprintf("%d", c.Sender().ID))
		approveBtn.Inline(approveBtn.Row(btnApprove))

		targetAdmin := AdminID

		_, err := b.Send(&tele.User{ID: targetAdmin}, msg, approveBtn, tele.ModeMarkdown)
		if err != nil {
			log.Println("Ошибка отправки админу:", err)
			requests.forget(key)
			return c.Send("❌ Ошибка отправки заявки (не настроен админ).")
		}

		return c.Send("⏳ Заявка отправлена администратору.\nОжидайте уведомления или нажмите «🔄 Проверить статус» позже.", guestMenu)
	}

	b.Handle("/request", handleRequest)
	b.Handle(&btnRequest, handleRequest)

	b.Handle(&tele.Btn{Unique: "approve"}, func(c tele.Context) error {
		if c.Sender().ID != AdminID {
			return nil
		}
		targetIDStr := c.Data()
		targetID := parseInt(targetIDStr)

		var exists database.User
		if database.DB.Where("telegram_id = ?", targetID).First(&exists).Error == nil {
			return c.Edit("⚠️ Этот пользователь уже добавлен.")
		}

		// 1. Техническое имя (для VLESS конфига) всегда user_ID
		vlessUsername := fmt.Sprintf("user_%d", targetID)

		// 2. Пытаемся узнать реальный юзернейм для админки
		tgUsername := ""
		chat, err := b.ChatByID(targetID)
		if err == nil && chat.Username != "" {
			tgUsername = chat.Username
		}

		newUser := database.User{
			UUID:              uuid.New().String(),
			Username:          vlessUsername,
			TelegramUsername:  tgUsername,
			TelegramID:        targetID,
			Status:            "active",
			TrafficLimit:      30 * 1024 * 1024 * 1024,
			SubscriptionToken: database.GenerateToken(),
		}

		if err := saveApproved(&newUser); err != nil {
			log.Printf("bot: approve save failed: %v", err)
			return c.Edit(fmt.Sprintf("❌ Не удалось добавить пользователя %s: %v", vlessUsername, err))
		}

		adminMsg := c.Message()
		if err := c.Edit(fmt.Sprintf("⏳ Пользователь %s (%s) добавлен, применяю настройки…", vlessUsername, tgUsername)); err != nil {
			log.Printf("bot: approve edit failed: %v", err)
		}

		apply.request(true, func(err error) {
			if err != nil {
				if _, e := b.Edit(adminMsg, fmt.Sprintf("⚠️ Пользователь %s (%s) добавлен, но настройки не применились: %v\nПовторите перезагрузку настроек из панели.", vlessUsername, tgUsername, err)); e != nil {
					log.Printf("bot: approve report failed: %v", e)
				}
				return
			}
			if _, e := b.Send(&tele.User{ID: targetID}, "🎉 Поздравляем! Ваш доступ одобрен.\n\nТеперь вы можете пользоваться VPN. Нажмите кнопку ниже, чтобы подключиться.", menu); e != nil {
				log.Printf("bot: approve notify user failed: %v", e)
			}
			setMenuButton(b, targetID)
			if _, e := b.Edit(adminMsg, fmt.Sprintf("✅ Пользователь %s (%s) одобрен.", vlessUsername, tgUsername)); e != nil {
				log.Printf("bot: approve report failed: %v", e)
			}
		})
		return nil
	})

	handleConnect := func(c tele.Context) error {
		if _, err := activeUser(c.Sender().ID); err != nil {
			return c.Send(err.Error())
		}

		inbounds := connectableInbounds()
		if len(inbounds) == 0 {
			return c.Send("⚠️ Нет доступных подключений.")
		}

		connectMenu := &tele.ReplyMarkup{}
		rows := []tele.Row{}

		// Master subscription button
		btnSub := connectMenu.Data("⭐ Авто-подключение (рекомендуется)", "conn_sub")
		btnSubQR := connectMenu.Data("📷 QR-код", "conn_sub_qr")
		rows = append(rows, connectMenu.Row(btnSub, btnSubQR))

		// Individual inbound buttons
		for _, ib := range inbounds {
			label := ib.DisplayName
			if ib.Protocol == "mask" || ib.Protocol == "xdns" {
				label = ib.DisplayName + " (Happ)"
			}
			btnLink := connectMenu.Data(fmt.Sprintf("🔗 %s", label), "conn_link", fmt.Sprintf("%d", ib.ID))
			btnQR := connectMenu.Data(fmt.Sprintf("📷 %s", label), "conn_qr", fmt.Sprintf("%d", ib.ID))
			rows = append(rows, connectMenu.Row(btnLink, btnQR))
		}
		// Кнопка Telegram Proxy (если telemt включён)
		var telemetCfg database.TelemetConfig
		if database.DB.First(&telemetCfg).Error == nil && telemetCfg.Enabled {
			btnProxy := connectMenu.Data("📡 Telegram Proxy", "conn_tg_proxy")
			btnProxyQR := connectMenu.Data("📷 QR Proxy", "conn_tg_proxy_qr")
			rows = append(rows, connectMenu.Row(btnProxy, btnProxyQR))
		}

		connectMenu.Inline(rows...)

		text := "🔑 *Подключение к VPN*\n\n" +
			"⭐ *Авто-подключение* — одна ссылка на все серверы.\n" +
			"Приложение само выберет лучший и переключится, если один перестанет работать. " +
			"Также настройки обновляются автоматически — не нужно ничего менять вручную.\n\n" +
			"Ниже — отдельные серверы, если хотите выбрать конкретный."
		return c.Send(text, connectMenu, tele.ModeMarkdown)
	}
	b.Handle("/connect", handleConnect)
	b.Handle(&btnConnect, handleConnect)

	b.Handle(&tele.Btn{Unique: "conn_sub"}, func(c tele.Context) error {
		user, err := activeUser(c.Sender().ID)
		if err != nil {
			return c.Send(err.Error())
		}
		subURL := buildSubURL(user.SubscriptionToken)
		return c.Send(fmt.Sprintf("`%s`", subURL), tele.ModeMarkdown)
	})

	b.Handle(&tele.Btn{Unique: "conn_sub_qr"}, func(c tele.Context) error {
		user, err := activeUser(c.Sender().ID)
		if err != nil {
			return c.Send(err.Error())
		}
		subURL := buildSubURL(user.SubscriptionToken)

		qr, qrErr := qrcode.Encode(subURL, qrcode.Medium, 256)
		if qrErr != nil {
			return c.Send("❌ Ошибка генерации QR кода.")
		}

		photo := &tele.Photo{File: tele.FromReader(bytes.NewReader(qr)), Caption: "Авто-подключение — в Happ нажмите «+» и отсканируйте этот код"}
		return c.Send(photo)
	})

	b.Handle(&tele.Btn{Unique: "conn_link"}, func(c tele.Context) error {
		ib, user, err := getInboundAndUser(c)
		if err != nil {
			return c.Send(err.Error())
		}
		// xdns раздаётся не ссылкой, а полным JSON-конфигом Xray: Happ его
		// импортирует целиком, а vless-ссылку с пост-квантовым шифрованием +
		// finalmask отвергает как невалидную.
		if ib.Protocol == "xdns" {
			return sendXDNSConfig(c, ib, user)
		}
		addr := linkServerAddr(ib)
		if addr == "" {
			return c.Send(maskUnavailableMsg)
		}
		link := service.GenerateLinkForInbound(ib, user, addr)
		if link == "" {
			return c.Send(emptyLinkMsg(ib))
		}
		if ib.Protocol == "mask" {
			warning := "⚠️ Основное приложение — **Happ**. Также подойдут v2rayNG, v2rayN, Streisand. Hiddify и Shadowrocket эту ссылку не поймут."
			return c.Send(fmt.Sprintf("`%s`\n\n%s", link, warning), tele.ModeMarkdown)
		}
		return c.Send(fmt.Sprintf("`%s`", link), tele.ModeMarkdown)
	})

	b.Handle(&tele.Btn{Unique: "conn_qr"}, func(c tele.Context) error {
		ib, user, err := getInboundAndUser(c)
		if err != nil {
			return c.Send(err.Error())
		}
		// Для xdns QR не годится (конфиг слишком большой) — шлём JSON-файл.
		if ib.Protocol == "xdns" {
			return sendXDNSConfig(c, ib, user)
		}
		addr := linkServerAddr(ib)
		if addr == "" {
			return c.Send(maskUnavailableMsg)
		}
		link := service.GenerateLinkForInbound(ib, user, addr)
		if link == "" {
			return c.Send(emptyLinkMsg(ib))
		}

		qr, qrErr := qrcode.Encode(link, qrcode.Medium, 256)
		if qrErr != nil {
			return c.Send("❌ Ошибка генерации QR кода.")
		}

		photo := &tele.Photo{File: tele.FromReader(bytes.NewReader(qr)), Caption: qrCaption(ib)}
		return c.Send(photo)
	})

	// Обработчик кнопки Telegram Proxy — ссылка
	b.Handle(&tele.Btn{Unique: "conn_tg_proxy"}, func(c tele.Context) error {
		links, created, err := telemetLinksFor(c.Sender().ID)
		if err != nil {
			return c.Send(err.Error())
		}
		if !created {
			return c.Send(telemetLinksText(links))
		}
		if err := c.Send("⏳ Готовлю ссылку, это займёт несколько секунд…"); err != nil {
			log.Printf("bot: send failed: %v", err)
		}
		to := c.Sender()
		apply.request(false, func(err error) {
			if err != nil {
				log.Printf("bot: telemt apply failed: %v", err)
				if _, e := b.Send(to, "❌ Не получилось подготовить ссылку. Попробуйте ещё раз через минуту."); e != nil {
					log.Printf("bot: send telemt failure notice failed: %v", e)
				}
				return
			}
			if _, e := b.Send(to, telemetLinksText(links)); e != nil {
				log.Printf("bot: send telemt links failed: %v", e)
			}
		})
		return nil
	})

	// Обработчик кнопки Telegram Proxy — QR-код
	b.Handle(&tele.Btn{Unique: "conn_tg_proxy_qr"}, func(c tele.Context) error {
		links, created, err := telemetLinksFor(c.Sender().ID)
		if err != nil {
			return c.Send(err.Error())
		}
		sendQR := func(send func(what interface{}, opts ...interface{}) error) error {
			qr, qrErr := qrcode.Encode(links.primary(), qrcode.Medium, 256)
			if qrErr != nil {
				return send("❌ Ошибка генерации QR кода.")
			}
			return send(&tele.Photo{File: tele.FromReader(bytes.NewReader(qr)), Caption: "Telegram Proxy — сканируйте камерой Telegram"})
		}
		if !created {
			return sendQR(c.Send)
		}
		if err := c.Send("⏳ Готовлю ссылку, это займёт несколько секунд…"); err != nil {
			log.Printf("bot: send failed: %v", err)
		}
		to := c.Sender()
		apply.request(false, func(err error) {
			if err != nil {
				log.Printf("bot: telemt apply failed: %v", err)
				if _, e := b.Send(to, "❌ Не получилось подготовить ссылку. Попробуйте ещё раз через минуту."); e != nil {
					log.Printf("bot: send telemt failure notice failed: %v", e)
				}
				return
			}
			if e := sendQR(func(what interface{}, opts ...interface{}) error {
				_, e := b.Send(to, what, opts...)
				return e
			}); e != nil {
				log.Printf("bot: send telemt QR failed: %v", e)
			}
		})
		return nil
	})

	handleStatus := func(c tele.Context) error {
		user, err := activeUser(c.Sender().ID)
		if err != nil {
			return c.Send(err.Error())
		}
		msg, rm := getStatusMsg(user)
		return c.Send(msg, tele.ModeMarkdown, rm)
	}
	b.Handle("/status", handleStatus)
	b.Handle(&btnStatus, handleStatus)

	b.Handle(&tele.Btn{Unique: "status_refresh"}, func(c tele.Context) error {
		user, err := activeUser(c.Sender().ID)
		if err != nil {
			return c.Send(err.Error())
		}
		msg, rm := getStatusMsg(user)
		return c.Edit(msg, tele.ModeMarkdown, rm)
	})

	handleHelp := func(c tele.Context) error {
		return c.Send(helpText, tele.ModeMarkdown)
	}
	b.Handle("/help", handleHelp)
	b.Handle(&btnHelp, handleHelp)

	// /traffic — учёт трафика (только админ):
	//   /traffic            — топ пользователей за текущий месяц
	//   /traffic <username> — помесячная история пользователя
	//   /traffic inbounds   — трафик по подключениям за 7 дней
	b.Handle("/traffic", func(c tele.Context) error {
		if c.Sender().ID != AdminID {
			return nil
		}
		arg := strings.TrimSpace(strings.TrimPrefix(c.Text(), "/traffic"))
		switch {
		case arg == "":
			return c.Send(trafficTopMsg())
		case arg == "inbounds":
			return c.Send(trafficInboundsMsg())
		default:
			return c.Send(trafficUserMsg(arg))
		}
	})

	b.Handle("/broadcast", func(c tele.Context) error {
		if c.Sender().ID != AdminID {
			return c.Send("⛔ Только администратор может отправлять рассылку.")
		}

		text := strings.TrimSpace(strings.TrimPrefix(c.Text(), "/broadcast"))
		if text == "" {
			return c.Send("Использование: `/broadcast <текст сообщения>`", tele.ModeMarkdown)
		}

		ids := broadcastRecipients()
		adminID := c.Sender().ID
		started := br.start(func() {
			sent, failed := sendToAll(b, ids, text, time.Sleep)
			if _, err := b.Send(&tele.User{ID: adminID},
				fmt.Sprintf("📨 Рассылка завершена.\n✅ Отправлено: %d\n❌ Ошибок: %d", sent, failed)); err != nil {
				log.Printf("bot: broadcast report failed: %v", err)
			}
		})
		if !started {
			return c.Send("⏳ Рассылка уже идёт, дождитесь отчёта.")
		}
		return c.Send(fmt.Sprintf("📨 Рассылка запущена, получателей: %d. Отчёт пришлю по окончании.", len(ids)))
	})

}

func getInboundAndUser(c tele.Context) (database.InboundConfig, database.User, error) {
	idStr := c.Data()
	id, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		return database.InboundConfig{}, database.User{}, fmt.Errorf("❌ Неверный ID инбаунда.")
	}

	var ib database.InboundConfig
	if err := database.DB.Where("enabled = ? AND hidden = ?", true, false).First(&ib, id).Error; err != nil {
		return database.InboundConfig{}, database.User{}, fmt.Errorf("❌ Этот сервер отключён. Нажмите «🔑 Подключиться» и выберите другой.")
	}

	user, err := activeUser(c.Sender().ID)
	if err != nil {
		return database.InboundConfig{}, database.User{}, err
	}

	return ib, user, nil
}

// maskUnavailableMsg — RUVDS_IP не задан, поэтому mask-инбаунду некуда
// указывать ссылку (linkServerAddr вернёт "" — единственный такой случай).
const maskUnavailableMsg = "❌ RUVDS_IP не задан — маска недоступна."

// emptyLinkMsg — GenerateLinkForInbound вернул "" (протокол-специфичная
// причина отличается: у mask — не найден/выключен внутренний VLESS-инбаунд,
// у xdns — ещё не выполнен setup, XDNSEncryption пуст).
func emptyLinkMsg(ib database.InboundConfig) string {
	if ib.Protocol == "xdns" {
		return "❌ XDNS ещё не настроен — выполните setup."
	}
	return "❌ Не удалось собрать ссылку: внутренний инбаунд маски не найден."
}

// linkServerAddr — адрес сервера для ссылки инбаунда. Mask-инбаунды живут
// только на RuVDS (Xray-сайдкар), остальные — как раньше, через ServerIP.
func linkServerAddr(ib database.InboundConfig) string {
	if ib.Protocol == "mask" {
		return service.GetRuVDSIP()
	}
	return ServerIP
}

// qrCaption — подпись к QR: для масок клиент другой.
func qrCaption(ib database.InboundConfig) string {
	if ib.Protocol == "mask" || ib.Protocol == "xdns" {
		return fmt.Sprintf("%s — откройте в Happ (или v2rayNG / Streisand; Hiddify не подойдёт)", ib.DisplayName)
	}
	if ib.Protocol == "shadowtls" { // Happ его не умеет
		return fmt.Sprintf("%s — сканируйте в Hiddify", ib.DisplayName)
	}
	return fmt.Sprintf("%s — в Happ нажмите «+» и отсканируйте этот код", ib.DisplayName)
}

// sendXDNSConfig отправляет xdns-инбаунд полным JSON-конфигом Xray файлом.
// Happ импортирует его целиком (добавить конфиг из файла), а vless-ссылку с
// finalmask он отвергает как невалидную. Домен и резолверы уже внутри конфига —
// вручную ничего вводить не нужно.
func sendXDNSConfig(c tele.Context, ib database.InboundConfig, user database.User) error {
	cfg := service.GenerateXDNSClientConfig(ib, user)
	if cfg == "" {
		return c.Send(emptyLinkMsg(ib))
	}
	doc := &tele.Document{
		File:     tele.FromReader(strings.NewReader(cfg)),
		FileName: fmt.Sprintf("xdns-%s.json", user.Username),
		Caption: "XDNS — импортируйте этот файл в Happ как конфиг (добавить из файла/буфера), " +
			"не как ссылку-подписку. Резолверы уже внутри. " +
			"Если Happ файл не принимает — обновите Happ до последней версии (нужно ядро Xray 26.10 или новее).",
	}
	return c.Send(doc)
}

func getStatusMsg(user database.User) (string, *tele.ReplyMarkup) {
	// 1. Трафик и лимит
	used := formatBytes(user.TrafficUsed)
	limit := formatBytes(user.TrafficLimit)
	month := service.UserMonthTraffic(user.ID, service.CurrentMonth())

	limitStr := limit
	if user.TrafficLimit == 0 {
		limitStr = "∞ (Безлимит)"
	}

	// 2. Считаем ОБЩЕЕ количество пользователей
	var totalUsers int64
	database.DB.Model(&database.User{}).Where("status = ?", "active").Count(&totalUsers)

	// 3. Формируем сообщение
	msg := fmt.Sprintf(
		"📊 *Статус сервера*\n"+
			"👥 Активных пользователей: *%d*\n\n"+
			"👤 *Ваш профиль:* `%s`\n"+
			"📅 За месяц: *%s*\n"+
			"📉 Всего: *%s*\n"+
			"📈 Лимит: *%s*\n\n"+
			"Обновлено в %s (МСК)", // без времени Telegram отклоняет правку, в которой ничего не изменилось
		totalUsers, user.Username, formatBytes(month.Up+month.Down), used, limitStr, time.Now().In(probeMSK).Format("15:04:05"),
	)

	rm := &tele.ReplyMarkup{}
	btnRefresh := rm.Data("🔄 Обновить", "status_refresh")
	rm.Inline(append(miniAppRow(rm, user), rm.Row(btnRefresh))...)

	return msg, rm
}

func parseInt(s string) int64 {
	var i int64
	fmt.Sscanf(s, "%d", &i)
	return i
}

func escapeMarkdown(s string) string {
	replacer := strings.NewReplacer(
		"_", "\\_",
		"*", "\\*",
		"`", "\\`",
		"[", "\\[",
	)
	return replacer.Replace(s)
}

// buildSubURL — адрес подписки. SUBSCRIPTION_HOST — сайт на RuVDS, который
// открывается из России без VPN: nginx переводит /subscription/ в /sub/ vpnbot.
func buildSubURL(token string) string {
	if host := os.Getenv("SUBSCRIPTION_HOST"); host != "" {
		return fmt.Sprintf("https://%s/subscription/%s", host, token)
	}
	domain := os.Getenv("SERVER_DOMAIN")
	if domain != "" {
		return fmt.Sprintf("https://%s/sub/%s", domain, token)
	}
	return fmt.Sprintf("https://%s:8085/sub/%s", ServerIP, token)
}

// telemetLinks — ссылки tg://proxy на один и тот же прокси в разных режимах.
// Секрет у всех трёх общий, отличается только префикс, поэтому дополнительные
// режимы ничего не стоят пользователю: та же учётка, другой способ маскировки.
type telemetLinks struct {
	// OwnCert — FakeTLS под нашим собственным именем и сертификатом.
	// Идёт первым: на мобильных операторах он единственный уверенно проходит,
	// потому что не подделывает чужой домен. Пусто если второй инстанс выключен.
	OwnCert string
	FakeTLS string // ee<secret><домен> — старый вход, эмулирует чужой домен
	Secure  string // dd<secret> — обфускация без TLS, пусто если режим выключен
	Classic string // <secret> — голый MTProto, пусто если режим выключен
}

// primary — ссылка, которую показываем первой и кодируем в QR.
func (l telemetLinks) primary() string {
	if l.OwnCert != "" {
		return l.OwnCert
	}
	return l.FakeTLS
}

// telemetLinksText собирает текст со ссылками tg://proxy для сообщения.
func telemetLinksText(links telemetLinks) string {
	// Порядок не косметический: первой идёт та, что реально проходит у
	// мобильных операторов. Прежняя основная остаётся ниже — у части
	// пользователей она работает, и ломать им ничего не нужно.
	primary, rest := links.primary(), []string{}
	if links.OwnCert != "" {
		rest = append(rest, links.FakeTLS)
	}
	rest = append(rest, links.Secure, links.Classic)

	msg := "📡 Основная ссылка:\n\n" + primary
	n := 0
	for _, link := range rest {
		if link == "" {
			continue
		}
		if n == 0 {
			msg += "\n\nЕсли основная не подключается — попробуйте запасные, " +
				"они ходят другим способом. Аккаунт и лимиты те же."
		}
		n++
		msg += fmt.Sprintf("\n\n📡 Запасная %d:\n\n%s", n, link)
	}
	return msg
}

// telemetLinksFor возвращает ссылки tg://proxy для пользователя во всех
// включённых режимах. created — секрет создан только что: конфиг telemt ещё
// не перегенерирован, перегенерацию должен запросить вызывающий.
func telemetLinksFor(telegramID int64) (links telemetLinks, created bool, err error) {
	var out telemetLinks

	user, err := activeUser(telegramID)
	if err != nil {
		return out, false, err
	}

	var cfg database.TelemetConfig
	if err := database.DB.First(&cfg).Error; err != nil || !cfg.Enabled {
		return out, false, fmt.Errorf("❌ Telegram Proxy не настроен.")
	}

	// Ищем или создаём TelemetUser (атомарно через FirstOrCreate)
	var tu database.TelemetUser
	result := database.DB.Where("user_id = ? AND telemet_config_id = ?", user.ID, cfg.ID).
		Attrs(database.TelemetUser{
			Label:  user.Username,
			Secret: service.GenerateSecret(),
		}).
		FirstOrCreate(&tu)
	if result.Error != nil {
		return out, false, fmt.Errorf("❌ Ошибка создания секрета прокси.")
	}
	created = result.RowsAffected > 0

	serverAddr := cfg.ServerAddress
	if serverAddr == "" {
		serverAddr = ServerIP
	}

	tlsDomain := cfg.TLSDomain
	if tlsDomain == "" {
		tlsDomain = "dl.google.com"
	}

	// Порт в ссылке может отличаться от порта прослушивания: см. TelemetConfig.LinkPort.
	linkPort := cfg.LinkPort
	if linkPort == 0 {
		linkPort = cfg.Port
	}

	// classic/secure идут своим портом: 443 им не подходит, там nginx разбирает
	// SNI, которого у них нет. См. TelemetConfig.AltPort.
	altPort := cfg.AltPort
	if altPort == 0 {
		altPort = cfg.Port
	}

	out.FakeTLS = service.GenerateTelemetProxyLink(serverAddr, linkPort, tu.Secret, tlsDomain)
	if cfg.AltTLSDomain != "" {
		// Тот же адрес и порт, что у основной — отличается только имя в SNI,
		// а значит и сертификат, которым мы отвечаем.
		out.OwnCert = service.GenerateTelemetProxyLink(serverAddr, linkPort, tu.Secret, cfg.AltTLSDomain)
	}
	if cfg.SecureEnabled {
		out.Secure = service.GenerateTelemetSecureLink(serverAddr, altPort, tu.Secret)
	}
	if cfg.ClassicEnabled {
		out.Classic = service.GenerateTelemetClassicLink(serverAddr, altPort, tu.Secret)
	}
	return out, created, nil
}

func formatBytes(b int64) string {
	if b == 0 {
		return "0.00 MB"
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// --- /traffic (админ). Обычный текст без Markdown: в именах есть "_". ---

func trafficTopMsg() string {
	month := service.CurrentMonth()
	rows := service.TopUsersForMonth(month, 20)
	if len(rows) == 0 {
		return fmt.Sprintf("📊 Трафик за %s: данных пока нет.", month)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "📊 Трафик за %s (месяц / всего):\n\n", month)
	for i, r := range rows {
		fmt.Fprintf(&sb, "%d. %s — %s / %s\n", i+1, r.Username, formatBytes(r.Up+r.Down), formatBytes(r.Total))
	}
	sb.WriteString("\n/traffic <username> — история, /traffic inbounds — по подключениям")
	return sb.String()
}

func trafficUserMsg(username string) string {
	var user database.User
	if err := database.DB.Where("username = ?", username).First(&user).Error; err != nil {
		return "❌ Пользователь не найден: " + username
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "👤 %s\nВсего: %s", user.Username, formatBytes(user.TrafficUsed))
	if user.TrafficLimit > 0 {
		fmt.Fprintf(&sb, " из %s", formatBytes(user.TrafficLimit))
	}
	sb.WriteString("\n\n")
	hist := service.UserMonthlyHistory(user.ID, 6)
	if len(hist) == 0 {
		sb.WriteString("Помесячной истории пока нет.")
	}
	for _, m := range hist {
		fmt.Fprintf(&sb, "%s: %s (↑%s ↓%s)\n", m.Month, formatBytes(m.Up+m.Down), formatBytes(m.Up), formatBytes(m.Down))
	}
	return sb.String()
}

func trafficInboundsMsg() string {
	now := time.Now()
	from := now.AddDate(0, 0, -6).Format("2006-01-02")
	to := now.AddDate(0, 0, 1).Format("2006-01-02") // с запасом на разницу UTC/MSK
	rows := service.InboundTrafficRange(from, to)
	if len(rows) == 0 {
		return "📡 Трафика по подключениям за 7 дней пока нет."
	}
	type key struct{ tag, server string }
	total := map[key]int64{}
	byDay := map[string]int64{}
	var days []string
	for _, r := range rows {
		total[key{r.Tag, r.Server}] += r.Up + r.Down
		if _, ok := byDay[r.Day]; !ok {
			days = append(days, r.Day)
		}
		byDay[r.Day] += r.Up + r.Down
	}
	keys := make([]key, 0, len(total))
	for k := range total {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return total[keys[i]] > total[keys[j]] })

	var sb strings.Builder
	sb.WriteString("📡 Подключения за 7 дней:\n\n")
	for _, k := range keys {
		fmt.Fprintf(&sb, "%s (%s) — %s\n", k.tag, k.server, formatBytes(total[k]))
	}
	sb.WriteString("\nПо дням:\n")
	for _, d := range days {
		fmt.Fprintf(&sb, "%s — %s\n", d, formatBytes(byDay[d]))
	}
	return sb.String()
}

// connectableInbounds — входы для меню подключения: включённые и не скрытые,
// в порядке sort_order.
func connectableInbounds() []database.InboundConfig {
	var inbounds []database.InboundConfig
	database.DB.Where("enabled = ? AND hidden = ?", true, false).Order("sort_order").Find(&inbounds)
	return inbounds
}
