package router

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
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
