package router

import "testing"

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
