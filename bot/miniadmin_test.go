package bot

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"vpnbot/database"

	"github.com/gin-gonic/gin"
)

// Точка 1×1: настоящий PNG, тип определяется по содержимому.
var onePixel, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")

const gb = 1 << 30

// newMiniAdmin — мини-апп, в котором админ — человек 11, с поддельным Telegram.
func newMiniAdmin(t *testing.T) (*gin.Engine, database.User, *fakeAPI) {
	t.Helper()
	r, admin := newMiniApp(t, "active")
	setAdmin(t, 11)
	f := newFakeAPI(t)
	registerHandlers(newTestBot(t, f))
	return r, admin, f
}

type form map[string]string

// adminPost отправляет действие; fields["init"] заменяет подпись админа.
func adminPost(t *testing.T, r http.Handler, owner database.User, fields form, photos ...[]byte) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if _, ok := fields["init"]; !ok {
		_ = w.WriteField("init", initDataFor(testToken, 11, time.Now()))
	}
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	for _, p := range photos {
		fw, _ := w.CreateFormFile("photo", "photo.jpg")
		_, _ = fw.Write(p)
	}
	_ = w.Close()
	req := httptest.NewRequest("POST", miniPath(owner)+"admin", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func adminOK(t *testing.T, w *httptest.ResponseRecorder, out any) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatalf("код %d: %s", w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
}

func adminRefused(t *testing.T, w *httptest.ResponseRecorder, reason string) {
	t.Helper()
	var d struct{ Error string }
	_ = json.Unmarshal(w.Body.Bytes(), &d)
	if w.Code != http.StatusBadRequest || !strings.Contains(d.Error, reason) {
		t.Fatalf("ждали отказ %q, получили %d: %s", reason, w.Code, w.Body)
	}
}

func userByTG(tg int64) (u database.User) {
	database.DB.Where("telegram_id = ?", tg).First(&u)
	return u
}

func TestMiniAdmin_OnlyForAdmin(t *testing.T) {
	r, admin, f := newMiniAdmin(t)
	full, _ := stubApply(t)
	addUser(t, 12, "active")
	other := userByTG(12)
	now := time.Now()

	check := func(name string, owner database.User, init string, code int) {
		t.Helper()
		for _, action := range []string{"people", "status", "limit", "preview", "send", "нет такого"} {
			w := adminPost(t, r, owner, form{"init": init, "action": action, "id": fmt.Sprint(other.ID), "status": "banned", "add": "10", "text": "привет", "draft": "1"})
			if w.Code != code || strings.Contains(w.Body.String(), "u12") {
				t.Errorf("%s, %s: код %d, ждали %d: %s", name, action, w.Code, code, w.Body)
			}
		}
	}
	check("не админ", other, initDataFor(testToken, 12, now), 404)
	check("админ по чужому адресу", other, initDataFor(testToken, 11, now), 401)
	check("чужой по адресу админа", admin, initDataFor(testToken, 12, now), 401)
	check("подпись чужого бота", admin, initDataFor("987654321:OTHER_TOKEN_not_real_0123456789abcd", 11, now), 401)
	check("подпись устарела", admin, initDataFor(testToken, 11, now.Add(-2*time.Hour)), 401)
	check("без подписи", admin, "", 401)
	setAdmin(t, 0)
	check("админ не задан", admin, initDataFor(testToken, 11, now), 404)

	if u := userByTG(12); u.Status != "active" || u.TrafficLimit != 0 {
		t.Errorf("человек изменён: %+v", u)
	}
	if n := len(f.methods()); n != 0 || full.Load() != 0 {
		t.Errorf("обращений к Telegram %d, применений %d", n, full.Load())
	}
}

// Готовые тексты уходят только админу: по ним страница и узнаёт, что показать блок.
func TestMiniAdmin_BlockIsOfferedToAdminOnly(t *testing.T) {
	r, admin, _ := newMiniAdmin(t)
	addUser(t, 12, "active")
	get := func(u database.User) miniAppData {
		return miniJSON(t, miniRequest(r, "POST", miniPath(u)+"data", initDataFor(testToken, u.TelegramID, time.Now())))
	}
	if d := get(admin); len(d.Admin) == 0 || !strings.Contains(d.Admin[0].Text, "работаем над восстановлением") {
		t.Errorf("админу: %+v", d.Admin)
	}
	if d := get(userByTG(12)); len(d.Admin) != 0 {
		t.Errorf("обычному человеку: %+v", d.Admin)
	}
}

func TestMiniAdmin_BotNotConnectedYet(t *testing.T) {
	r, admin, _ := newMiniAdmin(t)
	adminPanel.Store(nil)
	adminRefused(t, adminPost(t, r, admin, form{"action": "people"}), "подключается")
}

func preview(t *testing.T, r http.Handler, admin database.User, text string, photos ...[]byte) string {
	t.Helper()
	var d struct {
		Draft      string
		Recipients int
	}
	adminOK(t, adminPost(t, r, admin, form{"action": "preview", "text": text}, photos...), &d)
	if d.Draft == "" || d.Recipients != 2 {
		t.Fatalf("показ: %+v", d)
	}
	return d.Draft
}

// Сначала показ себе, потом рассылка: без показа и повторно она не уходит.
func TestMiniAdmin_BroadcastText(t *testing.T) {
	r, admin, f := newMiniAdmin(t)
	addUser(t, 12, "active")
	addUser(t, 13, "banned")
	send := func(draft string) *httptest.ResponseRecorder {
		return adminPost(t, r, admin, form{"action": "send", "draft": draft})
	}
	adminRefused(t, send(""), "покажите")
	adminRefused(t, send("1"), "покажите")

	old := preview(t, r, admin, "черновик")
	draft := preview(t, r, admin, "  Привет, *звёздочки* и _подчёркивания_  ")
	if a, b := f.texts(11), f.texts(12); len(a) != 2 || a[1] != "Привет, *звёздочки* и _подчёркивания_" || len(b) != 0 {
		t.Fatalf("показ ушёл не только админу: %q, %q", a, b)
	}
	adminRefused(t, send(old), "покажите")

	var d struct{ Recipients int }
	adminOK(t, send(draft), &d)
	if d.Recipients != 2 {
		t.Errorf("получателей %d", d.Recipients)
	}
	eventually(t, func() bool { a := f.texts(11); return strings.Contains(a[len(a)-1], "Отправлено: 2") })
	adminRefused(t, send(draft), "покажите")
	if got := f.texts(12); len(got) != 1 || got[0] != "Привет, *звёздочки* и _подчёркивания_" {
		t.Errorf("человеку: %q", got)
	}
	if n := len(f.texts(13)); n != 0 {
		t.Errorf("закрытый получил %d сообщений", n)
	}
}

// Картинки загружаются один раз, при показе; людям уходят по file_id.
func TestMiniAdmin_BroadcastPhotos(t *testing.T) {
	for _, n := range []int{1, 3} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			r, admin, f := newMiniAdmin(t)
			addUser(t, 12, "active")
			method := "sendPhoto"
			if n > 1 {
				method = "sendMediaGroup"
				msg := func(i int) string {
					return fmt.Sprintf(`{"message_id":%d,"date":0,"chat":{"id":1,"type":"private"},"photo":[{"file_id":"f%d","file_unique_id":"u%d","width":1,"height":1}]}`, i, i, i)
				}
				f.on(method, func(map[string]any) (int, string) {
					return 200, `{"ok":true,"result":[` + msg(0) + "," + msg(1) + "," + msg(2) + `]}`
				})
			}
			draft := preview(t, r, admin, "подпись", [][]byte{onePixel, onePixel, onePixel}[:n]...)
			adminOK(t, adminPost(t, r, admin, form{"action": "send", "draft": draft}), &struct{}{})
			eventually(t, func() bool { return len(f.texts(11)) == 1 }) // отчёт

			calls := f.params(method)
			if len(calls) != 3 || !sameChat(calls[0]["chat_id"], 11) || !sameChat(calls[2]["chat_id"], 12) {
				t.Fatalf("%s: %v", method, calls)
			}
			sent := fmt.Sprint(calls[2]["photo"], calls[2]["caption"], calls[2]["media"])
			if !strings.Contains(sent, "f") || strings.Contains(sent, "attach://") || strings.Count(sent, "подпись") != 1 {
				t.Errorf("человеку ушло: %s", sent)
			}
			if n > 1 && (!strings.Contains(sent, `"f0"`) || !strings.Contains(sent, `"f2"`)) {
				t.Errorf("не все картинки: %s", sent)
			}
		})
	}
}

func TestMiniAdmin_PreviewLimits(t *testing.T) {
	r, admin, f := newMiniAdmin(t)
	eleven := make([][]byte, 11)
	for i := range eleven {
		eleven[i] = onePixel
	}
	for name, c := range map[string]struct {
		text   string
		photos [][]byte
		reason string
	}{
		"пусто":                 {" \n ", nil, "текст"},
		"длинный текст":         {strings.Repeat("я", 4097), nil, "4096"},
		"эмодзи считаются за 2": {strings.Repeat("😀", 2049), nil, "4096"},
		"длинная подпись":       {strings.Repeat("я", 1025), [][]byte{onePixel}, "1024"},
		"11 картинок":           {"x", eleven, "10"},
		"не картинка":           {"x", [][]byte{[]byte("%PDF-1.4 документ")}, "картинк"},
	} {
		t.Run(name, func(t *testing.T) {
			adminRefused(t, adminPost(t, r, admin, form{"action": "preview", "text": c.text}, c.photos...), c.reason)
		})
	}
	if n := len(f.methods()); n != 0 {
		t.Errorf("обращений к Telegram: %d", n)
	}
	// Картинка без подписи — можно.
	adminOK(t, adminPost(t, r, admin, form{"action": "preview"}, onePixel), &struct{}{})
}

// Отказ Telegram при показе не оставляет черновик, который можно разослать.
func TestMiniAdmin_FailedPreviewIsNotSendable(t *testing.T) {
	r, admin, f := newMiniAdmin(t)
	captureLog(t)
	f.on("sendMessage", func(map[string]any) (int, string) { return 200, blocked })
	adminRefused(t, adminPost(t, r, admin, form{"action": "preview", "text": "x"}), "Telegram")
	adminRefused(t, adminPost(t, r, admin, form{"action": "send", "draft": ""}), "покажите")
}

type personJSON struct {
	ID           uint
	Name, Status string
	Used, Limit  int64
	Self         bool
}

func TestMiniAdmin_People(t *testing.T) {
	r, admin, _ := newMiniAdmin(t)
	addUser(t, 12, "banned")
	database.DB.Model(&database.User{}).Where("telegram_id = 12").Updates(map[string]any{"traffic_used": 9 * gb, "traffic_limit": 30 * gb, "telegram_username": "anna"})
	addUser(t, 13, "active")
	database.DB.Where("telegram_id = 13").Delete(&database.User{})

	w := adminPost(t, r, admin, form{"action": "people"})
	var d struct{ People []personJSON }
	adminOK(t, w, &d)
	want := []personJSON{
		{ID: userByTG(12).ID, Name: "@anna", Status: "banned", Used: 9 * gb, Limit: 30 * gb},
		{ID: admin.ID, Name: "user_probe", Status: "active", Used: 5000, Limit: 9000, Self: true},
	}
	if fmt.Sprint(d.People) != fmt.Sprint(want) {
		t.Errorf("люди: %+v", d.People)
	}
	for _, secret := range []string{"uuid", "tok-"} {
		if strings.Contains(w.Body.String(), secret) {
			t.Errorf("в списке %q: %s", secret, w.Body)
		}
	}
}

func TestMiniAdmin_CloseAndReturnAccess(t *testing.T) {
	r, admin, f := newMiniAdmin(t)
	full, _ := stubApply(t)
	addUser(t, 12, "active")
	id := fmt.Sprint(userByTG(12).ID)
	set := func(id, status string) *httptest.ResponseRecorder {
		return adminPost(t, r, admin, form{"action": "status", "id": id, "status": status})
	}
	var d struct{ Person personJSON }
	adminOK(t, set(id, "banned"), &d)
	if d.Person.Status != "banned" || userByTG(12).Status != "banned" {
		t.Fatalf("не закрыт: %+v", d.Person)
	}
	eventually(t, func() bool { return full.Load() == 1 && menuButtons(f)["12"] == "default" })

	adminOK(t, set(id, "active"), &d)
	eventually(t, func() bool { return full.Load() == 2 && strings.HasPrefix(menuButtons(f)["12"], "https://") })

	// Лимит исчерпан: доступ вернёт добавка лимита, иначе учёт тут же закроет его снова.
	if err := database.DB.Model(&database.User{}).Where("telegram_id = 12").Updates(map[string]any{"status": "banned", "traffic_used": 31 * gb, "traffic_limit": 30 * gb}).Error; err != nil {
		t.Fatal(err)
	}
	adminOK(t, set(id, "active"), &d)
	if d.Person.Status != "expired" {
		t.Errorf("статус %q, ждали expired", d.Person.Status)
	}
	if time.Sleep(20 * time.Millisecond); full.Load() != 2 {
		t.Error("человек как был без доступа, так и остался, а связь рвётся у всех")
	}

	adminRefused(t, set(fmt.Sprint(admin.ID), "banned"), "Себе")
	adminRefused(t, set("999", "banned"), "не найден")
	adminRefused(t, set("", "banned"), "не найден")
	adminRefused(t, set(id, "expired"), "действие")
	if userByTG(11).Status != "active" {
		t.Error("админ закрыл себя")
	}
}

func TestMiniAdmin_RaiseLimit(t *testing.T) {
	r, admin, f := newMiniAdmin(t)
	full, _ := stubApply(t)
	addUser(t, 12, "active")
	id := fmt.Sprint(userByTG(12).ID)
	for _, c := range []struct {
		name, status string
		used, limit  int64
		add          string
		wantLimit    int64
		wantStatus   string
		applied      int32
	}{
		{"добавка", "active", 5 * gb, 30 * gb, "10", 40 * gb, "active", 0},
		{"исчерпавший возвращается", "expired", 30 * gb, 30 * gb, "10", 40 * gb, "active", 1},
		{"добавки мало", "expired", 55 * gb, 30 * gb, "10", 40 * gb, "expired", 0},
		{"закрытый вручную остаётся закрытым", "banned", 30 * gb, 30 * gb, "30", 60 * gb, "banned", 0},
		{"без лимита", "expired", 30 * gb, 30 * gb, "0", 0, "active", 1},
		{"снова с лимитом: добавка сверх потраченного", "active", 80 * gb, 0, "10", 90 * gb, "active", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			full.Store(0)
			buttons := len(f.params("setChatMenuButton"))
			if err := database.DB.Model(&database.User{}).Where("telegram_id = 12").Updates(map[string]any{"status": c.status, "traffic_used": c.used, "traffic_limit": c.limit}).Error; err != nil {
				t.Fatal(err)
			}
			var d struct{ Person personJSON }
			adminOK(t, adminPost(t, r, admin, form{"action": "limit", "id": id, "add": c.add}), &d)
			u := userByTG(12)
			if u.TrafficLimit != c.wantLimit || u.Status != c.wantStatus || u.TrafficUsed != c.used || d.Person.Limit != c.wantLimit {
				t.Errorf("стало %s %d/%d, в ответе %+v", u.Status, u.TrafficUsed, u.TrafficLimit, d.Person)
			}
			if c.applied == 1 {
				// Кнопка «Меню» — конец фоновой работы: дальше база снова свободна.
				eventually(t, func() bool { return full.Load() == 1 && len(f.params("setChatMenuButton")) == buttons+1 })
			} else if time.Sleep(20 * time.Millisecond); full.Load() != 0 {
				t.Error("настройки применены зря: у всех рвётся связь")
			}
		})
	}
	for _, bad := range []string{"", "-10", "1001", "x"} {
		adminRefused(t, adminPost(t, r, admin, form{"action": "limit", "id": id, "add": bad}), "действие")
	}
}
