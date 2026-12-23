package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"vpnbot/api/middleware"
	"vpnbot/database"
	"vpnbot/service/probe"
)

const probeTestSecret = "0123456789abcdef0123456789abcdef"

// newProbeEnv — включённый зонд, пустая база с одним активным пользователем и
// маршрутизатор только с маршрутами зонда.
func newProbeEnv(t *testing.T) (*gin.Engine, database.User) {
	t.Helper()
	t.Setenv("JWT_SECRET", probeTestSecret)
	t.Setenv("PROBE_HOST", "www.site.test")
	t.Setenv("PROBE_ENTRY_HOSTS", "")
	t.Setenv("PROBE_TUNNEL_URL", "")
	t.Setenv("PROBE_TARGETS_PATH", "")

	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.User{}, &database.InboundConfig{}, &database.ProbeResult{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	old := database.DB
	database.DB = db
	t.Cleanup(func() {
		database.DB = old
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	user := database.User{UUID: "uuid-1", Username: "user_1", Status: "active", SubscriptionToken: "tok-1"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(middleware.CORS())
	RegisterProbe(r)
	r.GET("/api/probes", GetProbes())
	return r, user
}

func probeDo(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

const probeReportBody = `{"run_id":"run-00000001","taken_at":0,"operator":"МТС","net_type":"cellular","results":[
	{"id":"entry:www.site.test:443","mode":"bytes","kind":"entry","ok":true,"bytes":262144,"ms":900},
	{"id":"ru:ya.ru","mode":"reach","kind":"control_ru","ok":true,"ms":120}]}`

// Пока владелец не задал PROBE_HOST, раздела как будто нет.
func TestProbe_DisabledWithoutHost(t *testing.T) {
	r, user := newProbeEnv(t)
	t.Setenv("PROBE_HOST", "")
	key := probe.Key([]byte(probeTestSecret), user.ID)
	for _, c := range [][2]string{
		{"GET", "/check/" + key + "/"},
		{"GET", "/check/" + key + "/sw.js"},
		{"GET", "/check/" + key + "/targets"},
		{"POST", "/check/" + key + "/report"},
		{"GET", "/check/blob.bin"},
	} {
		if w := probeDo(r, c[0], c[1], probeReportBody); w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d, ждали 404", c[0], c[1], w.Code)
		}
	}
}

// Страницу видит только тот, кому бот выдал ссылку, и только пока он активен.
func TestProbe_KeyAndUser(t *testing.T) {
	r, user := newProbeEnv(t)
	secret := []byte(probeTestSecret)
	key := probe.Key(secret, user.ID)

	w := probeDo(r, "GET", "/check/"+key+"/", "")
	if w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("страница: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	if !strings.Contains(w.Body.String(), "Проверка связи") {
		t.Error("в ответе нет страницы")
	}
	// Ключ стоит в адресе страницы: контрольным сайтам его показывать нельзя.
	if got := w.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, ждали no-referrer", got)
	}
	if w := probeDo(r, "GET", "/check/"+key+"/sw.js", ""); w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
		t.Errorf("service worker: %d %q", w.Code, w.Header().Get("Content-Type"))
	}

	stranger := probe.Key(secret, user.ID+100)
	forged := fmt.Sprintf("%d-%s", user.ID, strings.Repeat("0", 16))
	for name, k := range map[string]string{"нет такого пользователя": stranger, "подделанная подпись": forged, "мусор": "abc"} {
		for _, path := range []string{"/", "/targets", "/sw.js"} {
			if w := probeDo(r, "GET", "/check/"+k+path, ""); w.Code != http.StatusNotFound {
				t.Errorf("%s, %s: %d, ждали 404", name, path, w.Code)
			}
		}
		if w := probeDo(r, "POST", "/check/"+k+"/report", probeReportBody); w.Code != http.StatusNotFound {
			t.Errorf("%s, отчёт: %d, ждали 404", name, w.Code)
		}
	}

	database.DB.Model(&user).Update("status", "banned")
	if w := probeDo(r, "GET", "/check/"+key+"/", ""); w.Code != http.StatusNotFound {
		t.Errorf("заблокированный пользователь: %d, ждали 404", w.Code)
	}
	if w := probeDo(r, "POST", "/check/"+key+"/report", probeReportBody); w.Code != http.StatusNotFound {
		t.Errorf("заблокированный пользователь, отчёт: %d, ждали 404", w.Code)
	}
}

func TestProbe_ReportStoresAndIsIdempotent(t *testing.T) {
	r, user := newProbeEnv(t)
	path := "/check/" + probe.Key([]byte(probeTestSecret), user.ID) + "/report"

	saved := func(w *httptest.ResponseRecorder) int {
		var body struct {
			Saved int `json:"saved"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("ответ не JSON: %q", w.Body.String())
		}
		return body.Saved
	}
	if w := probeDo(r, "POST", path, probeReportBody); w.Code != http.StatusOK || saved(w) != 2 {
		t.Fatalf("первый отчёт: %d %s", w.Code, w.Body.String())
	}
	if w := probeDo(r, "POST", path, probeReportBody); w.Code != http.StatusOK || saved(w) != 0 {
		t.Errorf("повтор: %d %s; ждали 200 и saved 0", w.Code, w.Body.String())
	}
	var rows []database.ProbeResult
	database.DB.Find(&rows)
	if len(rows) != 2 {
		t.Fatalf("в базе %d строк, ждали 2", len(rows))
	}
	for _, row := range rows {
		if row.UserID != user.ID || row.Operator != "МТС" {
			t.Errorf("строка: %+v", row)
		}
	}

	for name, body := range map[string]string{
		"не JSON":      "{oops",
		"негодный":     `{"run_id":"x","results":[]}`,
		"больше 16 КБ": `{"run_id":"run-00000002","operator":"` + strings.Repeat("a", 20<<10) + `","results":[{"id":"a","mode":"reach"}]}`,
	} {
		if w := probeDo(r, "POST", path, body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, ждали 400", name, w.Code)
		}
	}
	database.DB.Find(&rows)
	if len(rows) != 2 {
		t.Errorf("негодные отчёты оставили строки: теперь их %d", len(rows))
	}
}

func TestProbe_ReportRateLimit(t *testing.T) {
	r, user := newProbeEnv(t)
	path := "/check/" + probe.Key([]byte(probeTestSecret), user.ID) + "/report"
	body := func(i int) string {
		return fmt.Sprintf(`{"run_id":"run-%08d","results":[{"id":"ru:ya.ru","mode":"reach","kind":"control_ru","ok":true}]}`, i)
	}
	for i := 1; i <= probe.MaxRunsPerHour; i++ {
		if w := probeDo(r, "POST", path, body(i)); w.Code != http.StatusOK {
			t.Fatalf("прогон %d: %d", i, w.Code)
		}
	}
	if w := probeDo(r, "POST", path, body(999)); w.Code != http.StatusTooManyRequests {
		t.Errorf("31-й прогон: %d, ждали 429", w.Code)
	}
}

// Файл выкачки должен быть не меньше 200 КБ и читаться с другого порта и хоста.
func TestProbe_Blob(t *testing.T) {
	r, _ := newProbeEnv(t)
	w := probeDo(r, "GET", "/check/blob.bin?n=1", "")
	if w.Code != http.StatusOK || w.Body.Len() != probe.BlobBytes {
		t.Fatalf("выкачка: %d, %d байт; ждали 200 и %d", w.Code, w.Body.Len(), probe.BlobBytes)
	}
	if w.Body.Len() < probe.MinBytes {
		t.Errorf("файл выкачки меньше порога %d", probe.MinBytes)
	}
	if got := w.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("Access-Control-Allow-Origin = %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, ждали no-store", got)
	}
	// Сжимаемый файл прокси ужмёт, и по сети пройдёт меньше 200 КБ.
	if bytes.Count(w.Body.Bytes(), []byte{0}) > probe.BlobBytes/50 {
		t.Error("файл выкачки похож на нули: его сожмут по дороге")
	}
}

func TestProbe_Targets(t *testing.T) {
	r, user := newProbeEnv(t)
	database.DB.Create(&database.InboundConfig{Tag: "MSK-TCP", Protocol: "vless", ListenPort: 2063, SNI: "site.test", Enabled: true})
	database.DB.Create(&database.InboundConfig{Tag: "DE-WL", DisplayName: "Германия", Protocol: "vless", ListenPort: 2058, SNI: "yastatic.net", Enabled: true})

	w := probeDo(r, "GET", "/check/"+probe.Key([]byte(probeTestSecret), user.ID)+"/targets", "")
	if w.Code != http.StatusOK {
		t.Fatalf("цели: %d", w.Code)
	}
	var body struct {
		Targets  []probe.Target `json:"targets"`
		Profiles []string       `json:"profiles"`
		MinBytes int            `json:"min_bytes"`
		PauseMs  int            `json:"pause_ms"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, tg := range body.Targets {
		ids[tg.ID] = tg.Mode
	}
	if ids["entry:www.site.test:443"] != probe.ModeBytes || ids["port:www.site.test:2063"] != probe.ModeBytes || ids["port:www.site.test:2058"] != probe.ModeKnock {
		t.Errorf("цели: %v", ids)
	}
	if body.MinBytes != probe.MinBytes || body.PauseMs != 2000 {
		t.Errorf("min_bytes %d, pause_ms %d", body.MinBytes, body.PauseMs)
	}
	if len(body.Profiles) != 2 || body.Profiles[1] != "Германия" {
		t.Errorf("профили: %v", body.Profiles)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q: список целей меняется вместе с профилями", got)
	}
}

func TestGetProbes(t *testing.T) {
	r, user := newProbeEnv(t)
	path := "/check/" + probe.Key([]byte(probeTestSecret), user.ID) + "/report"
	if w := probeDo(r, "POST", path, probeReportBody); w.Code != http.StatusOK {
		t.Fatalf("отчёт: %d", w.Code)
	}
	w := probeDo(r, "GET", "/api/probes?days=abc", "")
	var body struct {
		Days      int                     `json:"days"`
		Operators []probe.OperatorSummary `json:"operators"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
		t.Fatalf("сводка: %d %q", w.Code, w.Body.String())
	}
	if body.Days != 7 {
		t.Errorf("days = %d, ждали 7 при негодном значении", body.Days)
	}
	if len(body.Operators) != 1 || body.Operators[0].Operator != "МТС" || body.Operators[0].LastVerdict != probe.VerdictWhitePass {
		t.Errorf("сводка: %+v", body.Operators)
	}
}

// Путь без косой черты gin сам перенаправлял ещё до проверки ключа: по ответу
// 301 раздел был виден любому, даже при выключенном зонде.
func TestProbe_NoRedirectBeforeKeyCheck(t *testing.T) {
	r, user := newProbeEnv(t)
	key := probe.Key([]byte(probeTestSecret), user.ID)

	if w := probeDo(r, "GET", "/check/garbage", ""); w.Code != http.StatusNotFound {
		t.Errorf("чужой путь без косой черты: %d, ждали 404", w.Code)
	}
	w := probeDo(r, "GET", "/check/"+key, "")
	if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != "/check/"+key+"/" {
		t.Errorf("свой ключ без косой черты: %d %q, ждали 301 на адрес с косой чертой", w.Code, w.Header().Get("Location"))
	}

	t.Setenv("PROBE_HOST", "")
	for _, path := range []string{"/check/garbage", "/check/" + key} {
		if w := probeDo(r, "GET", path, ""); w.Code != http.StatusNotFound {
			t.Errorf("зонд выключен, %s: %d, ждали 404", path, w.Code)
		}
	}
}

// Источник замера знает сервер: страница не может выдать себя за приложение.
func TestProbe_ReportSourceIsPage(t *testing.T) {
	r, user := newProbeEnv(t)
	path := "/check/" + probe.Key([]byte(probeTestSecret), user.ID) + "/report"
	body := `{"run_id":"run-00000001","source":"app","results":[{"id":"ru:ya.ru","mode":"reach","kind":"control_ru","ok":true}]}`
	if w := probeDo(r, "POST", path, body); w.Code != http.StatusOK {
		t.Fatalf("отчёт: %d %s", w.Code, w.Body.String())
	}
	var row database.ProbeResult
	if err := database.DB.First(&row).Error; err != nil || row.Source != "page" {
		t.Errorf("источник = %q, %v; ждали page", row.Source, err)
	}
}
