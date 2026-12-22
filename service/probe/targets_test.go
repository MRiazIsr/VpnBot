package probe

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"vpnbot/database"
)

func byID(ts []Target) map[string]Target {
	m := map[string]Target{}
	for _, t := range ts {
		m[t.ID] = t
	}
	return m
}

// Через порт профиля со своим SNI качаем данные на каждом адресе входа; в порт
// с чужим SNI только стучимся; то, что браузеру недоступно, в список не попадает.
func TestBuildTargets(t *testing.T) {
	cfg := Config{Host: "www.site.test", EntryHosts: []string{"www.site.test", "m2.site.test"}, TunnelURL: "https://api.test:8443"}
	inbounds := []database.InboundConfig{
		{Tag: "MSK-TCP", Protocol: "vless", ListenPort: 2063, SNI: "site.test", Enabled: true, Hidden: true},
		{Tag: "MSK-TCP-2", Protocol: "vless", ListenPort: 2063, SNI: "site.test", Enabled: true},
		{Tag: "DE-XHTTP", Protocol: "vless", ListenPort: 2056, SNI: "yastatic.net", Enabled: true},
		{Tag: "OFF", Protocol: "vless", ListenPort: 2058, SNI: "site.test", Enabled: false},
		{Tag: "XDNS", Protocol: "xdns", ListenPort: 53, Enabled: true},
		{Tag: "HY2", Protocol: "hysteria2", ListenPort: 2059, Enabled: true},
		{Tag: "MASK", Protocol: "mask", ListenPort: 2071, Enabled: true},
		{Tag: "STLS", Protocol: "shadowtls", ListenPort: 8446, Enabled: true},
	}

	got := BuildTargets(cfg, inbounds, []Target{{ID: "vk-storage", URL: "https://storage.test/a.png", Mode: ModeImg, Kind: KindExtra}})
	m := byID(got)
	if len(m) != len(got) {
		t.Fatalf("в списке есть цели с одинаковым id: %+v", got)
	}

	if got[0].ID != "tunnel" || got[0].URL != "https://api.test:8443/check/blob.bin" || got[0].Mode != ModeBytes || got[0].Kind != KindTunnel {
		t.Errorf("первой должна идти цель туннеля, получили %+v", got[0])
	}
	want := map[string]Target{
		"ru:ya.ru":                {URL: "https://ya.ru/", Mode: ModeReach, Kind: KindRU},
		"ru:vk.com":               {URL: "https://vk.com/", Mode: ModeReach, Kind: KindRU},
		"world:wikipedia.org":     {URL: "https://www.wikipedia.org/", Mode: ModeReach, Kind: KindWorld},
		"world:github.com":        {URL: "https://github.com/", Mode: ModeReach, Kind: KindWorld},
		"entry:www.site.test:443": {URL: "https://www.site.test/check/blob.bin", Mode: ModeBytes, Kind: KindEntry},
		"entry:m2.site.test:443":  {URL: "https://m2.site.test/check/blob.bin", Mode: ModeBytes, Kind: KindEntry},
		"port:www.site.test:2063": {URL: "https://www.site.test:2063/check/blob.bin", Mode: ModeBytes, Kind: KindPort, Label: "MSK-TCP"},
		"port:m2.site.test:2063":  {URL: "https://m2.site.test:2063/check/blob.bin", Mode: ModeBytes, Kind: KindPort, Label: "MSK-TCP"},
		"port:www.site.test:2056": {URL: "https://www.site.test:2056/", Mode: ModeKnock, Kind: KindPort, Label: "DE-XHTTP"},
		"port:www.site.test:8446": {URL: "https://www.site.test:8446/", Mode: ModeKnock, Kind: KindPort, Label: "STLS"},
		"vk-storage":              {URL: "https://storage.test/a.png", Mode: ModeImg, Kind: KindExtra},
	}
	for id, w := range want {
		g, ok := m[id]
		if !ok {
			t.Errorf("нет цели %q", id)
			continue
		}
		w.ID = id
		if g != w {
			t.Errorf("цель %q = %+v, ждали %+v", id, g, w)
		}
	}
	if len(got) != len(want)+1 {
		t.Errorf("целей %d, ждали %d: лишние попали в список: %+v", len(got), len(want)+1, got)
	}
	for _, id := range []string{"port:m2.site.test:2056", "port:www.site.test:2058", "port:www.site.test:53", "port:www.site.test:2059", "port:www.site.test:2071"} {
		if _, ok := m[id]; ok {
			t.Errorf("цели %q быть не должно", id)
		}
	}

	cfg.TunnelURL = ""
	if _, ok := byID(BuildTargets(cfg, inbounds, nil))["tunnel"]; ok {
		t.Error("без PROBE_TUNNEL_URL цели туннеля быть не должно")
	}
}

// Файл своих целей правят руками на сервере: его ошибка не должна ронять выдачу.
func TestLoadExtra_BrokenFileGivesNil(t *testing.T) {
	dir := t.TempDir()
	if got := LoadExtra(""); got != nil {
		t.Errorf("пустой путь: %+v", got)
	}
	if got := LoadExtra(filepath.Join(dir, "none.json")); got != nil {
		t.Errorf("нет файла: %+v", got)
	}
	broken := filepath.Join(dir, "broken.json")
	os.WriteFile(broken, []byte("{oops"), 0o600)
	if got := LoadExtra(broken); got != nil {
		t.Errorf("испорченный файл: %+v", got)
	}

	mixed := filepath.Join(dir, "mixed.json")
	os.WriteFile(mixed, []byte(`[
		{"id":"plain","url":"http://plain.test/a","mode":"img"},
		{"id":"","url":"https://noid.test/a","mode":"img"},
		{"id":"ftp","url":"https://ftp.test/a","mode":"ftp"},
		{"id":"good","url":"https://good.test/a.png","mode":"img","kind":"whatever"},
		{"id":"ru-extra","url":"https://ru.test/","mode":"reach","kind":"control_ru"}
	]`), 0o600)
	got := LoadExtra(mixed)
	if len(got) != 2 {
		t.Fatalf("ждали две годные цели, получили %+v", got)
	}
	if got[0] != (Target{ID: "good", URL: "https://good.test/a.png", Mode: ModeImg, Kind: KindExtra}) {
		t.Errorf("годная цель = %+v", got[0])
	}
	if got[1].Kind != KindRU {
		t.Errorf("контрольную цель из файла надо оставить контрольной: %+v", got[1])
	}
}

func TestLoadExtra_CapsCount(t *testing.T) {
	path := filepath.Join(t.TempDir(), "many.json")
	body := "["
	for i := 0; i < 40; i++ {
		if i > 0 {
			body += ","
		}
		body += fmt.Sprintf(`{"id":"t%d","url":"https://x.test/","mode":"reach"}`, i)
	}
	os.WriteFile(path, []byte(body+"]"), 0o600)
	if got := LoadExtra(path); len(got) != 32 {
		t.Errorf("ждали не больше 32 целей, получили %d", len(got))
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("PROBE_HOST", " HTTPS://WWW.Site.Test/ ")
	t.Setenv("PROBE_ENTRY_HOSTS", "")
	t.Setenv("PROBE_TUNNEL_URL", "https://api.test:8443/ ")
	t.Setenv("PROBE_TARGETS_PATH", " /etc/vpnbot/probe-targets.json ")
	cfg := ConfigFromEnv()
	if cfg.Host != "www.site.test" || !cfg.Enabled() {
		t.Errorf("Host = %q", cfg.Host)
	}
	if len(cfg.EntryHosts) != 1 || cfg.EntryHosts[0] != "www.site.test" {
		t.Errorf("EntryHosts = %v, ждали один основной хост", cfg.EntryHosts)
	}
	if cfg.TunnelURL != "https://api.test:8443" {
		t.Errorf("TunnelURL = %q", cfg.TunnelURL)
	}
	if cfg.ExtraPath != "/etc/vpnbot/probe-targets.json" {
		t.Errorf("ExtraPath = %q", cfg.ExtraPath)
	}

	t.Setenv("PROBE_ENTRY_HOSTS", "www.site.test, M2.site.test ,,")
	if got := ConfigFromEnv().EntryHosts; len(got) != 2 || got[1] != "m2.site.test" {
		t.Errorf("EntryHosts = %v", got)
	}

	t.Setenv("PROBE_HOST", "")
	if ConfigFromEnv().Enabled() {
		t.Error("без PROBE_HOST зонд должен быть выключен")
	}
}

// Список профилей нужен, чтобы человек назвал включённый: скрытых ему не выдавали.
func TestProfiles(t *testing.T) {
	got := Profiles([]database.InboundConfig{
		{Tag: "DE-WL", DisplayName: "Германия", Enabled: true},
		{Tag: "RU-TCP", Enabled: true},
		{Tag: "MSK-TCP", Enabled: true, Hidden: true},
		{Tag: "OLD", Enabled: false},
	})
	if len(got) != 2 || got[0] != "Германия" || got[1] != "RU-TCP" {
		t.Errorf("Profiles = %v", got)
	}
}
