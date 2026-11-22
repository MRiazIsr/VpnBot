package service

import (
	"strings"
	"testing"
)

func TestTorrentGuardNft(t *testing.T) {
	s := torrentGuardNft()
	// Запрос и ответ DHT отбрасываются и в output, и в forward.
	if n := strings.Count(s, "@th,64,96 0x64313a6164323a696432303a"); n != 2 {
		t.Errorf("подпись запроса DHT встречается %d раз, нужно 2", n)
	}
	if n := strings.Count(s, "@th,64,96 0x64313a7264323a696432303a"); n != 2 {
		t.Errorf("подпись ответа DHT встречается %d раз, нужно 2", n)
	}
	for _, want := range []string{"hook output", "hook forward", "table inet vpnbot_torrent\ndelete table inet vpnbot_torrent\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("nft-файл без %q", want)
		}
	}
	if n := strings.Count(s, "policy accept"); n != 2 {
		t.Errorf("policy accept встречается %d раз, нужно 2", n)
	}
	// flush ruleset снёс бы ufw, Docker, relay и backhaul; выражения @ih нет на
	// RuVDS (ядро 5.4). Слово @ih в комментарии файла допустимо, ищем форму "@ih,".
	for _, bad := range []string{"flush ruleset", "@ih,"} {
		if strings.Contains(s, bad) {
			t.Errorf("nft-файл содержит %q", bad)
		}
	}
}

func TestTorrentGuardUnit(t *testing.T) {
	u := torrentGuardUnit()
	for _, want := range []string{
		"After=network-pre.target nftables.service", // nftables.service на RuVDS делает flush ruleset
		"Type=oneshot",
		"RemainAfterExit=yes",
		"ExecStart=/usr/sbin/nft -f /etc/vpnbot/torrent-guard.nft",
		"WantedBy=multi-user.target",
		// restart nftables (аварийный рычаг на RuVDS) делает flush ruleset:
		// PartOf перезапускает стража вслед за ним.
		"PartOf=nftables.service",
		// Выключатель: при загрузке и при рестарте юнит не поднимает таблицу.
		"ConditionPathExists=!/etc/vpnbot/torrent-guard.disabled",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("юнит без %q", want)
		}
	}
}

// Откат стража должен переживать reload: иначе первый же GenerateAndReload
// вернул бы таблицу, а mask юнита ронял бы каждый reload (и одобрения в боте).
func TestTorrentGuardScript_KillSwitch(t *testing.T) {
	sc := torrentGuardScript()
	off := strings.Index(sc, "if [ -e /etc/vpnbot/torrent-guard.disabled ]")
	masked := strings.Index(sc, "systemctl is-enabled vpnbot-torrent-guard.service")
	write := strings.Index(sc, "cat > ")
	if off < 0 || write < 0 || off > write {
		t.Errorf("проверка выключателя должна стоять до записи файлов (off=%d, write=%d)", off, write)
	}
	if masked < 0 || masked > write || !strings.Contains(sc, `= masked ]`) {
		t.Errorf("замаскированный юнит должен считаться выключенным до записи файлов (masked=%d)", masked)
	}
	if !strings.Contains(torrentGuardNft(), "touch /etc/vpnbot/torrent-guard.disabled") {
		t.Error("строка отката в nft-файле должна называть выключатель")
	}
}

func TestTorrentGuardScript(t *testing.T) {
	sc := torrentGuardScript()
	for _, want := range []string{
		torrentGuardNft(),
		torrentGuardUnit(),
		"<< 'NFTEOF'", // закавыченный разделитель: bash не раскрывает $ и ` в тексте
		"<< 'UNITEOF'",
		"systemctl daemon-reload",
		"systemctl enable vpnbot-torrent-guard.service",
		"nft list table inet vpnbot_torrent",
		"systemctl restart vpnbot-torrent-guard.service",
	} {
		if !strings.Contains(sc, want) {
			t.Errorf("скрипт без %q", want)
		}
	}
	if n := strings.Count(sc, "cmp -s"); n < 2 {
		t.Errorf("cmp -s встречается %d раз, нужно для nft-файла и для юнита", n)
	}
	check := strings.Index(sc, "nft -c -f /etc/vpnbot/torrent-guard.nft.new")
	move := strings.Index(sc, "mv -f /etc/vpnbot/torrent-guard.nft.new")
	if check < 0 || move < 0 || check > move {
		t.Errorf("nft -c должен проверять .new до замены рабочего файла (check=%d, mv=%d)", check, move)
	}
	if strings.Contains(sc, "flush ruleset") {
		t.Error("скрипт содержит flush ruleset")
	}
}
