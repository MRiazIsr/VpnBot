package bot

import (
	"strings"
	"testing"

	"vpnbot/database"

	tele "gopkg.in/telebot.v3"
)

const (
	testAppFile     = "MRVPN_0.1.1_arm64-v8a.apk"
	testAppFileSize = 29006095
)

func documentUpdate(sender int64, fileID, name string, size int64) tele.Update {
	return tele.Update{ID: 1, Message: &tele.Message{
		ID:       1,
		Sender:   &tele.User{ID: sender},
		Chat:     &tele.Chat{ID: sender, Type: tele.ChatPrivate},
		Document: &tele.Document{File: tele.File{FileID: fileID, FileSize: size}, FileName: name},
	}}
}

func appReleases(t *testing.T) []database.AppRelease {
	t.Helper()
	var rels []database.AppRelease
	if err := database.DB.Order("id").Find(&rels).Error; err != nil {
		t.Fatal(err)
	}
	return rels
}

// newAppFileBot — бот с включённым разделом приложения, админом 1 и человеком 11.
func newAppFileBot(t *testing.T, status string) (*fakeAPI, *tele.Bot) {
	t.Helper()
	newTestDB(t)
	resetAppCodeCap(t)
	setAdmin(t, 1)
	t.Setenv("APP_HOSTS", "https://www.site.test")
	t.Setenv("JWT_SECRET", probeBotSecret)
	seedProbeUser(t, 11, status)
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)
	return f, b
}

// Админ присылает файл приложения боту документом: бот запоминает file_id, сам
// файл остаётся у Telegram. Новый файл заменяет прежний.
func TestAppFile_AdminUploadIsStored(t *testing.T) {
	f, b := newAppFileBot(t, "active")

	b.ProcessUpdate(documentUpdate(1, "FILE-1", testAppFile, testAppFileSize))

	rels := appReleases(t)
	if len(rels) != 1 || rels[0].FileID != "FILE-1" || rels[0].FileName != testAppFile || rels[0].Size != testAppFileSize || rels[0].Version != "0.1.1" {
		t.Fatalf("запись о файле: %+v", rels)
	}
	got := f.texts(1)
	if len(got) != 1 || !strings.Contains(got[0], testAppFile) || !strings.Contains(got[0], "0.1.1") || !strings.Contains(got[0], "27.66 MB") {
		t.Fatalf("ответ админу: %q", got)
	}

	b.ProcessUpdate(documentUpdate(1, "FILE-2", "MRVPN_0.2.0_arm64-v8a.apk", 100))
	b.ProcessUpdate(callbackUpdate(11, "app_file"))
	docs := f.params("sendDocument")
	if len(docs) != 1 || docs[0]["document"] != "FILE-2" {
		t.Fatalf("людям ушёл не последний файл: %v", docs)
	}
}

// Подменить приложение для всех может только админ, и только файлом для телефонов.
func TestAppFile_UploadRefused(t *testing.T) {
	cases := []struct {
		name   string
		sender int64
		file   string
		want   string // чем отвечает бот; пусто — молчит
	}{
		{"человек с доступом", 11, testAppFile, ""},
		{"посторонний", 99, testAppFile, ""},
		{"общий файл", 1, "MRVPN_0.1.1_universal.apk", "arm64-v8a"},
		{"чужой файл", 1, "photo.apk", "arm64-v8a"},
		{"архив исходников", 1, "mrvpn-0.1.1-source.zip", "arm64-v8a"},
		{"подделка имени", 1, "MRVPN_0.1.1_arm64-v8a.apk.exe", "arm64-v8a"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, b := newAppFileBot(t, "active")

			b.ProcessUpdate(documentUpdate(c.sender, "FILE-X", c.file, 100))

			if rels := appReleases(t); len(rels) != 0 {
				t.Fatalf("файл принят: %+v", rels)
			}
			got := f.texts(c.sender)
			if c.want == "" && len(got) != 0 {
				t.Errorf("бот ответил: %q", got)
			}
			if c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
				t.Errorf("ответ: %q, ждали упоминание %q", got, c.want)
			}
		})
	}
}

// Кнопка скачивания стоит под кодом входа: человеку без приложения код не поможет.
func TestAppFile_ButtonUnderCode(t *testing.T) {
	f, b := newAppFileBot(t, "active")

	b.ProcessUpdate(textUpdate(11, appButtonText))
	if m := markup(f.params("sendMessage")[0]); strings.Contains(m, "app_file") {
		t.Errorf("файла нет, а кнопка скачивания есть: %s", m)
	}

	b.ProcessUpdate(documentUpdate(1, "FILE-1", testAppFile, testAppFileSize))
	b.ProcessUpdate(textUpdate(11, "/app"))
	var last map[string]any
	for _, p := range f.params("sendMessage") {
		if sameChat(p["chat_id"], 11) {
			last = p
		}
	}
	if !appCodeMessage.MatchString(last["text"].(string)) {
		t.Fatalf("текст с кодом изменился: %q", last["text"])
	}
	if m := markup(last); !strings.Contains(m, "app_file") || !strings.Contains(m, "Скачать приложение") {
		t.Errorf("под кодом нет кнопки скачивания: %s", m)
	}
}

func TestAppFile_SendsDocumentToActiveUser(t *testing.T) {
	f, b := newAppFileBot(t, "active")
	b.ProcessUpdate(documentUpdate(1, "FILE-1", testAppFile, testAppFileSize))

	b.ProcessUpdate(callbackUpdate(11, "app_file"))

	docs := f.params("sendDocument")
	if len(docs) != 1 || !sameChat(docs[0]["chat_id"], 11) || docs[0]["document"] != "FILE-1" {
		t.Fatalf("документ: %v", docs)
	}
	caption, _ := docs[0]["caption"].(string)
	if !strings.Contains(caption, "0.1.1") || !strings.Contains(caption, "Установить") || len([]rune(caption)) > 1024 {
		t.Errorf("подпись к файлу (%d знаков): %q", len([]rune(caption)), caption)
	}
}

// Файл — тоже выдача: без доступа, без файла и при выключенном разделе его нет.
func TestAppFile_NotSent(t *testing.T) {
	cases := []struct {
		name, status, hosts string
		upload              bool
		want                string
	}{
		{"заблокированный", "banned", "https://www.site.test", true, "заблокирован"},
		{"лимит исчерпан", "expired", "https://www.site.test", true, "Лимит трафика"},
		{"файл не загружен", "active", "https://www.site.test", false, "пока не загружен"},
		{"раздел выключен", "active", "", true, "пока не выдаётся"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, b := newAppFileBot(t, c.status)
			if c.upload {
				database.DB.Create(&database.AppRelease{FileID: "FILE-1", FileName: testAppFile, Size: testAppFileSize, Version: "0.1.1"})
			}
			t.Setenv("APP_HOSTS", c.hosts)

			b.ProcessUpdate(callbackUpdate(11, "app_file"))

			if docs := f.params("sendDocument"); len(docs) != 0 {
				t.Fatalf("файл отправлен: %v", docs)
			}
			if got := f.texts(11); len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Errorf("ответ: %q, ждали %q", got, c.want)
			}
		})
	}
}
