package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"vpnbot/database"
	"vpnbot/service"
	"vpnbot/service/dispatcher"
	"vpnbot/service/probe"
)

const (
	appDevA = "device-aaaaaaaaaaaa"
	appDevB = "device-bbbbbbbbbbbb"
)

var appPaths = [][2]string{
	{"POST", "/app/v1/login"}, {"GET", "/app/v1/config"}, {"POST", "/app/v1/report"},
	{"POST", "/app/v1/code"}, {"POST", "/app/v1/logout"}, {"POST", "/app/v1/log"},
}

// newAppEnv — включённые зонд и раздел приложения, один активный пользователь,
// один профиль vless.
func newAppEnv(t *testing.T) (*gin.Engine, database.User) {
	t.Helper()
	r, user := newProbeEnv(t)
	t.Setenv("APP_HOSTS", "https://www.site.test")
	t.Setenv("SUPPORT_URL", "https://t.me/support")
	t.Setenv("SERVER_IP", "192.0.2.10")
	if err := database.DB.AutoMigrate(&database.AppDevice{}, &database.AppLoginCode{}, &database.AppLog{}, &database.AppRelease{}); err != nil {
		t.Fatal(err)
	}
	database.DB.Create(&database.InboundConfig{Tag: "DE-TCP", DisplayName: "DE-TCP", Protocol: "vless", ListenPort: 2051,
		SNI: "site.test", TLSType: "reality", RealityPublicKey: "pub", Enabled: true, SortOrder: 1})
	// Счётчики общие на процесс: каждому тесту — свои.
	appLoginFails = dispatcher.NewFailCap(appLoginMaxFails, time.Minute)
	appLogCap = dispatcher.NewKeyCap(appPerHour, time.Hour)
	appCodeCap = dispatcher.NewKeyCap(appPerHour, time.Hour)
	appRestoreCap = dispatcher.NewKeyCap(appPerHour, time.Hour)
	RegisterApp(r)
	return r, user
}

func appDo(r *gin.Engine, method, path, key, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func appJSONBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("ответ не JSON: %d %q", w.Code, w.Body.String())
	}
	return body
}

func appErrorIs(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if w.Code != status || appJSONBody(t, w)["error"] != code {
		t.Errorf("ответ %d %s; ждали %d и ошибку %q", w.Code, w.Body.String(), status, code)
	}
}

func appLoginBody(code, deviceID string) string {
	return fmt.Sprintf(`{"code":%q,"device_id":%q,"model":"Pixel 8","app_version":"1.0.0"}`, code, deviceID)
}

// appSignIn — код, как его выдаёт бот, и вход с ним; возвращает ключ устройства.
func appSignIn(t *testing.T, r *gin.Engine, userID uint, deviceID string) string {
	t.Helper()
	code, err := dispatcher.IssueCode(database.DB, []byte(probeTestSecret), userID, dispatcher.CodeTTLBot, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	w := appDo(r, "POST", "/app/v1/login", "", appLoginBody(dispatcher.FormatCode(code), deviceID))
	key, _ := appJSONBody(t, w)["device_key"].(string)
	if w.Code != http.StatusOK || len(key) != 43 {
		t.Fatalf("вход: %d %s", w.Code, w.Body.String())
	}
	return key
}

const appReportBody = `{"run_id":"run-app-0001","taken_at":0,"operator":"МТС","net_type":"cellular","source":"page",
	"app_version":"1.0.0","trigger":"connect","results":[
	{"id":"path:DE-TCP","mode":"bytes","kind":"path","ok":true,"bytes":262144,"ms":700}]}`

// Пока владелец не задал APP_HOSTS, раздела как будто нет.
func TestApp_DisabledIs404(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)
	check := func(why string) {
		t.Helper()
		for _, p := range appPaths {
			w := appDo(r, p[0], p[1], key, appLoginBody("K7QM-2XRD", appDevA))
			if w.Code != http.StatusNotFound || w.Body.String() != "Not found" {
				t.Errorf("%s, %s %s: %d %q; ждали 404 Not found", why, p[0], p[1], w.Code, w.Body.String())
			}
		}
	}
	t.Setenv("APP_HOSTS", "")
	check("нет APP_HOSTS")
	t.Setenv("APP_HOSTS", "https://www.site.test")
	t.Setenv("JWT_SECRET", "short")
	check("короткий секрет")
}

func TestApp_LoginConfigReportFlow(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)

	w := appDo(r, "GET", "/app/v1/config", key, "")
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("настройки: %d %s, Cache-Control %q", w.Code, w.Body.String(), w.Header().Get("Cache-Control"))
	}
	var cfg dispatcher.Config
	if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Links) != 1 || !strings.HasPrefix(cfg.Links[0], "vless://"+user.UUID+"@192.0.2.10:2051") {
		t.Errorf("ссылки: %q", cfg.Links)
	}
	if cfg.Account.Status != "active" || cfg.Account.Devices != 1 {
		t.Errorf("учётная запись: %+v", cfg.Account)
	}
	if len(cfg.Hosts) != 1 || cfg.Hosts[0] != "https://www.site.test" || cfg.SupportURL != "https://t.me/support" {
		t.Errorf("адреса %v, поддержка %q", cfg.Hosts, cfg.SupportURL)
	}
	if len(cfg.Probe.Targets) == 0 || cfg.Probe.PathURL != "https://www.site.test/check/blob.bin" || cfg.Probe.MinBytes != probe.MinBytes {
		t.Errorf("пробы: %+v", cfg.Probe)
	}

	w = appDo(r, "POST", "/app/v1/report", key, appReportBody)
	if w.Code != http.StatusOK || appJSONBody(t, w)["saved"] != float64(1) {
		t.Fatalf("отчёт: %d %s", w.Code, w.Body.String())
	}
	var row database.ProbeResult
	if err := database.DB.First(&row).Error; err != nil {
		t.Fatal(err)
	}
	// Источник ставит сервер: в теле стояло "page".
	if row.Source != "app" || row.UserID != user.ID || row.Kind != probe.KindPath || !row.OK || row.Trigger != "connect" || row.AppVersion != "1.0.0" {
		t.Errorf("строка замера: %+v", row)
	}
	// Повтор того же прогона — не ошибка.
	if w := appDo(r, "POST", "/app/v1/report", key, appReportBody); w.Code != http.StatusOK || appJSONBody(t, w)["saved"] != float64(0) {
		t.Errorf("повтор отчёта: %d %s", w.Code, w.Body.String())
	}
}

func TestApp_LoginBadCode(t *testing.T) {
	r, user := newAppEnv(t)
	good, err := dispatcher.IssueCode(database.DB, []byte(probeTestSecret), user.ID, dispatcher.CodeTTLBot, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	for i := 1; i <= appLoginMaxFails; i++ {
		appErrorIs(t, appDo(r, "POST", "/app/v1/login", "", appLoginBody("AAAA-AAAA", appDevA)), http.StatusUnauthorized, "bad_code")
	}
	// Предел общий на весь сервис: ждёт и тот, у кого код верный.
	appErrorIs(t, appDo(r, "POST", "/app/v1/login", "", appLoginBody("AAAA-AAAA", appDevA)), http.StatusTooManyRequests, "try_later")
	appErrorIs(t, appDo(r, "POST", "/app/v1/login", "", appLoginBody(good, appDevA)), http.StatusTooManyRequests, "try_later")

	// Отказ по пределу код не тратит.
	appLoginFails = dispatcher.NewFailCap(appLoginMaxFails, time.Minute)
	if w := appDo(r, "POST", "/app/v1/login", "", appLoginBody(good, appDevA)); w.Code != http.StatusOK {
		t.Errorf("верный код после паузы: %d %s", w.Code, w.Body.String())
	}
	// Использованный код — такая же неудача, как неверный.
	appErrorIs(t, appDo(r, "POST", "/app/v1/login", "", appLoginBody(good, appDevB)), http.StatusUnauthorized, "bad_code")
}

func TestApp_RestoreWithoutCode(t *testing.T) {
	r, user := newAppEnv(t)
	oldKey := appSignIn(t, r, user.ID, appDevA)

	w := appDo(r, "POST", "/app/v1/login", "", `{"device_id":"`+appDevA+`","model":"Pixel 8","app_version":"1.0.1"}`)
	newKey, _ := appJSONBody(t, w)["device_key"].(string)
	if w.Code != http.StatusOK || len(newKey) != 43 || newKey == oldKey {
		t.Fatalf("возврат по отпечатку: %d %s", w.Code, w.Body.String())
	}
	appErrorIs(t, appDo(r, "GET", "/app/v1/config", oldKey, ""), http.StatusUnauthorized, "no_device")
	if w := appDo(r, "GET", "/app/v1/config", newKey, ""); w.Code != http.StatusOK {
		t.Errorf("настройки с новым ключом: %d", w.Code)
	}

	appErrorIs(t, appDo(r, "POST", "/app/v1/login", "", `{"device_id":"`+appDevB+`"}`), http.StatusUnauthorized, "bad_code")
}

func TestApp_ConfigNeedsKey(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)

	req := func(header string) *httptest.ResponseRecorder {
		rq := httptest.NewRequest("GET", "/app/v1/config", nil)
		if header != "" {
			rq.Header.Set("Authorization", header)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, rq)
		return w
	}
	for name, header := range map[string]string{
		"без заголовка": "", "мусор": "Bearer не-ключ", "другая схема": "Basic " + key, "ключ без схемы": key, "пустой ключ": "Bearer ",
	} {
		t.Run(name, func(t *testing.T) { appErrorIs(t, req(header), http.StatusUnauthorized, "no_device") })
	}
	for _, p := range appPaths[1:] {
		appErrorIs(t, appDo(r, p[0], p[1], "", "{}"), http.StatusUnauthorized, "no_device")
	}

	database.DB.Model(&database.AppDevice{}).Where("1 = 1").Update("revoked_at", time.Now().UTC())
	appErrorIs(t, req("Bearer "+key), http.StatusUnauthorized, "no_device")
}

// Review Focus 4: ключ устройства заблокированного человека ничего не выдаёт.
func TestApp_InactiveUser(t *testing.T) {
	for _, status := range []string{"banned", "expired"} {
		t.Run(status, func(t *testing.T) {
			r, user := newAppEnv(t)
			key := appSignIn(t, r, user.ID, appDevA)
			database.DB.Model(&user).Update("status", status)

			w := appDo(r, "GET", "/app/v1/config", key, "")
			appErrorIs(t, w, http.StatusForbidden, "inactive")
			if appJSONBody(t, w)["status"] != status {
				t.Errorf("в ответе нет статуса: %s", w.Body.String())
			}
			if strings.Contains(w.Body.String(), "vless://") || strings.Contains(w.Body.String(), "links") {
				t.Errorf("заблокированному выданы ссылки: %s", w.Body.String())
			}
			appErrorIs(t, appDo(r, "POST", "/app/v1/report", key, appReportBody), http.StatusForbidden, "inactive")
			appErrorIs(t, appDo(r, "POST", "/app/v1/code", key, ""), http.StatusForbidden, "inactive")

			var rows, codes int64
			database.DB.Model(&database.ProbeResult{}).Count(&rows)
			database.DB.Model(&database.AppLoginCode{}).Where("used_at IS NULL").Count(&codes)
			if rows != 0 || codes != 0 {
				t.Errorf("заблокированный оставил замеров %d и кодов %d", rows, codes)
			}
			// Выйти можно всегда.
			if w := appDo(r, "POST", "/app/v1/logout", key, ""); w.Code != http.StatusOK {
				t.Errorf("выход: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// Review Focus 5: негодное тело — 400, а не 500.
func TestApp_BadBodies(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)
	big := strings.Repeat("a", 40<<10)

	for name, body := range map[string]string{
		"не JSON":             "{oops",
		"пусто":               "",
		"40 КБ":               `{"code":"K7QM-2XRD","device_id":"` + appDevB + `","model":"` + big + `"}`,
		"device_id из 5":      appLoginBody("K7QM-2XRD", "short"),
		"нет device_id":       `{"code":"K7QM-2XRD"}`,
		"device_id не строка": `{"code":"K7QM-2XRD","device_id":12345678901234567890}`,
	} {
		w := appDo(r, "POST", "/app/v1/login", "", body)
		if w.Code != http.StatusBadRequest || appJSONBody(t, w)["error"] != "bad_request" {
			t.Errorf("вход, %s: %d %s; ждали 400 bad_request", name, w.Code, w.Body.String())
		}
	}
	// Негодный запрос — не попытка подбора: в предел неудач он не идёт.
	if appLoginFails.Blocked(time.Now()) {
		t.Error("негодные тела закрыли вход")
	}

	for name, body := range map[string]string{
		"не JSON":      "{oops",
		"негодный":     `{"run_id":"x","results":[]}`,
		"больше 32 КБ": `{"run_id":"run-00000002","operator":"` + big + `","results":[{"id":"a","mode":"reach"}]}`,
	} {
		w := appDo(r, "POST", "/app/v1/report", key, body)
		if w.Code != http.StatusBadRequest || appJSONBody(t, w)["error"] != "bad_request" {
			t.Errorf("отчёт, %s: %d %s; ждали 400 bad_request", name, w.Code, w.Body.String())
		}
	}
	var rows int64
	database.DB.Model(&database.ProbeResult{}).Count(&rows)
	if rows != 0 {
		t.Errorf("негодные отчёты оставили строк: %d", rows)
	}
}

func TestApp_ReportRateLimit(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)
	body := func(i int) string {
		return fmt.Sprintf(`{"run_id":"run-%08d","results":[{"id":"path:DE-TCP","mode":"bytes","kind":"path","bytes":262144}]}`, i)
	}
	for i := 1; i <= probe.MaxRunsPerHour; i++ {
		if w := appDo(r, "POST", "/app/v1/report", key, body(i)); w.Code != http.StatusOK {
			t.Fatalf("прогон %d: %d", i, w.Code)
		}
	}
	appErrorIs(t, appDo(r, "POST", "/app/v1/report", key, body(999)), http.StatusTooManyRequests, "try_later")
}

func TestApp_CodeForAnotherDevice(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)

	w := appDo(r, "POST", "/app/v1/code", key, "")
	body := appJSONBody(t, w)
	code, _ := body["code"].(string)
	if w.Code != http.StatusOK || !regexp.MustCompile(`^[A-Z2-9]{4}-[A-Z2-9]{4}$`).MatchString(code) || body["expires_in"] != float64(900) {
		t.Fatalf("код для другого устройства: %d %s", w.Code, w.Body.String())
	}

	w = appDo(r, "POST", "/app/v1/login", "", appLoginBody(code, appDevB))
	second, _ := appJSONBody(t, w)["device_key"].(string)
	if w.Code != http.StatusOK || second == "" || second == key {
		t.Fatalf("вход второго устройства: %d %s", w.Code, w.Body.String())
	}
	var cfg dispatcher.Config
	if err := json.Unmarshal(appDo(r, "GET", "/app/v1/config", second, "").Body.Bytes(), &cfg); err != nil || cfg.Account.Devices != 2 {
		t.Errorf("устройств %d, %v; ждали 2", cfg.Account.Devices, err)
	}
	// Первое устройство осталось в записи.
	if w := appDo(r, "GET", "/app/v1/config", key, ""); w.Code != http.StatusOK {
		t.Errorf("первое устройство: %d", w.Code)
	}
}

func TestApp_LogoutKillsKey(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)

	if w := appDo(r, "POST", "/app/v1/logout", key, ""); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatalf("выход: %d %s", w.Code, w.Body.String())
	}
	appErrorIs(t, appDo(r, "GET", "/app/v1/config", key, ""), http.StatusUnauthorized, "no_device")
	// После выхода отпечаток запись не возвращает: нужен новый код.
	appErrorIs(t, appDo(r, "POST", "/app/v1/login", "", `{"device_id":"`+appDevA+`"}`), http.StatusUnauthorized, "bad_code")
}

// Ядро приложения — Xray: из подписки ему годятся только ссылки vless.
func TestApp_LinksAreVlessOnly(t *testing.T) {
	r, user := newAppEnv(t)
	vless := func(tag string, port int) database.InboundConfig {
		return database.InboundConfig{Tag: tag, DisplayName: tag, Protocol: "vless", ListenPort: port, SNI: "site.test",
			TLSType: "reality", RealityPublicKey: "pub", Enabled: true, SortOrder: port}
	}
	ru := vless("RU", 2061)
	ru.ExitOutbound = "direct"
	hidden := vless("DE-H2", 2062)
	hidden.Hidden = true
	for _, ib := range []database.InboundConfig{
		ru, hidden,
		{Tag: "DE-STLS", Protocol: "shadowtls", ListenPort: 2063, InnerMethod: "2022-blake3-aes-128-gcm", InnerPassword: "p",
			ShadowTLSVersion: 3, CoverDomain: "cover.test", ShadowTLSPassword: "s", Enabled: true, SortOrder: 2063},
		{Tag: "DE-HY2", DisplayName: "DE-HY2", Protocol: "hysteria2", ListenPort: 2064, Enabled: true, SortOrder: 2064},
		{Tag: "XDNS", Protocol: "xdns", ListenPort: 53, Enabled: true, SortOrder: 2065},
	} {
		ib := ib
		if err := database.DB.Create(&ib).Error; err != nil {
			t.Fatal(err)
		}
	}
	off := vless("DE-OFF", 2066)
	database.DB.Create(&off)
	database.DB.Model(&off).Update("enabled", false) // GORM не пишет false при создании: у поля есть значение по умолчанию

	var cfg dispatcher.Config
	w := appDo(r, "GET", "/app/v1/config", appSignIn(t, r, user.ID, appDevA), "")
	if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Links) != 1 || !strings.Contains(cfg.Links[0], ":2051?") {
		t.Fatalf("ссылки: %q; ждали одну, профиля DE-TCP", cfg.Links)
	}
}

// Комнаты звонков идут отдельным полем: links приложение целиком отдаёт в разбор ссылок Xray.
func TestApp_CallsInConfig(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)
	old := service.CallsSubPath
	t.Cleanup(func() { service.CallsSubPath = old })
	service.CallsSubPath = filepath.Join(t.TempDir(), "calls-sub.txt")

	w := appDo(r, "GET", "/app/v1/config", key, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"calls":[]`) {
		t.Errorf("файла нет, ждали 200 и \"calls\":[]: %d %s", w.Code, w.Body.String())
	}

	body := "#name: Звонки\r\n\r\nolcrtc://mtslink?vp8channel@https://room.test/j/1/2#00ff$МТС Линк\r\n##name: Первый\r\nolcrtc://salutejazz?datachannel@code:pass#11ee\r\n"
	if err := os.WriteFile(service.CallsSubPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	got := appJSONBody(t, appDo(r, "GET", "/app/v1/config", key, ""))
	want := []any{"olcrtc://mtslink?vp8channel@https://room.test/j/1/2#00ff$МТС Линк", "olcrtc://salutejazz?datachannel@code:pass#11ee"}
	if !reflect.DeepEqual(got["calls"], want) {
		t.Errorf("calls = %v, ждали %v", got["calls"], want)
	}
	if links, _ := got["links"].([]any); len(links) != 1 || !strings.HasPrefix(links[0].(string), "vless://") {
		t.Errorf("links изменились: %v", got["links"])
	}

	database.DB.Model(&user).Update("status", "banned")
	if w := appDo(r, "GET", "/app/v1/config", key, ""); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "olcrtc://") {
		t.Errorf("заблокированному ждали 403 без комнат: %d %s", w.Code, w.Body.String())
	}
}

func TestApp_LogKeepsLastFive(t *testing.T) {
	r, user := newAppEnv(t)
	keyA, keyB := appSignIn(t, r, user.ID, appDevA), appSignIn(t, r, user.ID, appDevB)

	if w := appDo(r, "POST", "/app/v1/log", keyB, "журнал второго устройства"); w.Code != http.StatusOK {
		t.Fatalf("журнал: %d %s", w.Code, w.Body.String())
	}
	for i := 1; i <= 7; i++ {
		if i%appPerHour == 0 {
			appLogCap = dispatcher.NewKeyCap(appPerHour, time.Hour) // как будто прошёл час: предел в час — отдельный тест
		}
		if w := appDo(r, "POST", "/app/v1/log", keyA, fmt.Sprintf("журнал %d", i)); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "{}" {
			t.Fatalf("журнал %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	var devA database.AppDevice
	database.DB.Where("fingerprint = ?", appDevA).First(&devA)
	var logs []database.AppLog
	database.DB.Where("device_id = ?", devA.ID).Order("id").Find(&logs)
	if len(logs) != 5 || logs[0].Body != "журнал 3" || logs[4].Body != "журнал 7" || logs[4].UserID != user.ID || logs[4].ReceivedAt.IsZero() {
		t.Fatalf("журналов %d: %+v", len(logs), logs)
	}
	var total int64
	database.DB.Model(&database.AppLog{}).Count(&total)
	if total != 6 {
		t.Errorf("всего журналов %d, ждали 6: чужой журнал не должен пропасть", total)
	}

	appLogCap = dispatcher.NewKeyCap(appPerHour, time.Hour)
	for name, body := range map[string]string{"пустой": "", "из пробелов": " \n\t ", "300 КБ": strings.Repeat("ж", 150<<10)} {
		w := appDo(r, "POST", "/app/v1/log", keyA, body)
		if w.Code != http.StatusBadRequest || appJSONBody(t, w)["error"] != "bad_request" {
			t.Errorf("журнал %s: %d %s; ждали 400 bad_request", name, w.Code, w.Body.String())
		}
	}
	database.DB.Model(&database.AppLog{}).Count(&total)
	if total != 6 {
		t.Errorf("негодные журналы изменили таблицу: строк %d", total)
	}
}

// Адреса, которые пишут в базу, держат предел в час: частая запись мешает
// учёту трафика (он пишет в ту же базу и свою запись не повторяет).
func TestApp_LogRateLimit(t *testing.T) {
	r, user := newAppEnv(t)
	keyA, keyB := appSignIn(t, r, user.ID, appDevA), appSignIn(t, r, user.ID, appDevB)
	database.DB.Model(&user).Update("status", "banned") // журнал принимается и от заблокированного

	// Предел считается на человека, а не на устройство.
	for i := 1; i <= appPerHour; i++ {
		key := keyA
		if i%2 == 0 {
			key = keyB
		}
		if w := appDo(r, "POST", "/app/v1/log", key, fmt.Sprintf("журнал %d", i)); w.Code != http.StatusOK {
			t.Fatalf("журнал %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	appErrorIs(t, appDo(r, "POST", "/app/v1/log", keyA, "лишний"), http.StatusTooManyRequests, "try_later")
	appErrorIs(t, appDo(r, "POST", "/app/v1/log", keyB, "лишний"), http.StatusTooManyRequests, "try_later")
	var total int64
	database.DB.Model(&database.AppLog{}).Count(&total)
	if total != appPerHour {
		t.Errorf("журналов в базе %d, ждали %d", total, appPerHour)
	}
	// Негодный журнал в предел не идёт.
	appLogCap = dispatcher.NewKeyCap(appPerHour, time.Hour)
	for i := 0; i < appPerHour+2; i++ {
		appErrorIs(t, appDo(r, "POST", "/app/v1/log", keyA, ""), http.StatusBadRequest, "bad_request")
	}
	if w := appDo(r, "POST", "/app/v1/log", keyA, "годный"); w.Code != http.StatusOK {
		t.Errorf("годный журнал после негодных: %d", w.Code)
	}
}

func TestApp_CodeRateLimit(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)
	for i := 1; i <= appPerHour; i++ {
		if w := appDo(r, "POST", "/app/v1/code", key, ""); w.Code != http.StatusOK {
			t.Fatalf("код %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	appErrorIs(t, appDo(r, "POST", "/app/v1/code", key, ""), http.StatusTooManyRequests, "try_later")
	var live int64
	database.DB.Model(&database.AppLoginCode{}).Where("used_at IS NULL").Count(&live)
	if live != appPerHour {
		t.Errorf("живых кодов %d, ждали %d", live, appPerHour)
	}
}

// Возврат по отпечатку пишет в базу без кода и без ключа: ему тоже нужен предел.
func TestApp_RestoreRateLimit(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)
	body := `{"device_id":"` + appDevA + `"}`
	for i := 1; i <= appPerHour; i++ {
		w := appDo(r, "POST", "/app/v1/login", "", body)
		if key, _ = appJSONBody(t, w)["device_key"].(string); w.Code != http.StatusOK || key == "" {
			t.Fatalf("возврат %d: %d %s", i, w.Code, w.Body.String())
		}
	}
	appErrorIs(t, appDo(r, "POST", "/app/v1/login", "", body), http.StatusTooManyRequests, "try_later")
	// Отказ ключ не меняет: последний выданный работает.
	if w := appDo(r, "GET", "/app/v1/config", key, ""); w.Code != http.StatusOK {
		t.Errorf("последний ключ после отказа: %d", w.Code)
	}
	// Отказ по этому пределу — не попытка подбора, и вход по коду он не закрывает.
	if appLoginFails.Blocked(time.Now()) {
		t.Error("предел возврата закрыл вход всем")
	}
	appSignIn(t, r, user.ID, appDevA)
}

// Сбой базы — это 500. Пустой список ссылок с кодом 200 приложение приняло бы
// за правду и стёрло рабочие пути, а 401 — за выход из учётной записи.
func TestApp_DBFailureIs500(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)

	if err := database.DB.Migrator().DropTable(&database.InboundConfig{}); err != nil {
		t.Fatal(err)
	}
	w := appDo(r, "GET", "/app/v1/config", key, "")
	appErrorIs(t, w, http.StatusInternalServerError, "internal")
	if strings.Contains(w.Body.String(), "links") {
		t.Errorf("при сбое базы выдан список ссылок: %s", w.Body.String())
	}

	if err := database.DB.Migrator().DropTable(&database.AppDevice{}); err != nil {
		t.Fatal(err)
	}
	for _, p := range appPaths[1:] {
		appErrorIs(t, appDo(r, p[0], p[1], key, "{}"), http.StatusInternalServerError, "internal")
	}
}

// Номер последней версии приложения берётся из файла, который админ прислал боту:
// по нему приложение говорит человеку, что вышла новая версия.
func TestApp_UpdateVersionInConfig(t *testing.T) {
	r, user := newAppEnv(t)
	key := appSignIn(t, r, user.ID, appDevA)

	got := appJSONBody(t, appDo(r, "GET", "/app/v1/config", key, ""))
	if upd, _ := got["update"].(map[string]any); upd == nil || upd["version"] != "" {
		t.Fatalf("файла нет, ждали пустой update.version: %v", got["update"])
	}

	database.DB.Create(&database.AppRelease{FileID: "F1", FileName: "MRVPN_0.1.1_arm64-v8a.apk", Version: "0.1.1"})
	database.DB.Create(&database.AppRelease{FileID: "F2", FileName: "MRVPN_0.1.2_arm64-v8a.apk", Version: "0.1.2"})
	got = appJSONBody(t, appDo(r, "GET", "/app/v1/config", key, ""))
	if upd, _ := got["update"].(map[string]any); upd == nil || upd["version"] != "0.1.2" {
		t.Errorf("update = %v, ждали версию 0.1.2", got["update"])
	}
}
