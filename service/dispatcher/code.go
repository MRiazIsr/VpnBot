// Пакет dispatcher — «диспетчер» для своего приложения: коды входа, ключи
// устройств, ответ с настройками. HTTP здесь нет: обработчики — api/handlers/app.go.
// Руководство: docs/app-dispatcher-runbook.md.
package dispatcher

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"regexp"
	"strings"
	"unicode"
)

// codeAlphabet — 31 знак без похожих друг на друга: нет I, L, O, 0 и 1.
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

const codeLen = 8

var deviceIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// NewCode — одноразовый код входа из случайных байтов r.
func NewCode(r io.Reader) (string, error) {
	n := byte(len(codeAlphabet))
	limit := 256 / int(n) * int(n) // 248: байты от него отбрасываем, иначе начало алфавита выпадает чаще
	code := make([]byte, 0, codeLen)
	var b [1]byte
	for len(code) < codeLen {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return "", err
		}
		if int(b[0]) < limit {
			code = append(code, codeAlphabet[b[0]%n])
		}
	}
	return string(code), nil
}

// FormatCode — код в том виде, в каком его читает человек: K7QM-2XRD.
func FormatCode(code string) string {
	if len(code) != codeLen {
		return code
	}
	return code[:codeLen/2] + "-" + code[codeLen/2:]
}

// NormalizeCode приводит набранный человеком код к виду из базы: без пробелов
// и дефисов, прописными. Второе значение — годится ли строка как код вообще.
// Уходят любые пробельные знаки и любые тире: код вставляют из сообщения вместе
// с переводом строки, а клавиатура телефона меняет дефис на тире.
func NormalizeCode(s string) (string, bool) {
	s = strings.ToUpper(strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.Is(unicode.Dash, r) {
			return -1
		}
		return r
	}, s))
	if len(s) != codeLen || strings.Trim(s, codeAlphabet) != "" {
		return "", false
	}
	return s, true
}

// NewDeviceKey — ключ устройства: 32 случайных байта, 43 знака base64url.
func NewDeviceKey(r io.Reader) (string, error) {
	var b [32]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// Hash — в каком виде код и ключ лежат в базе. purpose разводит хеши разного
// назначения: хеш кода не подойдёт как хеш ключа.
func Hash(secret []byte, purpose, value string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(purpose + ":" + value))
	return hex.EncodeToString(mac.Sum(nil))
}

// ValidDeviceID — похож ли отпечаток устройства на то, что шлёт приложение.
func ValidDeviceID(s string) bool {
	return deviceIDRe.MatchString(s)
}
