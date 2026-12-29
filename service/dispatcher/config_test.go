package dispatcher

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"vpnbot/database"
	"vpnbot/service/probe"
)

var testTargets = []probe.Target{
	{ID: "tunnel", URL: "https://api.site.test:8443/check/blob.bin", Mode: probe.ModeBytes, Kind: probe.KindTunnel},
	{ID: "ru:ya.ru", URL: "https://ya.ru/", Mode: probe.ModeReach, Kind: probe.KindRU},
	{ID: "entry:www.site.test:443", URL: "https://www.site.test/check/blob.bin", Mode: probe.ModeBytes, Kind: probe.KindEntry},
}

var testSettings = Settings{Hosts: []string{"https://www.site.test"}, SupportURL: "https://t.me/support"}

func TestSettingsFromEnv(t *testing.T) {
	t.Setenv("APP_HOSTS", "https://a.example/, https://b.example")
	t.Setenv("SUPPORT_URL", " https://t.me/support ")
	s := SettingsFromEnv()
	if !reflect.DeepEqual(s.Hosts, []string{"https://a.example", "https://b.example"}) || s.SupportURL != "https://t.me/support" || !s.Enabled() {
		t.Fatalf("настройки: %+v", s)
	}

	for _, empty := range []string{"", " , "} {
		t.Setenv("APP_HOSTS", empty)
		if s := SettingsFromEnv(); s.Enabled() || len(s.Hosts) != 0 {
			t.Errorf("APP_HOSTS=%q: раздел включён: %+v", empty, s)
		}
	}

	// Имя без схемы — частая запись в секретах. Адрес без шифрования не годится:
	// по нему ушёл бы ключ устройства.
	t.Setenv("APP_HOSTS", "c.example, http://plain.example")
	if s := SettingsFromEnv(); !reflect.DeepEqual(s.Hosts, []string{"https://c.example"}) {
		t.Errorf("адреса: %v, ждали только https://c.example", s.Hosts)
	}
}

// Ready — включён ли раздел: нужны и адреса, и секрет, годный для хешей.
func TestReady(t *testing.T) {
	if !Ready(testSettings, testSecret) {
		t.Error("адреса и секрет есть, а раздел выключен")
	}
	if Ready(Settings{}, testSecret) || Ready(testSettings, []byte("short")) {
		t.Error("раздел включён без адресов или с коротким секретом")
	}
}

func TestBuildConfig_ActiveUser(t *testing.T) {
	expiry := time.Date(2027, 1, 14, 0, 0, 0, 0, time.UTC)
	user := database.User{Status: "active", ExpiryDate: &expiry, TrafficUsed: 1000, TrafficLimit: 5000}
	pc := probe.Config{Host: "www.site.test", TunnelURL: "https://api.site.test:8443"}
	links := []string{"vless://a", "vless://b"}
	calls := []string{"olcrtc://b", "olcrtc://a"}

	cfg := BuildConfig(user, 2, links, calls, pc, testTargets, testSettings)

	if !reflect.DeepEqual(cfg.Links, links) {
		t.Errorf("ссылки: %v", cfg.Links)
	}
	if !reflect.DeepEqual(cfg.Calls, calls) {
		t.Errorf("комнаты звонков: %v", cfg.Calls)
	}
	if cfg.Account != (Account{Status: "active", ExpiresAt: &expiry, TrafficUsed: 1000, TrafficLimit: 5000, Devices: 2}) {
		t.Errorf("учётная запись: %+v", cfg.Account)
	}
	if len(cfg.Probe.Targets) != 2 {
		t.Fatalf("целей %d, ждали 2 без tunnel: %+v", len(cfg.Probe.Targets), cfg.Probe.Targets)
	}
	for _, tg := range cfg.Probe.Targets {
		if tg.Kind == probe.KindTunnel {
			t.Error("цель tunnel приложению не нужна: пути оно проверяет само")
		}
	}
	if cfg.Probe.PathURL != "https://api.site.test:8443/check/blob.bin" {
		t.Errorf("path_url = %q", cfg.Probe.PathURL)
	}
	if !reflect.DeepEqual(cfg.Hosts, testSettings.Hosts) || cfg.SupportURL != "https://t.me/support" {
		t.Errorf("адреса %v, поддержка %q", cfg.Hosts, cfg.SupportURL)
	}

	// Имена и числа — договор с приложением: их меняют только вместе с ним.
	raw, _ := json.Marshal(cfg)
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	p, _ := got["probe"].(map[string]any)
	a, _ := got["account"].(map[string]any)
	for name, pair := range map[string][2]any{
		"min_bytes":         {p["min_bytes"], float64(200000)},
		"pause_ms":          {p["pause_ms"], float64(2000)},
		"task_budget_bytes": {p["task_budget_bytes"], float64(2000000)},
		"hold_seconds":      {p["hold_seconds"], float64(300)},
		"retry_seconds":     {p["retry_seconds"], float64(300)},
		"refresh_seconds":   {got["refresh_seconds"], float64(21600)},
		"devices":           {a["devices"], float64(2)},
		"traffic_limit":     {a["traffic_limit"], float64(5000)},
		"expires_at":        {a["expires_at"], "2027-01-14T00:00:00Z"},
		"support_url":       {got["support_url"], "https://t.me/support"},
	} {
		if pair[0] != pair[1] {
			t.Errorf("%s = %v, ждали %v", name, pair[0], pair[1])
		}
	}
	if int64(probe.MinBytes) != cfg.Probe.MinBytes {
		t.Errorf("min_bytes = %d, ждали probe.MinBytes", cfg.Probe.MinBytes)
	}
}

func TestBuildConfig_InactiveUserHasNoLinks(t *testing.T) {
	user := database.User{Status: "banned"}
	cfg := BuildConfig(user, 1, []string{"vless://a"}, []string{"olcrtc://a"}, probe.Config{Host: "www.site.test"}, testTargets, testSettings)
	if cfg.Links == nil || len(cfg.Links) != 0 || cfg.Account.Status != "banned" {
		t.Fatalf("ссылки %v, статус %q", cfg.Links, cfg.Account.Status)
	}
	raw, _ := json.Marshal(cfg)
	if !strings.Contains(string(raw), `"links":[]`) || !strings.Contains(string(raw), `"calls":[]`) || !strings.Contains(string(raw), `"expires_at":null`) {
		t.Errorf("в JSON ждали \"links\":[], \"calls\":[] и \"expires_at\":null: %s", raw)
	}
}

func TestBuildConfig_ProbeOff(t *testing.T) {
	cfg := BuildConfig(database.User{Status: "active"}, 1, nil, nil, probe.Config{}, testTargets, testSettings)
	if cfg.Probe.Targets == nil || len(cfg.Probe.Targets) != 0 || cfg.Probe.PathURL != "" {
		t.Fatalf("зонд выключен, а проба выдана: %+v", cfg.Probe)
	}
	raw, _ := json.Marshal(cfg)
	if !strings.Contains(string(raw), `"targets":[]`) || !strings.Contains(string(raw), `"path_url":""`) || !strings.Contains(string(raw), `"links":[]`) || !strings.Contains(string(raw), `"calls":[]`) {
		t.Errorf("в JSON ждали пустые targets, path_url, links и calls: %s", raw)
	}
}

func TestBuildConfig_PathURLFallsBackToSite(t *testing.T) {
	cfg := BuildConfig(database.User{Status: "active"}, 1, nil, nil, probe.Config{Host: "www.site.test"}, testTargets[1:], testSettings)
	if cfg.Probe.PathURL != "https://www.site.test/check/blob.bin" {
		t.Errorf("path_url = %q, ждали файл выкачки на сайте", cfg.Probe.PathURL)
	}
	if len(cfg.Probe.Targets) != 2 {
		t.Errorf("целей %d, ждали 2", len(cfg.Probe.Targets))
	}
}

// Суточный предел проверок путей приходит с сервера: его меняют без новой версии приложения.
func TestBuildConfig_CheckBudget(t *testing.T) {
	cfg := BuildConfig(database.User{Status: "active"}, 1, nil, nil, probe.Config{}, testTargets, testSettings)
	raw, _ := json.Marshal(cfg)
	if !strings.Contains(string(raw), `"check_budget_bytes":15000000`) {
		t.Errorf("нет предела проверок путей: %s", raw)
	}
}
