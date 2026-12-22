package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
)

// sshTarget — сервер, которым vpnbot управляет по SSH. Параметры читаются из
// переменных с общим префиксом: RUVDS_ для RuVDS, EXIT2_, EXIT3_… для выходов.
type sshTarget struct {
	prefix, ip, user, port, keyPath, hostKeyLine string
}

func sshTargetFromEnv(prefix string) sshTarget {
	t := sshTarget{
		prefix:      prefix,
		ip:          os.Getenv(prefix + "IP"),
		user:        os.Getenv(prefix + "SSH_USER"),
		port:        os.Getenv(prefix + "SSH_PORT"),
		keyPath:     os.Getenv(prefix + "SSH_KEY_PATH"),
		hostKeyLine: strings.TrimSpace(os.Getenv(prefix + "HOST_KEY")),
	}
	if t.user == "" {
		t.user = "root"
	}
	if t.port == "" {
		t.port = "22"
	}
	if t.keyPath == "" {
		home, _ := os.UserHomeDir()
		t.keyPath = filepath.Join(home, ".ssh", "id_rsa")
	}
	return t
}

// hostKey читает закреплённый ключ хоста из <PREFIX>HOST_KEY: строка вида
// "ssh-ed25519 AAAA…" (вывод `ssh-keyscan -t ed25519 <адрес>` без имени
// хоста). Запасного режима нет: без ключа любой сервер на пути сошёл бы за
// наш и получил конфиг с ключами Reality и UUID всех пользователей.
func (t sshTarget) hostKey() (ssh.PublicKey, error) {
	if t.hostKeyLine == "" {
		return nil, fmt.Errorf("%sHOST_KEY не задан (см. .env.example)", t.prefix)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(t.hostKeyLine))
	if err != nil {
		return nil, fmt.Errorf("%sHOST_KEY: %w", t.prefix, err)
	}
	return key, nil
}

func ruvdsHostKey() (ssh.PublicKey, error) {
	return sshTargetFromEnv("RUVDS_").hostKey()
}
