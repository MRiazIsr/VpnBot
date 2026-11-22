package service

import (
	"fmt"
	"log"
)

// Страж DHT: nft-таблица, которая отбрасывает UDP-пакеты BitTorrent DHT на
// выходе сервера. Через DHT клиент находит участников раздачи без трекера,
// а sing-box DHT не распознаёт (см. torrentBlockRules). Ставится на оба
// сервера: Hetzner (выход DE и XDNS) и RuVDS (российские выходы).
const (
	TorrentGuardNftPath  = "/etc/vpnbot/torrent-guard.nft"
	TorrentGuardUnitPath = "/etc/systemd/system/vpnbot-torrent-guard.service"
	TorrentGuardUnitName = "vpnbot-torrent-guard.service"
	TorrentGuardTable    = "vpnbot_torrent"
	// Выключатель: пока файл есть, vpnbot и юнит таблицу не поднимают.
	TorrentGuardDisabledPath = "/etc/vpnbot/torrent-guard.disabled"
)

// torrentGuardNft — содержимое TorrentGuardNftPath. Заменяет только свою
// таблицу (add + delete + определение в одной транзакции): flush ruleset
// снёс бы ufw, Docker, relay, backhaul и zapret. От ручной установки 22.11.2026
// отличается только строкой отката: первый запуск кода один раз заменит файл
// и атомарно перезагрузит таблицу.
func torrentGuardNft() string {
	return `#!/usr/sbin/nft -f
# Управляется vpnbot. Отбрасывает UDP-пакеты BitTorrent DHT (BEP 5) по первым
# байтам полезной нагрузки (@th,64 = сразу после 8-байтного UDP-заголовка;
# @ih не годится: на RuVDS ядро 5.4 и nftables 0.9.3). Запрос "d1:ad2:id20:", ответ "d1:rd2:id20:". Другой трафик не трогает.
# Откат: touch /etc/vpnbot/torrent-guard.disabled; nft delete table inet vpnbot_torrent
# (vpnbot и юнит больше не поднимут таблицу; вернуть — удалить файл и сделать reload)
table inet vpnbot_torrent
delete table inet vpnbot_torrent
table inet vpnbot_torrent {
	chain output {
		type filter hook output priority filter; policy accept;
		meta l4proto udp @th,64,96 0x64313a6164323a696432303a counter drop comment "dht-query"
		meta l4proto udp @th,64,96 0x64313a7264323a696432303a counter drop comment "dht-response"
	}
	chain forward {
		type filter hook forward priority filter; policy accept;
		meta l4proto udp @th,64,96 0x64313a6164323a696432303a counter drop comment "dht-query"
		meta l4proto udp @th,64,96 0x64313a7264323a696432303a counter drop comment "dht-response"
	}
}
`
}

// torrentGuardUnit — oneshot-юнит, который поднимает таблицу при загрузке.
// nftables.service на RuVDS делает flush ruleset при старте и рестарте:
// After= ставит нас после него при загрузке, PartOf= перезапускает нас
// вслед за `systemctl restart nftables` (аварийный рычаг из docs/ruvds-rescue.md).
func torrentGuardUnit() string {
	return `[Unit]
Description=Block BitTorrent DHT packets (managed by vpnbot)
After=network-pre.target nftables.service
Wants=network-pre.target
PartOf=nftables.service
ConditionPathExists=!/etc/vpnbot/torrent-guard.disabled

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft -f /etc/vpnbot/torrent-guard.nft

[Install]
WantedBy=multi-user.target
`
}

// torrentGuardScript — идемпотентная установка стража. Файлы меняются только
// при отличии (cmp -s); таблица перезагружается, если что-то поменялось или
// её снёс чужой flush ruleset (например, откат backhaul на RuVDS). Новый
// nft-файл сначала проверяется nft -c, рабочий файл заменяется после.
// Выключатель и замаскированный юнит означают «страж выключен»: скрипт
// выходит без ошибки, иначе откат стража ронял бы каждый reload.
func torrentGuardScript() string {
	nftNew := TorrentGuardNftPath + ".new"
	unitNew := "/etc/vpnbot/" + TorrentGuardUnitName + ".new"
	return fmt.Sprintf(`set -e
if [ -e %[9]s ]; then
	echo "страж DHT выключен: %[9]s"
	exit 0
fi
if [ "$(systemctl is-enabled %[7]s 2>/dev/null)" = masked ]; then
	echo "страж DHT выключен: юнит замаскирован"
	exit 0
fi
mkdir -p /etc/vpnbot
changed=0
cat > %[1]s << 'NFTEOF'
%[2]sNFTEOF
nft -c -f %[1]s
if cmp -s %[1]s %[3]s; then
	rm -f %[1]s
else
	mv -f %[1]s %[3]s
	changed=1
fi
cat > %[4]s << 'UNITEOF'
%[5]sUNITEOF
if cmp -s %[4]s %[6]s; then
	rm -f %[4]s
else
	mv -f %[4]s %[6]s
	systemctl daemon-reload
	changed=1
fi
systemctl enable %[7]s
if [ "$changed" = 1 ] || ! nft list table inet %[8]s >/dev/null 2>&1; then
	systemctl restart %[7]s
fi
nft list table inet %[8]s >/dev/null
`, nftNew, torrentGuardNft(), TorrentGuardNftPath,
		unitNew, torrentGuardUnit(), TorrentGuardUnitPath,
		TorrentGuardUnitName, TorrentGuardTable, TorrentGuardDisabledPath)
}

// EnsureTorrentGuardLocal ставит стража DHT на Hetzner (vpnbot работает там).
func EnsureTorrentGuardLocal() error {
	if out, err := runLocal(torrentGuardScript()); err != nil {
		return fmt.Errorf("torrent guard: %w: %s", err, out)
	}
	return nil
}

// EnsureTorrentGuardRuVDS ставит стража DHT на RuVDS по SSH.
func EnsureTorrentGuardRuVDS() error {
	client, err := sshConnect()
	if err != nil {
		return fmt.Errorf("torrent guard: SSH: %w", err)
	}
	defer client.Close()
	if out, err := runSSH(client, torrentGuardScript()); err != nil {
		return fmt.Errorf("torrent guard: %w: %s", err, out)
	}
	log.Println("Страж DHT на RuVDS на месте")
	return nil
}
