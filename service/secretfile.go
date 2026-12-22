package service

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// secretFileCmd — shell-команда записи файла с ключами: права 0600, каталог
// создаётся при необходимости. rm нужен потому, что перезапись существующего
// файла сохранила бы его прежние права. Только для сервисов под root: другому
// пользователю такой файл не прочитать.
func secretFileCmd(path string, content []byte) string {
	return fmt.Sprintf("mkdir -p %s && rm -f %s && umask 077 && cat > %s << 'CFGEOF'\n%s\nCFGEOF",
		filepath.Dir(path), path, path, content)
}

// chownToDirGroup отдаёт файл группе его каталога. sing-box на Hetzner
// работает под своим пользователем, которому принадлежит /etc/sing-box:
// так он читает конфиг с правами 0640, а остальные — нет.
func chownToDirGroup(path string) error {
	st, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return os.Chown(path, -1, int(sys.Gid))
}
