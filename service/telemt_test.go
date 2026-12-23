package service

import (
	"encoding/json"
	"strings"
	"testing"
	"vpnbot/database"
)

// Второй инстанс живёт на той же машине, что и боевой, и обязан с ним разойтись:
// иначе он либо не стартует (занятый 9091), либо торчит наружу мимо туннеля.
func TestAltVariantНеКонфликтуетСБоевым(t *testing.T) {
	cfg := database.TelemetConfig{
		Port: 9443, TLSDomain: "lk.rt.ru",
		ClassicEnabled: true, SecureEnabled: true,
		AltTLSDomain: "cdn.moskva.live",
	}

	main, alt := mainVariant(cfg), altVariant(cfg)

	if main.Port == alt.Port {
		t.Errorf("инстансы делят порт %d — второй не стартует", main.Port)
	}
	if alt.Port != 19443 {
		t.Errorf("порт второго инстанса по умолчанию = %d, ожидался 19443", alt.Port)
	}
	if alt.APIEnabled {
		t.Error("API второго инстанса включён — займёт 9091 боевого")
	}
	if alt.ListenIP != "127.0.0.1" {
		t.Errorf("второй инстанс слушает %s, а он должен быть доступен только через туннель", alt.ListenIP)
	}
	if alt.ClassicOK || alt.SecureOK {
		t.Error("classic/secure включены на втором инстансе, хотя живут только на боевом входе")
	}
	if alt.TLSDomain != "cdn.moskva.live" || main.TLSDomain != "lk.rt.ru" {
		t.Errorf("имена разъехались: боевой=%q второй=%q", main.TLSDomain, alt.TLSDomain)
	}
}

func TestAltInstancePortПереопределяется(t *testing.T) {
	alt := altVariant(database.TelemetConfig{AltInstancePort: 19555})
	if alt.Port != 19555 {
		t.Errorf("порт = %d, ожидался 19555", alt.Port)
	}
}

// Три режима MTProto различаются только префиксом секрета, и перепутать их легко:
// клиент молча не подключится, а в логах это будет неотличимо от блокировки.
func TestTelemetLinkFormats(t *testing.T) {
	const (
		addr   = "cdn.moskva.live"
		secret = "39aa15242dd555a1b08c5715a71f1261"
	)

	tests := []struct {
		name string
		got  string
		want string
	}{
		{
			// ee + секрет + домен в hex: "lk.rt.ru" → 6c6b2e72742e7275
			name: "fake tls",
			got:  GenerateTelemetProxyLink(addr, 443, secret, "lk.rt.ru"),
			want: "tg://proxy?server=cdn.moskva.live&port=443&secret=ee" + secret + "6c6b2e72742e7275",
		},
		{
			name: "secure",
			got:  GenerateTelemetSecureLink(addr, 9443, secret),
			want: "tg://proxy?server=cdn.moskva.live&port=9443&secret=dd" + secret,
		},
		{
			name: "classic",
			got:  GenerateTelemetClassicLink(addr, 9443, secret),
			want: "tg://proxy?server=cdn.moskva.live&port=9443&secret=" + secret,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Errorf("ссылка не совпала:\n got: %s\nwant: %s", tc.got, tc.want)
			}
		})
	}
}

// На чужой площадке telemt не должен слушать наружу и не должен поднимать API:
// защита не должна держаться на одном фаерволе.
func TestExitVariantСлушаетТолькоLoopback(t *testing.T) {
	cfg := database.TelemetConfig{
		Port: 9443, TLSDomain: "lk.rt.ru",
		ClassicEnabled: true, SecureEnabled: true,
		AltTLSDomain: "cdn.moskva.live",
	}
	for _, v := range []telemtVariant{mainVariant(cfg), altVariant(cfg)} {
		e := exitVariant(v)
		if e.ListenIP != "127.0.0.1" || e.APIEnabled {
			t.Errorf("порт %d: ListenIP=%s APIEnabled=%v", v.Port, e.ListenIP, e.APIEnabled)
		}
		if e.Port != v.Port || e.TLSDomain != v.TLSDomain || e.ClassicOK != v.ClassicOK || e.SecureOK != v.SecureOK {
			t.Errorf("порт %d: изменилось лишнее: %+v", v.Port, e)
		}
	}
}

func exitBundle(t *testing.T, cfg database.TelemetConfig) telemtBundle {
	t.Helper()
	raw, err := buildExitTelemtBundle(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var b telemtBundle
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatalf("набор не разбирается: %v", err)
	}
	return b
}

// Оба telemt выхода получают тех же людей и те же имена FakeTLS, что основной
// выход: иначе ссылка человека работает только через один выход.
func TestBuildExitTelemtBundle(t *testing.T) {
	cfg := newTelemtTestDB(t)
	cfg.AltTLSDomain = "cdn.moskva.live"
	alice := database.User{Username: "alice", UUID: "u1", SubscriptionToken: "t1", Status: "active"}
	database.DB.Create(&alice)
	database.DB.Create(&database.TelemetUser{TelemetConfigID: cfg.ID, UserID: alice.ID, Label: "alice", Secret: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})

	b := exitBundle(t, cfg)
	user := `alice = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`
	for _, want := range []string{`ip = "127.0.0.1"`, `tls_domain = "lk.rt.ru"`, "port = 9443", "[server.api]\nenabled = false", user} {
		if !strings.Contains(string(b.Main), want) {
			t.Errorf("в конфиге основного telemt нет %q:\n%s", want, b.Main)
		}
	}
	for _, want := range []string{`ip = "127.0.0.1"`, `tls_domain = "cdn.moskva.live"`, "port = 19443", user} {
		if !strings.Contains(string(b.Alt), want) {
			t.Errorf("в конфиге второго telemt нет %q:\n%s", want, b.Alt)
		}
	}
	if strings.Contains(string(b.Main), `ip = "0.0.0.0"`) {
		t.Error("основной telemt выхода слушает наружу")
	}
}

// Второго имени FakeTLS нет — второго telemt на выходе нет.
func TestBuildExitTelemtBundle_NoAltWithoutDomain(t *testing.T) {
	cfg := newTelemtTestDB(t)
	if b := exitBundle(t, cfg); b.Alt != nil {
		t.Fatalf("конфиг второго telemt собран без alt_tls_domain:\n%s", b.Alt)
	}
}
