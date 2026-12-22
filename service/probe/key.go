// Пакет probe — страница-зонд: замеры из сети пользователя и их приём.
// Описание: docs/superpowers/specs/2026-12-22-mobile-probe-page-design.md.
package probe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strconv"
	"strings"
)

// minSecretLen — как у JWT: с более коротким секретом вход в API тоже закрыт.
const minSecretLen = 32

// EnvSecret — секрет подписи ключей. Тот же JWT_SECRET, что у hopUUID: отдельного
// секрета под зонд не заводим.
func EnvSecret() []byte {
	return []byte(os.Getenv("JWT_SECRET"))
}

// Key — ключ личной ссылки: "<номер пользователя>-<подпись>". Номер нужен, чтобы
// найти пользователя без новой колонки в базе; подпись не даёт подставить чужой.
func Key(secret []byte, userID uint) string {
	id := strconv.FormatUint(uint64(userID), 10)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("probe:" + id))
	return id + "-" + hex.EncodeToString(mac.Sum(nil)[:8])
}

// ParseKey возвращает номер пользователя, если ключ выдан этим секретом.
func ParseKey(secret []byte, key string) (uint, bool) {
	if len(secret) < minSecretLen {
		return 0, false
	}
	idPart, _, found := strings.Cut(key, "-")
	if !found {
		return 0, false
	}
	id, err := strconv.ParseUint(idPart, 10, 32)
	if err != nil || id == 0 {
		return 0, false
	}
	// Сравнение с заново собранным ключом отсекает и "+12", и "012", и хвост.
	if !hmac.Equal([]byte(Key(secret, uint(id))), []byte(key)) {
		return 0, false
	}
	return uint(id), true
}
