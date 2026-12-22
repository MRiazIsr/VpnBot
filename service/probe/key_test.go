package probe

import (
	"regexp"
	"testing"
)

var testSecret = []byte("0123456789abcdef0123456789abcdef")

// Ключ из ссылки возвращает того же пользователя, для которого он выдан.
func TestKey_RoundTrip(t *testing.T) {
	key := Key(testSecret, 12)
	if !regexp.MustCompile(`^12-[0-9a-f]{16}$`).MatchString(key) {
		t.Fatalf("ключ %q не похож на <id>-<16 hex>", key)
	}
	id, ok := ParseKey(testSecret, key)
	if !ok || id != 12 {
		t.Fatalf("ParseKey = %d, %v; ждали 12, true", id, ok)
	}
}

// Подделать ключ или переставить номер пользователя нельзя.
func TestParseKey_Rejects(t *testing.T) {
	mac12 := Key(testSecret, 12)[len("12-"):]
	mac0 := Key(testSecret, 0)[len("0-"):]
	cases := map[string]struct {
		secret []byte
		key    string
	}{
		"чужой секрет":    {[]byte("ffffffffffffffffffffffffffffffff"), Key(testSecret, 12)},
		"чужой номер":     {testSecret, "13-" + mac12},
		"пусто":           {testSecret, ""},
		"без подписи":     {testSecret, "12"},
		"не число":        {testSecret, "x-00"},
		"нулевой номер":   {testSecret, "0-" + mac0},
		"короткий секрет": {[]byte("12345678"), Key([]byte("12345678"), 12)},
		"хвост за ключом": {testSecret, Key(testSecret, 12) + "0"},
		"номер со знаком": {testSecret, "+12-" + mac12},
		"номер с нулём":   {testSecret, "012-" + mac12},
	}
	for name, c := range cases {
		if id, ok := ParseKey(c.secret, c.key); ok {
			t.Errorf("%s: ключ %q принят как пользователь %d", name, c.key, id)
		}
	}
}
