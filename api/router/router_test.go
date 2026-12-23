package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"vpnbot/database"
	"vpnbot/service/probe"
)

// Раньше при пустом JWT_SECRET роутер молча брал строку из кода. Репозиторий
// публичный, поэтому с ней админский токен мог выпустить кто угодно.
func TestJWTSecret_MissingIsRejected(t *testing.T) {
	t.Setenv("JWT_SECRET", "")
	if secret, err := JWTSecret(); err == nil {
		t.Fatalf("empty JWT_SECRET must be an error, got secret of %d bytes", len(secret))
	}
}

func TestJWTSecret_ShortIsRejected(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcde") // 31 байт
	if _, err := JWTSecret(); err == nil {
		t.Fatal("JWT_SECRET shorter than 32 bytes must be an error")
	}
}

func TestJWTSecret_ReturnsConfiguredValue(t *testing.T) {
	const want = "0123456789abcdef0123456789abcdef" // 32 байта
	t.Setenv("JWT_SECRET", want)
	got, err := JWTSecret()
	if err != nil {
		t.Fatalf("32-byte JWT_SECRET must be accepted: %v", err)
	}
	if string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// GORM трактует строку в First(&x, id) как SQL-условие, поэтому нечисловой
// :id не должен доходить до обработчиков.
func TestSetupRouter_RejectsNonNumericID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	secret := []byte("0123456789abcdef0123456789abcdef")
	r := gin.New()
	r.Use(gin.Recovery())
	SetupRouter(r, secret)

	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"admin": true, "exp": time.Now().Add(time.Minute).Unix(),
	}).SignedString(secret)
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct{ method, path string }{
		{http.MethodPut, "/api/users/1%20OR%201=1/status"},
		{http.MethodDelete, "/api/inbounds/abc"},
		{http.MethodGet, "/api/traffic/users/1;--"},
		{http.MethodPut, "/api/inbounds/-1/toggle"},
	} {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s %s: got %d, want 400", c.method, c.path, w.Code)
		}
	}
}

// Мини-апп бота живёт под /app/<ключ>/, диспетчер приложения — под /app/v1/…
// Ни один не должен перехватывать адреса другого.
func TestSetupRouter_AppAndMiniAppDoNotCollide(t *testing.T) {
	const secret = "0123456789abcdef0123456789abcdef"
	t.Setenv("JWT_SECRET", secret)
	t.Setenv("APP_HOSTS", "https://www.site.test")
	t.Setenv("MINIAPP_HOST", "www.site.test")

	db, err := gorm.Open(sqlite.Open("file:router_app?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&database.User{}); err != nil {
		t.Fatal(err)
	}
	user := database.User{UUID: "uuid-1", Username: "user_1", Status: "active", SubscriptionToken: "tok-1"}
	if err := db.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	old := database.DB
	database.DB = db
	t.Cleanup(func() {
		database.DB = old
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})

	gin.SetMode(gin.TestMode)
	r := gin.New()
	SetupRouter(r, []byte(secret))
	do := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}

	// Диспетчер отвечает сам: мини-апп на «ключ» v1 ответил бы 404.
	if w := do(http.MethodPost, "/app/v1/login", "{oops"); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "bad_request") {
		t.Errorf("POST /app/v1/login: %d %q, ждали 400 bad_request от диспетчера", w.Code, w.Body.String())
	}
	// Мини-апп по ключу человека открывается как раньше.
	if w := do(http.MethodGet, "/app/"+probe.Key([]byte(secret), user.ID)+"/", ""); w.Code != http.StatusOK || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Errorf("мини-апп: %d %q", w.Code, w.Header().Get("Content-Type"))
	}
	// Адреса мини-аппа с «ключом» v1 не существуют.
	for _, c := range [][2]string{{http.MethodGet, "/app/v1/"}, {http.MethodPost, "/app/v1/data"}} {
		if w := do(c[0], c[1], "{}"); w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d, ждали 404", c[0], c[1], w.Code)
		}
	}
}
