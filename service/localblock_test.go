package service

import (
	"encoding/json"
	"testing"

	"vpnbot/database"
)

// Клиент VPN не должен доставать до адресов самого сервера: API на loopback,
// панель управления Caddy, мосты docker. Порядок правил важен:
//   - resolve раньше запрета, иначе запрет обходится именем (localhost);
//   - запрет раньше правил инбаундов, иначе инбаунд с ExitOutbound="direct"
//     уходит в outbound, не дойдя до запрета.
//
// Оба условия проверены на боевом sing-box 22.12.2026.
func assertLocalDestBlocked(t *testing.T, raw []byte) {
	t.Helper()
	var cfg struct {
		Route struct {
			Rules []map[string]any `json:"rules"`
		} `json:"route"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	resolveAt, rejectAt, inboundAt := -1, -1, -1
	for i, r := range cfg.Route.Rules {
		if r["action"] == "resolve" && resolveAt < 0 {
			resolveAt = i
		}
		if r["action"] == "reject" && anyListHas(r["ip_cidr"], "127.0.0.0/8") && rejectAt < 0 {
			rejectAt = i
			for _, want := range []string{"::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "fc00::/7"} {
				if !anyListHas(r["ip_cidr"], want) {
					t.Fatalf("local-destination reject rule lacks %s: %v", want, r["ip_cidr"])
				}
			}
		}
		if _, ok := r["inbound"]; ok && inboundAt < 0 {
			inboundAt = i
		}
	}
	if inboundAt < 0 {
		t.Fatalf("test config must contain a per-inbound rule: %s", raw)
	}
	if rejectAt < 0 {
		t.Fatalf("no reject rule for local destinations (127.0.0.0/8): %s", raw)
	}
	if resolveAt < 0 || resolveAt > rejectAt {
		t.Fatalf("names must be resolved before the local-destination reject (resolve at %d, reject at %d)", resolveAt, rejectAt)
	}
	if inboundAt < rejectAt {
		t.Fatalf("per-inbound rule at %d comes before the local-destination reject at %d: that inbound skips the block", inboundAt, rejectAt)
	}
}

func TestBuildSingBoxConfig_BlocksLocalDestinations(t *testing.T) {
	ib := database.InboundConfig{
		Tag: "RU-TCP", Protocol: "vless", ListenPort: 2060, TLSType: "reality",
		UserType: "new", Enabled: true, ExitOutbound: "direct",
	}
	b, err := json.Marshal(buildSingBoxConfig([]database.InboundConfig{ib}, nil, nil, ""))
	if err != nil {
		t.Fatal(err)
	}
	assertLocalDestBlocked(t, b)
}

func TestGenerateRuVDSConfig_BlocksLocalDestinations(t *testing.T) {
	newTrafficTestDB(t)
	if err := database.DB.AutoMigrate(&database.WireGuardConfig{}, &database.InboundConfig{}); err != nil {
		t.Fatal(err)
	}
	database.DB.Create(&database.WireGuardConfig{Enabled: true, RuVDSPrivateKey: "priv", HetznerPublicKey: "pub"})
	database.DB.Create(&database.InboundConfig{Tag: "RU-TCP", Protocol: "vless", ListenPort: 2060, TLSType: "reality", Enabled: true, ExitOutbound: "direct"})

	b, err := GenerateRuVDSConfig()
	if err != nil {
		t.Fatal(err)
	}
	assertLocalDestBlocked(t, b)
}

// На российском узле не ведётся журнал соединений: уровень info пишет адрес
// клиента, пользователя и назначение, а на этом сервере есть агент хостера
// с правами root.
func TestGenerateRuVDSConfig_DoesNotLogConnections(t *testing.T) {
	newTrafficTestDB(t)
	if err := database.DB.AutoMigrate(&database.WireGuardConfig{}, &database.InboundConfig{}); err != nil {
		t.Fatal(err)
	}
	database.DB.Create(&database.WireGuardConfig{Enabled: true, RuVDSPrivateKey: "priv", HetznerPublicKey: "pub"})
	database.DB.Create(&database.InboundConfig{Tag: "RU-TCP", Protocol: "vless", ListenPort: 2060, TLSType: "reality", Enabled: true, ExitOutbound: "direct"})

	b, err := GenerateRuVDSConfig()
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Log struct {
			Level string `json:"level"`
		} `json:"log"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Log.Level != "warn" && cfg.Log.Level != "error" {
		t.Fatalf("RuVDS log level %q records every connection; want warn or error", cfg.Log.Level)
	}
}
