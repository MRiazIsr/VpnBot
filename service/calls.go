package service

import (
	"bytes"
	"os"
	"strings"
)

// CallsSubPath — подписка olcRTC (формат sub.md проекта: строки olcrtc:// и поля
// «#имя: значение») с комнатами сервисов звонков. Отдаётся как есть по ссылке
// «белый список»: /sub/<токен>?wl=calls. Своё приложение получает из него одни
// ссылки, в поле calls настроек. Файла нет — канала нет. Пишется руками с вывода
// deploy/ruvds/calls-stand/stand.sh link.
//
// shortcut: ключ комнаты общий на всех, отозвать одного человека нельзя и трафик
// по людям не считается; перед платной раздачей — свой ключ на человека.
var CallsSubPath = "/etc/vpnbot/calls-sub.txt"

// CallsSubscription — содержимое файла; nil, если его нет или в нём нет ссылок.
func CallsSubscription() []byte {
	b, err := os.ReadFile(CallsSubPath)
	if err != nil || !bytes.Contains(b, []byte("olcrtc://")) {
		return nil
	}
	return b
}

// CallsLinks — одни ссылки olcrtc:// из файла, в его порядке.
func CallsLinks() []string {
	var links []string
	for _, line := range strings.Split(string(CallsSubscription()), "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "olcrtc://") {
			links = append(links, line)
		}
	}
	return links
}
