package bot

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"vpnbot/database"
	"vpnbot/service"
	"vpnbot/service/probe"

	"github.com/gin-gonic/gin"
	qrcode "github.com/skip2/go-qrcode"
)

// signInitData подписывает поля так, как это делает Telegram (hash в конце).
func signInitData(token string, fields [][2]string) string {
	mac := func(key, msg string) string {
		m := hmac.New(sha256.New, []byte(key))
		m.Write([]byte(msg))
		return string(m.Sum(nil))
	}
	// Поля в тестах перечислены по алфавиту.
	lines, q := []string{}, url.Values{}
	for _, f := range fields {
		lines = append(lines, f[0]+"="+f[1])
		q.Set(f[0], f[1])
	}
	q.Set("hash", hex.EncodeToString([]byte(mac(mac("WebAppData", token), strings.Join(lines, "\n")))))
	return q.Encode()
}

func initDataFor(token string, id int64, at time.Time) string {
	return signInitData(token, [][2]string{
		{"auth_date", strconv.FormatInt(at.Unix(), 10)},
		{"query_id", "AAEtest"},
		{"user", fmt.Sprintf(`{"id":%d,"first_name":"Тест & Ко"}`, id)},
	})
}

func TestInitDataUser(t *testing.T) {
	// Строка собрана отдельной программой по документации Telegram; тем же кодом
	// сверен настоящий опубликованный пример. Поле signature входит в подпись.
	const vector = "query_id=AAEtest&user=%7B%22id%22%3A11%2C%22first_name%22%3A%22%D0%A2%D0%B5%D1%81%D1%82+%26+%D0%9A%D0%BE%22%2C%22language_code%22%3A%22ru%22%7D&auth_date=1700000000&signature=c2ln-_nature&hash=f372e44fef6ba0ac759faf8f32390e4957c701e51655e1591a8f223b22956fdd"
	signed := time.Unix(1700000000, 0)

	for _, c := range []struct {
		name, token, data string
		now               time.Time
		id                int64 // 0 — отказ
	}{
		{"верная подпись", testToken, vector, signed.Add(time.Minute), 11},
		{"почти час", testToken, vector, signed.Add(59 * time.Minute), 11},
		{"старше часа", testToken, vector, signed.Add(61 * time.Minute), 0},
		{"подменён человек", testToken, strings.Replace(vector, "%3A11%2C", "%3A12%2C", 1), signed, 0},
		{"подменено время", testToken, strings.Replace(vector, "1700000000", "1700009999", 1), signed, 0},
		{"лишнее поле", testToken, vector + "&start_param=x", signed, 0},
		{"второй user после подписи", testToken, vector + "&user=%7B%22id%22%3A12%7D", signed, 11},
		{"второй user перед подписью", testToken, "user=%7B%22id%22%3A12%7D&" + vector, signed, 0},
		{"чужой бот", "987654321:OTHER_TOKEN_not_real_0123456789abcd", vector, signed, 0},
		{"нет hash", testToken, vector[:strings.Index(vector, "&hash=")], signed, 0},
		{"пустой hash", testToken, vector[:strings.Index(vector, "&hash=")] + "&hash=", signed, 0},
		{"пусто", testToken, "", signed, 0},
		{"мусор", testToken, "%zz;;", signed, 0},
		// С пустым токеном подпись может сделать кто угодно.
		{"токен не задан", "", initDataFor("", 11, signed), signed, 0},
		{"нет auth_date", testToken, signInitData(testToken, [][2]string{{"user", `{"id":11}`}}), signed, 0},
		{"нет user", testToken, signInitData(testToken, [][2]string{{"auth_date", "1700000000"}}), signed, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			id, ok := initDataUser(c.token, c.data, c.now)
			if ok != (c.id != 0) || id != c.id {
				t.Errorf("получили (%d, %v), ждали %d", id, ok, c.id)
			}
		})
	}
}

// newMiniApp — включённый мини-апп, база с человеком 11 и маршрутизатор.
func newMiniApp(t *testing.T, status string) (*gin.Engine, database.User) {
	t.Helper()
	newTestDB(t)
	t.Setenv("MINIAPP_HOST", "www.site.test")
	t.Setenv("SUBSCRIPTION_HOST", "www.site.test")
	t.Setenv("JWT_SECRET", probeBotSecret)
	t.Setenv("BOT_TOKEN", testToken)
	oldIP := ServerIP
	ServerIP = "192.0.2.2"
	t.Cleanup(func() { ServerIP = oldIP })

	user := seedProbeUser(t, 11, status)
	database.DB.Model(&user).Updates(map[string]any{"traffic_used": 5000, "traffic_limit": 9000})
	database.DB.Create(&database.TrafficDaily{UserID: user.ID, Day: service.CurrentMonth() + "-01", Upload: 100, Download: 1000})

	gin.SetMode(gin.TestMode)
	r := gin.New()
	RegisterMiniApp(r)
	return r, user
}

func miniPath(user database.User) string {
	return "/app/" + probe.Key([]byte(probeBotSecret), user.ID) + "/"
}

func miniRequest(r http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func miniJSON(t *testing.T, w *httptest.ResponseRecorder) miniAppData {
	t.Helper()
	var d miniAppData
	if err := json.Unmarshal(w.Body.Bytes(), &d); w.Code != http.StatusOK || err != nil {
		t.Fatalf("код %d, %v: %s", w.Code, err, w.Body)
	}
	return d
}

func TestMiniApp_DataForActiveUser(t *testing.T) {
	r, user := newMiniApp(t, "active")
	for i, ib := range []database.InboundConfig{
		{ID: 5, DisplayName: "Второй", Protocol: "vless", Enabled: true, SortOrder: 2},
		{ID: 6, DisplayName: "Первый", Protocol: "vless", Enabled: true, SortOrder: 1, ServerAddress: "192.0.2.1"},
		{ID: 7, DisplayName: "Скрытый", Protocol: "vless", Enabled: true, Hidden: true},
		{ID: 8, DisplayName: "Файлом", Protocol: "xdns", Enabled: true, XDNSEncryption: "x", XDNSDomain: "d.test"},
		{ID: 9, DisplayName: "Маска без входа", Protocol: "mask", Enabled: true, MaskInnerTag: "нет"},
		{ID: 10, DisplayName: "Выключенный", Protocol: "vless"},
	} {
		ib.Tag, ib.ListenPort = fmt.Sprint("t", i), 1000+i
		if err := database.DB.Create(&ib).Error; err != nil {
			t.Fatal(err)
		}
	}
	database.DB.Model(&database.InboundConfig{}).Where("id = 10").Update("enabled", false)

	w := miniRequest(r, "POST", miniPath(user)+"data", initDataFor(testToken, 11, time.Now()))
	d := miniJSON(t, w)
	if d.Note != "" || d.Month != 1100 || d.Used != 5000 || d.Limit != 9000 {
		t.Errorf("доступ: %+v", d)
	}
	if len(d.Servers) != 2 || d.Servers[0].Name != "Первый" || d.Servers[1].Name != "Второй" {
		t.Fatalf("серверы: %+v", d.Servers)
	}
	var first database.InboundConfig
	database.DB.First(&first, 6)
	link := service.GenerateLinkForInbound(first, user, ServerIP)
	qr, _ := qrcode.Encode(link, qrcode.Medium, 256)
	if d.Servers[0].Link != link || !bytes.Equal(d.Servers[0].QR, qr) {
		t.Errorf("ссылка %q, ждали %q", d.Servers[0].Link, link)
	}
	if d.Sub != "https://www.site.test/subscription/tok-probe" || len(d.SubQR) == 0 || d.Add != "#add=tok-probe" {
		t.Errorf("подписка %q, страница %q", d.Sub, d.Add)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("личные ссылки кэшируются: %q", cc)
	}
}

// Запас под белые списки: ссылка для Happ есть, пока включён вход xdns (скрытый
// тоже), ссылка звонков — пока на сервере лежит файл комнат.
func TestMiniApp_Whitelist(t *testing.T) {
	r, user := newMiniApp(t, "active")
	old := service.CallsSubPath
	t.Cleanup(func() { service.CallsSubPath = old })
	service.CallsSubPath = filepath.Join(t.TempDir(), "calls-sub.txt")
	get := func() miniAppData {
		return miniJSON(t, miniRequest(r, "POST", miniPath(user)+"data", initDataFor(testToken, 11, time.Now())))
	}
	if d := get(); d.WL != "" || d.WLAdd != "" || d.Calls != "" {
		t.Errorf("каналов нет, а ссылки выданы: %+v", d)
	}

	ib := database.InboundConfig{Tag: "x", ListenPort: 53, Protocol: "xdns", Enabled: true, Hidden: true}
	if err := database.DB.Create(&ib).Error; err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(service.CallsSubPath, []byte("olcrtc://mtslink?vp8channel@room#00$x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := get()
	if d.WL != "https://www.site.test/subscription/tok-probe?wl=1" || d.WLAdd != "#add=tok-probe&wl=1" || len(d.WLQR) == 0 {
		t.Errorf("белый список для Happ: %q, страница %q", d.WL, d.WLAdd)
	}
	if d.Calls != "https://www.site.test/subscription/tok-probe?wl=calls" || len(d.CallsQR) == 0 {
		t.Errorf("звонки: %q", d.Calls)
	}

	t.Setenv("SUBSCRIPTION_HOST", "")
	if d := get(); d.WL != "" || d.Calls != "" {
		t.Errorf("подписка из России не открывается, а ссылки выданы: %+v", d)
	}
}

// Пока подписка не открывается из России, страница её не предлагает.
func TestMiniApp_NoSubscriptionHost(t *testing.T) {
	r, user := newMiniApp(t, "active")
	t.Setenv("SUBSCRIPTION_HOST", "")
	t.Setenv("SERVER_DOMAIN", "api.test:8443")
	d := miniJSON(t, miniRequest(r, "POST", miniPath(user)+"data", initDataFor(testToken, 11, time.Now())))
	if d.Sub != "" || d.Add != "" || len(d.SubQR) != 0 {
		t.Errorf("подписка выдана: %+v", d)
	}
	if page := miniRequest(r, "GET", miniPath(user), "").Body.String(); strings.Contains(page, "api.test") {
		t.Error("страница раскрывает адрес API")
	}
}

func TestMiniApp_InactiveUserGetsReasonOnly(t *testing.T) {
	for status, reason := range map[string]string{"expired": "Лимит трафика", "banned": "заблокирован"} {
		t.Run(status, func(t *testing.T) {
			r, user := newMiniApp(t, status)
			database.DB.Create(&database.InboundConfig{ID: 5, Tag: "DE", DisplayName: "DE", Protocol: "vless", Enabled: true})
			w := miniRequest(r, "POST", miniPath(user)+"data", initDataFor(testToken, 11, time.Now()))
			d := miniJSON(t, w)
			if !strings.Contains(d.Note, reason) || d.Used != 5000 {
				t.Errorf("%+v", d)
			}
			for _, secret := range []string{"vless://", user.UUID, user.SubscriptionToken} {
				if strings.Contains(w.Body.String(), secret) {
					t.Errorf("в ответе %q: %s", secret, w.Body)
				}
			}
		})
	}
}

func TestMiniApp_DataNeedsOwnSignature(t *testing.T) {
	r, user := newMiniApp(t, "active")
	addUser(t, 12, "active")
	for name, body := range map[string]string{
		"пусто":          "",
		"чужая подпись":  initDataFor("987654321:OTHER_TOKEN_not_real_0123456789abcd", 11, time.Now()),
		"другой человек": initDataFor(testToken, 12, time.Now()),
		"устарела":       initDataFor(testToken, 11, time.Now().Add(-2*time.Hour)),
		"слишком длинно": initDataFor(testToken, 11, time.Now()) + "&x=" + strings.Repeat("a", 20<<10),
	} {
		w := miniRequest(r, "POST", miniPath(user)+"data", body)
		if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), user.UUID) {
			t.Errorf("%s: код %d, %s", name, w.Code, w.Body)
		}
	}
}

func TestMiniApp_PageGate(t *testing.T) {
	r, user := newMiniApp(t, "active")
	own := miniPath(user)
	check := func(name, path string, code int) {
		t.Helper()
		if w := miniRequest(r, "GET", path, ""); w.Code != code {
			t.Errorf("%s: код %d, ждали %d", name, w.Code, code)
		}
	}
	check("свой ключ", own, 200)
	check("чужой ключ", "/app/1-0000000000000000/", 404)
	check("нет такого человека", "/app/"+probe.Key([]byte(probeBotSecret), 999)+"/", 404)

	// Заблокированный видит страницу: причину показывает она.
	database.DB.Model(&user).Update("status", "banned")
	check("заблокированный", own, 200)

	t.Setenv("MINIAPP_HOST", "")
	check("выключен", own, 404)
	if w := miniRequest(r, "POST", own+"data", initDataFor(testToken, 11, time.Now())); w.Code != 404 {
		t.Errorf("выключен, а данные отдаёт: %d", w.Code)
	}
	t.Setenv("MINIAPP_HOST", "www.site.test")
	database.DB.Delete(&user)
	check("удалённый", own, 404)
}

// Страница открывается из России напрямую: чужие адреса ей недоступны, а
// адрес сайта-маскировки не должен рассказывать, что на нём.
func TestMiniApp_PageIsSelfContained(t *testing.T) {
	r, user := newMiniApp(t, "active")
	w := miniRequest(r, "GET", miniPath(user), "")
	for _, bad := range []string{"vpn", "telegram.org/js", "<script src", "<link", "@import"} {
		if strings.Contains(strings.ToLower(w.Body.String()), bad) {
			t.Errorf("страница содержит %q", bad)
		}
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.HasPrefix(csp, "default-src 'none'") {
		t.Errorf("CSP %q", csp)
	}
	if !strings.Contains(w.Body.String(), `"https://www.site.test/subscription/"`) {
		t.Error("страница не знает адреса подписки: Happ открывать нечем")
	}
}

func TestMiniApp_ButtonInReplies(t *testing.T) {
	for _, c := range []struct {
		host, status string
		want         bool
	}{
		{" https://WWW.site.test/ ", "active", true}, // адрес со схемой сломал бы всё сообщение
		{"", "active", false},
		{"www.site.test", "banned", false},
	} {
		t.Run(c.host+c.status, func(t *testing.T) {
			_, user := newMiniApp(t, c.status)
			t.Setenv("MINIAPP_HOST", c.host)
			database.DB.Create(&database.InboundConfig{Tag: "DE", DisplayName: "DE", Protocol: "vless", Enabled: true})
			f := newFakeAPI(t)
			b := newTestBot(t, f)
			registerHandlers(b)

			b.ProcessUpdate(textUpdate(11, "🔑 Подключиться"))
			b.ProcessUpdate(textUpdate(11, "📊 Статус"))
			b.ProcessUpdate(callbackUpdate(11, "status_refresh"))
			sent := append(f.params("sendMessage"), f.params("editMessageText")...)
			if len(sent) != 3 {
				t.Fatalf("сообщений %d, ждали 3", len(sent))
			}
			button := `"web_app":{"url":"https://www.site.test` + miniPath(user) + `"}`
			for i, p := range sent {
				want := c.want && i > 0 // под «Подключиться» кнопки нет: мини-апп живёт в «Меню»
				if got := strings.Contains(markup(p), button); got != want {
					t.Errorf("сообщение %d: кнопка %v, ждали %v: %s", i, got, want, markup(p))
				}
			}
		})
	}
}

// Без секрета сервер не примет ни один ключ: кнопка вела бы на 404.
func TestMiniApp_NoButtonWithShortSecret(t *testing.T) {
	_, user := newMiniApp(t, "active")
	t.Setenv("JWT_SECRET", "short")
	if u := miniAppURL(user); u != "" {
		t.Errorf("адрес выдан: %s", u)
	}
}

// menuButtons — последняя кнопка «Меню», поставленная каждому чату: адрес
// мини-аппа или тип кнопки.
func menuButtons(f *fakeAPI) map[string]string {
	out := map[string]string{}
	for _, p := range f.params("setChatMenuButton") {
		mb := p["menu_button"].(map[string]any)
		v := fmt.Sprint(mb["type"])
		if app, ok := mb["web_app"].(map[string]any); ok && v == "web_app" {
			v = fmt.Sprint(app["url"])
		}
		out[fmt.Sprint(p["chat_id"])] = v
	}
	return out
}

func sameMenu(t *testing.T, got, want map[string]string) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("кнопки «Меню» %v, ждали %v", got, want)
	}
}

// При старте бота «Меню» открывает мини-апп тем, у кого есть доступ. Остальным, а
// после выключения мини-аппа всем, возвращается список команд.
func TestMenuButton_SyncOnStart(t *testing.T) {
	_, user := newMiniApp(t, "active")
	addUser(t, 12, "banned")
	addUser(t, 13, "active")
	database.DB.Where("telegram_id = 13").Delete(&database.User{})
	addUser(t, 14, "expired") // удалён, затем одобрен заново под другим именем
	database.DB.Where("telegram_id = 14").Delete(&database.User{})
	addUser(t, 14, "active")
	addUser(t, 0, "active") // заведён в панели, Telegram не привязан
	var again database.User
	database.DB.Where("telegram_id = 14").First(&again)

	f := newFakeAPI(t)
	b := newTestBot(t, f)
	syncMenuButtons(b)
	sameMenu(t, menuButtons(f), map[string]string{
		"11": "https://www.site.test" + miniPath(user),
		"12": "default",
		"13": "default",
		"14": "https://www.site.test" + miniPath(again),
	})

	t.Setenv("MINIAPP_HOST", "")
	syncMenuButtons(b)
	sameMenu(t, menuButtons(f), map[string]string{"11": "default", "12": "default", "13": "default", "14": "default"})
}

// /start чинит кнопку сразу: доступ вернули или закрыли из панели без перезапуска бота.
func TestMenuButton_StartRefreshes(t *testing.T) {
	_, user := newMiniApp(t, "active")
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)

	b.ProcessUpdate(textUpdate(11, "/start"))
	b.ProcessUpdate(textUpdate(99, "/start")) // не зарегистрирован
	sameMenu(t, menuButtons(f), map[string]string{"11": "https://www.site.test" + miniPath(user)})

	database.DB.Model(&user).Update("status", "banned")
	b.ProcessUpdate(textUpdate(11, "/start"))
	sameMenu(t, menuButtons(f), map[string]string{"11": "default"})
}

func TestMenuButton_ApprovedUserGetsMiniApp(t *testing.T) {
	newMiniApp(t, "active")
	setAdmin(t, 1)
	stubApply(t)
	f := newFakeAPI(t)
	b := newTestBot(t, f)
	registerHandlers(b)
	b.ProcessUpdate(callbackUpdate(1, "approve|777"))
	eventually(t, func() bool { return strings.HasPrefix(menuButtons(f)["777"], "https://www.site.test/app/") })
}

// Кнопка — удобство: отказ Telegram не должен оставить человека без ответа.
func TestMenuButton_FailureDoesNotBreakStart(t *testing.T) {
	newMiniApp(t, "active")
	captureLog(t)
	f := newFakeAPI(t)
	f.on("setChatMenuButton", func(map[string]any) (int, string) {
		return 400, `{"ok":false,"error_code":400,"description":"Bad Request: BUTTON_URL_INVALID"}`
	})
	b := newTestBot(t, f)
	registerHandlers(b)
	b.ProcessUpdate(textUpdate(11, "/start"))
	if got := f.texts(11); len(got) != 1 || !strings.Contains(got[0], "Выберите действие") {
		t.Errorf("ответ на /start: %q", got)
	}
}
