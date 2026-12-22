package service

import (
	"strings"
	"testing"

	"vpnbot/database"
)

func newTelemtTestDB(t *testing.T) database.TelemetConfig {
	t.Helper()
	newTrafficTestDB(t)
	if err := database.DB.AutoMigrate(&database.TelemetConfig{}, &database.TelemetUser{}); err != nil {
		t.Fatal(err)
	}
	cfg := database.TelemetConfig{Enabled: true, Port: 9443, TLSDomain: "lk.rt.ru"}
	database.DB.Create(&cfg)
	return cfg
}

// Конфиг telemt на RuVDS пишется через shell heredoc от root. Значение с
// переводом строки закрывало heredoc и исполняло остаток как команды.
func TestBuildTelemetConfigTOML_RejectsUnsafeTLSDomain(t *testing.T) {
	cfg := newTelemtTestDB(t)
	for _, bad := range []string{
		"lk.rt.ru\nTOMLEOF\ntouch /tmp/pwned",
		"lk.rt.ru\"\nmalicious = true",
		"lk.rt.ru; id",
		"a b.ru",
	} {
		cfg.TLSDomain = bad
		if out, err := BuildTelemetConfigTOML(cfg); err == nil {
			t.Errorf("tls_domain %q must be rejected, got config:\n%s", bad, out)
		}
	}
}

func TestBuildTelemetConfigTOML_RejectsUnsafeProxyTag(t *testing.T) {
	cfg := newTelemtTestDB(t)
	cfg.ProxyTag = "39aa15242dd555a1b08c5715a71f1261\"\nTOMLEOF\nid"
	if _, err := BuildTelemetConfigTOML(cfg); err == nil {
		t.Fatal("proxy_tag with a line break must be rejected")
	}
	cfg.ProxyTag = "39aa15242dd555a1b08c5715a71f1261"
	out, err := BuildTelemetConfigTOML(cfg)
	if err != nil {
		t.Fatalf("32-hex proxy_tag must be accepted: %v", err)
	}
	if !strings.Contains(string(out), `ad_tag = "39aa15242dd555a1b08c5715a71f1261"`) {
		t.Fatalf("ad_tag missing:\n%s", out)
	}
}

func TestBuildTelemtConfigTOMLFor_RejectsUnsafeAltDomain(t *testing.T) {
	cfg := newTelemtTestDB(t)
	cfg.AltTLSDomain = "cdn.moskva.live\nTOMLEOF"
	if _, err := buildTelemtConfigTOMLFor(cfg, altVariant(cfg)); err == nil {
		t.Fatal("alt tls_domain with a line break must be rejected")
	}
}

// Секрет MTProto заблокированного или просроченного пользователя не должен
// попадать в конфиг: иначе старая ссылка продолжает работать.
func TestBuildTelemetConfigTOML_OnlyActiveUsers(t *testing.T) {
	cfg := newTelemtTestDB(t)
	alice := database.User{Username: "alice", UUID: "u1", SubscriptionToken: "t1", Status: "active"}
	bob := database.User{Username: "bob", UUID: "u2", SubscriptionToken: "t2", Status: "banned"}
	carol := database.User{Username: "carol", UUID: "u3", SubscriptionToken: "t3", Status: "expired"}
	database.DB.Create(&alice)
	database.DB.Create(&bob)
	database.DB.Create(&carol)
	database.DB.Create(&database.TelemetUser{TelemetConfigID: cfg.ID, UserID: alice.ID, Label: "alice", Secret: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	database.DB.Create(&database.TelemetUser{TelemetConfigID: cfg.ID, UserID: bob.ID, Label: "bob", Secret: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"})
	database.DB.Create(&database.TelemetUser{TelemetConfigID: cfg.ID, UserID: carol.ID, Label: "carol", Secret: "cccccccccccccccccccccccccccccccc"})

	out, err := BuildTelemetConfigTOML(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if !strings.Contains(got, `alice = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`) {
		t.Fatalf("active user's secret missing:\n%s", got)
	}
	for _, leaked := range []string{"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccccccccccccc"} {
		if strings.Contains(got, leaked) {
			t.Fatalf("secret of a non-active user is in the config:\n%s", got)
		}
	}
}

// Имя пользователя идёт в TOML голым ключом. Запись с небезопасным именем
// пропускается, остальные пользователи остаются.
func TestBuildTelemetConfigTOML_SkipsUnsafeLabel(t *testing.T) {
	cfg := newTelemtTestDB(t)
	alice := database.User{Username: "alice", UUID: "u1", SubscriptionToken: "t1", Status: "active"}
	evil := database.User{Username: "evil", UUID: "u2", SubscriptionToken: "t2", Status: "active"}
	database.DB.Create(&alice)
	database.DB.Create(&evil)
	database.DB.Create(&database.TelemetUser{TelemetConfigID: cfg.ID, UserID: alice.ID, Label: "alice", Secret: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	database.DB.Create(&database.TelemetUser{TelemetConfigID: cfg.ID, UserID: evil.ID, Label: "x = \"1\"\nTOMLEOF\nid #", Secret: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"})

	out, err := BuildTelemetConfigTOML(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if strings.Contains(got, "TOMLEOF") || strings.Contains(got, "eeeeeeee") {
		t.Fatalf("unsafe label reached the config:\n%s", got)
	}
	if !strings.Contains(got, `alice = "`) {
		t.Fatalf("safe user dropped together with the unsafe one:\n%s", got)
	}
}

// wg0.conf исполняет строки PostUp от root. Адрес с переводом строки
// добавлял в файл свою команду.
func TestBuildHetznerWGConf_RejectsUnsafeAddresses(t *testing.T) {
	base := database.WireGuardConfig{HetznerPrivateKey: "priv", RuVDSPublicKey: "pub"}

	bad := base
	bad.HetznerWGIP = "10.8.0.1/24\nPostUp = touch /tmp/pwned\n#"
	if conf, err := buildHetznerWGConf(bad, "eth0"); err == nil {
		t.Fatalf("hetzner_wg_ip with a line break must be rejected, got:\n%s", conf)
	}

	bad = base
	bad.RuVDSWGIP = "10.8.0.2/32\nPostUp = id"
	if _, err := buildHetznerWGConf(bad, "eth0"); err == nil {
		t.Fatal("ruvds_wg_ip with a line break must be rejected")
	}

	if _, err := buildHetznerWGConf(base, "eth0; id"); err == nil {
		t.Fatal("interface name with shell characters must be rejected")
	}
}

func TestBuildHetznerWGConf_AcceptsAddresses(t *testing.T) {
	conf, err := buildHetznerWGConf(database.WireGuardConfig{
		HetznerWGIP: "10.8.0.1", RuVDSWGIP: "10.8.0.2", HetznerPrivateKey: "priv", RuVDSPublicKey: "pub",
	}, "eth0")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Address = 10.8.0.1/24", "AllowedIPs = 10.8.0.2/32", "-o eth0 -j MASQUERADE"} {
		if !strings.Contains(conf, want) {
			t.Fatalf("missing %q in:\n%s", want, conf)
		}
	}
}
