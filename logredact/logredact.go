// Package logredact вырезает из журналов секреты: токен бота, токены подписки
// и ключи страницы-зонда.
package logredact

import (
	"io"
	"regexp"
	"strings"
)

const (
	placeholder = "<redacted>"
	minSecret   = 8
)

// Форма токена Telegram: <id>:<35 символов>.
var tokenShape = regexp.MustCompile(`\d{6,}:[A-Za-z0-9_-]{30,}`)

// Личная часть путей /sub/<токен>, /sub-ruvds/<токен> и /check|app/<номер>-<подпись>.
// То же правило для журнала Caddy — deploy/hetzner/caddy-api-log.snippet.
var personalPath = regexp.MustCompile(`(/sub/|/sub-ruvds/)[^/?\s"]+|(/check/|/app/)\d+-[^/?\s"]+`)

// Redact заменяет на <redacted> каждое вхождение секретов (короче 8 символов
// игнорируются) и всё, что похоже по форме на токен бота, а личную часть
// путей — на REDACTED.
func Redact(s string, secrets ...string) string {
	for _, sec := range secrets {
		if len(sec) >= minSecret {
			s = strings.ReplaceAll(s, sec, placeholder)
		}
	}
	s = tokenShape.ReplaceAllString(s, placeholder)
	return personalPath.ReplaceAllString(s, "${1}${2}REDACTED")
}

type writer struct {
	w       io.Writer
	secrets []string
}

// NewWriter возвращает writer, пропускающий каждую запись через Redact.
func NewWriter(w io.Writer, secrets ...string) io.Writer {
	return &writer{w: w, secrets: secrets}
}

func (r *writer) Write(p []byte) (int, error) {
	if _, err := r.w.Write([]byte(Redact(string(p), r.secrets...))); err != nil {
		return 0, err
	}
	// Длина исходного среза: иначе log сочтёт запись неполной.
	return len(p), nil
}
