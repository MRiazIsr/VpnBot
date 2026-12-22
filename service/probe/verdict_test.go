package probe

import (
	"testing"

	"vpnbot/database"
)

func row(kind, mode string, ok bool, bytes int64) database.ProbeResult {
	return database.ProbeResult{Kind: kind, Mode: mode, OK: ok, Bytes: bytes}
}

func TestRunVerdict(t *testing.T) {
	ru, noRU := row(KindRU, ModeReach, true, 0), row(KindRU, ModeReach, false, 0)
	world, noWorld := row(KindWorld, ModeReach, true, 0), row(KindWorld, ModeReach, false, 0)
	own := row(KindEntry, ModeBytes, true, 262144)
	ownPort := row(KindPort, ModeBytes, true, 262144)
	dead := row(KindEntry, ModeBytes, false, 0)
	frozen := row(KindPort, ModeBytes, false, 16_000)
	knock := row(KindPort, ModeKnock, true, 0)
	tunnel, noTunnel := row(KindTunnel, ModeBytes, true, 262144), row(KindTunnel, ModeBytes, false, 0)

	cases := []struct {
		name string
		rows []database.ProbeResult
		want string
	}{
		{"туннель качает", []database.ProbeResult{tunnel}, VerdictTunnel},
		{"туннель не качает, сеть открыта", []database.ProbeResult{noTunnel, ru, world, own}, VerdictOpen},
		{"ничего не отвечает", []database.ProbeResult{noTunnel, noRU, noWorld, dead}, VerdictOffline},
		{"пустой прогон", nil, VerdictOffline},
		// Человек сказал «VPN включён»: меряется только туннель, контрольных строк нет.
		{"VPN включён, данные не идут", []database.ProbeResult{noTunnel}, VerdictTunnelDown},
		{"открыто, порт профиля", []database.ProbeResult{ru, world, dead, ownPort}, VerdictOpen},
		{"белый список, наш адрес проходит", []database.ProbeResult{ru, noWorld, own}, VerdictWhitePass},
		{"белый список", []database.ProbeResult{ru, noWorld, dead}, VerdictWhitelist},
		{"белый список важнее заморозки", []database.ProbeResult{ru, noWorld, frozen}, VerdictWhitelist},
		{"заморозка", []database.ProbeResult{ru, world, dead, frozen}, VerdictFreeze},
		{"адрес закрыт", []database.ProbeResult{ru, world, dead}, VerdictBlocked},
		{"стук в порт не считается данными", []database.ProbeResult{ru, world, dead, knock}, VerdictBlocked},
		{"только зарубежные отвечают", []database.ProbeResult{noRU, world, dead}, VerdictBlocked},
	}
	for _, c := range cases {
		if got := RunVerdict(c.rows); got != c.want {
			t.Errorf("%s: %q, ждали %q", c.name, got, c.want)
		}
	}
}
