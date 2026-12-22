package service

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
)

// ruvdsHostKey читает закреплённый ключ хоста RuVDS из RUVDS_HOST_KEY: строка
// вида "ssh-ed25519 AAAA…" (вывод `ssh-keyscan -t ed25519 <адрес>` без имени
// хоста). Запасного режима нет: без ключа любой сервер на пути сошёл бы за
// RuVDS и получил конфиг с ключами Reality и UUID всех пользователей.
func ruvdsHostKey() (ssh.PublicKey, error) {
	line := strings.TrimSpace(os.Getenv("RUVDS_HOST_KEY"))
	if line == "" {
		return nil, errors.New("RUVDS_HOST_KEY не задан (см. .env.example)")
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		return nil, fmt.Errorf("RUVDS_HOST_KEY: %w", err)
	}
	return key, nil
}
