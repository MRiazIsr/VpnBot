package bot

import (
	"fmt"
	"log"
	"regexp"

	"vpnbot/database"

	tele "gopkg.in/telebot.v3"
)

// Раздача файла своего приложения. Сервер файл не хранит и не отдаёт: админ
// присылает его боту документом, Telegram хранит файл, бот пересылает его людям
// по file_id.

// appFileRe — имя файла для телефонов. Общий файл (universal) втрое больше и
// нужен редко: по ошибке он заменил бы файл для всех, поэтому бот его не берёт.
var appFileRe = regexp.MustCompile(`^MRVPN_(\d+(?:\.\d+){1,3})_arm64-v8a\.apk$`)

const (
	appFileUnique = "app_file"
	appFileButton = "⬇️ Скачать приложение (Android)"
)

func registerAppFileHandlers(b *tele.Bot) {
	b.Handle(tele.OnDocument, receiveAppFile)
	b.Handle(&tele.Btn{Unique: appFileUnique}, sendAppFile)
}

// receiveAppFile принимает файл приложения только от админа: чужой файл здесь —
// подмена приложения для всех. Остальным бот на документы не отвечает, как раньше.
func receiveAppFile(c tele.Context) error {
	doc := c.Message().Document
	if doc == nil || !c.Message().Private() || c.Sender().ID != AdminID {
		return nil
	}
	m := appFileRe.FindStringSubmatch(doc.FileName)
	if m == nil {
		return c.Send("Этот файл не раздаю. Жду файл приложения для телефонов с именем вида MRVPN_0.1.1_arm64-v8a.apk.")
	}
	rel := database.AppRelease{FileID: doc.FileID, FileName: doc.FileName, Size: doc.FileSize, Version: m[1]}
	if err := database.DB.Create(&rel).Error; err != nil {
		log.Printf("bot: app file save failed: %v", err)
		return c.Send("Не получилось сохранить файл. Пришлите его ещё раз.")
	}
	return c.Send(fmt.Sprintf("Файл приложения принят: %s, версия %s, %s.\nЛюди с доступом получат его кнопкой «%s» под кодом входа.",
		rel.FileName, rel.Version, formatBytes(rel.Size), appFileButton))
}

// latestAppRelease — файл, который бот раздаёт сейчас.
func latestAppRelease() (database.AppRelease, bool) {
	var rel database.AppRelease
	err := database.DB.Order("id DESC").First(&rel).Error
	return rel, err == nil
}

// appFileMarkup — кнопка скачивания под кодом входа; nil, пока файла нет.
func appFileMarkup() *tele.ReplyMarkup {
	if _, ok := latestAppRelease(); !ok {
		return nil
	}
	rm := &tele.ReplyMarkup{}
	rm.Inline(rm.Row(rm.Data(appFileButton, appFileUnique)))
	return rm
}

func sendAppFile(c tele.Context) error {
	if !appReady() {
		return c.Send("Приложение пока не выдаётся.")
	}
	if _, err := activeUser(c.Sender().ID); err != nil {
		return c.Send(err.Error())
	}
	rel, ok := latestAppRelease()
	if !ok {
		return c.Send("Файл приложения пока не загружен.")
	}
	doc := &tele.Document{File: tele.File{FileID: rel.FileID}, Caption: appFileCaption(rel.Version)}
	if err := c.Send(doc); err != nil {
		log.Printf("bot: app file send failed: %v", err)
		return c.Send("Не получилось отправить файл. Попробуйте ещё раз.")
	}
	return nil
}

// appFileCaption — подпись к файлу; у Telegram предел 1024 знака.
func appFileCaption(version string) string {
	return "Приложение MRVPN для Android, версия " + version + ".\n\n" +
		"1. Нажмите на файл и выберите «Открыть» или «Установить».\n" +
		"2. Если телефон спросит разрешение на установку из Telegram, разрешите и вернитесь назад.\n" +
		"3. Если Play Защита предупредит о неизвестном приложении, выберите «Всё равно установить».\n" +
		"4. Откройте приложение: серый значок с замочной скважиной, подпись «MR».\n" +
		"5. Нажмите «Ввести код» и вставьте код из сообщения бота. Код выдаёт кнопка «" + appButtonText + "»."
}
