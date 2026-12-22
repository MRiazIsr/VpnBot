package service

import (
	"encoding/json"
	"strings"
	"testing"

	"vpnbot/database"

	"github.com/v2fly/v2ray-core/v4/app/stats/command"
)

func xrayEntryFixture() ([]database.InboundConfig, []database.User) {
	inbounds := []database.InboundConfig{
		{Tag: "RU-X-XHTTP", Protocol: "vless", Engine: "xray", ListenPort: 2063, TLSType: "reality", Transport: "xhttp",
			ServiceName: "/3f9a1c7e2b40", SNI: "moskva.live", UserType: "new", Enabled: true,
			RealityPrivateKey: "priv-x", RealityPublicKey: "pub-x", RealityShortIDs: database.JSONStringArray{"0123456789abcdef"}},
		{Tag: "RU-X-TCP", Protocol: "vless", Engine: "xray", ListenPort: 2064, TLSType: "reality", Flow: "xtls-rprx-vision",
			SNI: "moskva.live", UserType: "legacy", Enabled: true,
			RealityPrivateKey: "priv-t", RealityPublicKey: "pub-t", RealityShortIDs: database.JSONStringArray{"fedcba9876543210"}},
		{Tag: "DE-XHTTP", Protocol: "vless", ListenPort: 2056, TLSType: "reality", Transport: "xhttp", SNI: "yastatic.net", UserType: "new", Enabled: true},
	}
	users := []database.User{
		{Username: "alice", UUID: "550e8400-e29b-41d4-a716-446655440000"},
		{Username: "bob", UUID: "6ba7b810-9dad-41d1-80b4-00c04fd430c8"},
	}
	return inbounds, users
}

type xrayParsed struct {
	Log      map[string]any `json:"log"`
	Inbounds []struct {
		Tag      string `json:"tag"`
		Listen   string `json:"listen"`
		Port     int    `json:"port"`
		Protocol string `json:"protocol"`
		Settings struct {
			Clients []struct {
				ID    string `json:"id"`
				Email string `json:"email"`
				Flow  string `json:"flow"`
			} `json:"clients"`
		} `json:"settings"`
		StreamSettings struct {
			Network  string `json:"network"`
			Security string `json:"security"`
			Reality  struct {
				Target      string   `json:"target"`
				ServerNames []string `json:"serverNames"`
				PrivateKey  string   `json:"privateKey"`
				ShortIDs    []string `json:"shortIds"`
			} `json:"realitySettings"`
			XHTTP struct {
				Path string `json:"path"`
			} `json:"xhttpSettings"`
		} `json:"streamSettings"`
	} `json:"inbounds"`
	Outbounds []struct {
		Tag      string `json:"tag"`
		Protocol string `json:"protocol"`
		Settings struct {
			Vnext []struct {
				Address string `json:"address"`
				Port    int    `json:"port"`
				Users   []struct {
					ID string `json:"id"`
				} `json:"users"`
			} `json:"vnext"`
			Servers []struct {
				Address string `json:"address"`
				Port    int    `json:"port"`
			} `json:"servers"`
		} `json:"settings"`
		StreamSettings struct {
			Sockopt struct {
				DialerProxy string `json:"dialerProxy"`
			} `json:"sockopt"`
		} `json:"streamSettings"`
	} `json:"outbounds"`
	Routing struct {
		DomainStrategy string `json:"domainStrategy"`
		Rules          []struct {
			InboundTag  []string `json:"inboundTag"`
			IP          []string `json:"ip"`
			Domain      []string `json:"domain"`
			OutboundTag string   `json:"outboundTag"`
		} `json:"rules"`
	} `json:"routing"`
}

func parseXray(t *testing.T, raw []byte) xrayParsed {
	t.Helper()
	var c xrayParsed
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("config is not JSON: %v\n%s", err, raw)
	}
	return c
}

func TestServedBySingBox_XrayEngineIsNot(t *testing.T) {
	if servedBySingBox(database.InboundConfig{Tag: "RU-X", Protocol: "vless", Engine: "xray"}) {
		t.Fatal("an inbound served by Xray must not be generated into sing-box as well: both would bind the same port")
	}
	if !servedBySingBox(database.InboundConfig{Tag: "DE", Protocol: "vless"}) {
		t.Fatal("ordinary vless inbound must stay in sing-box")
	}
}

// Вход на Xray: Reality завершается на российском узле, цель рукопожатия —
// локальный сайт, у каждого пользователя свой UUID и имя для счётчиков.
func TestBuildXrayRuVDSConfig_EntryInbounds(t *testing.T) {
	inbounds, users := xrayEntryFixture()
	raw, err := buildXrayRuVDSConfig(inbounds, users, "11111111-2222-4333-8444-555555555555")
	if err != nil {
		t.Fatal(err)
	}
	c := parseXray(t, raw)

	byTag := map[string]int{}
	for i, ib := range c.Inbounds {
		byTag[ib.Tag] = i
	}
	if _, ok := byTag["DE-XHTTP"]; ok {
		t.Fatal("a sing-box inbound leaked into the Xray config")
	}
	x := c.Inbounds[byTag["RU-X-XHTTP"]]
	if x.Port != 2063 || x.Protocol != "vless" || x.StreamSettings.Network != "xhttp" || x.StreamSettings.Security != "reality" {
		t.Fatalf("xhttp inbound is wrong: %+v", x)
	}
	if x.StreamSettings.Reality.Target != "127.0.0.1:8443" || len(x.StreamSettings.Reality.ServerNames) != 1 || x.StreamSettings.Reality.ServerNames[0] != "moskva.live" {
		t.Fatalf("Reality must hand strangers to the local site under the inbound's SNI: %+v", x.StreamSettings.Reality)
	}
	if x.StreamSettings.Reality.PrivateKey != "priv-x" || x.StreamSettings.Reality.ShortIDs[0] != "0123456789abcdef" || x.StreamSettings.XHTTP.Path != "/3f9a1c7e2b40" {
		t.Fatalf("keys or path lost: %+v", x.StreamSettings)
	}
	if len(x.Settings.Clients) != 2 || x.Settings.Clients[0].ID != users[0].UUID || x.Settings.Clients[0].Email != "alice" || x.Settings.Clients[0].Flow != "" {
		t.Fatalf("xhttp clients are wrong (flow must be empty: Vision works only over TCP): %+v", x.Settings.Clients)
	}
	tcp := c.Inbounds[byTag["RU-X-TCP"]]
	if tcp.StreamSettings.Network != "tcp" || len(tcp.Settings.Clients) != 2 || tcp.Settings.Clients[1].Flow != "xtls-rprx-vision" || tcp.Settings.Clients[1].Email != "bob" {
		t.Fatalf("tcp inbound must carry Vision for every user: %+v", tcp)
	}
	// Без "access" Xray пишет каждое соединение в stdout, то есть в journald:
	// адрес клиента, сайт и имя пользователя (найдено на проде 22.12.2026).
	if c.Log["access"] != "none" {
		t.Fatalf("access log must be switched off explicitly on the Russian node, got %v", c.Log["access"])
	}
}

// Xray сам трафик наружу не выпускает: он только делит его между двумя
// sing-box, у которых стоят запреты. Иначе домен с адресом 127.0.0.1
// проходил бы мимо запрета локальных адресов.
func TestBuildXrayRuVDSConfig_HandsTrafficToSingBoxHops(t *testing.T) {
	inbounds, users := xrayEntryFixture()
	const hop = "11111111-2222-4333-8444-555555555555"
	raw, err := buildXrayRuVDSConfig(inbounds, users, hop)
	if err != nil {
		t.Fatal(err)
	}
	c := parseXray(t, raw)

	if c.Outbounds[0].Tag != "exit" {
		t.Fatalf("first outbound is the default one and must be the foreign exit, got %q", c.Outbounds[0].Tag)
	}
	out := map[string]int{}
	for i, o := range c.Outbounds {
		out[o.Tag] = i
		if o.Protocol == "freedom" {
			t.Fatalf("outbound %q lets Xray reach the network by itself", o.Tag)
		}
	}
	exit, ru, leg := c.Outbounds[out["exit"]], c.Outbounds[out["ru"]], c.Outbounds[out["leg"]]
	if exit.Protocol != "vless" || exit.Settings.Vnext[0].Address != "127.0.0.1" || exit.Settings.Vnext[0].Port != XrayExitHopPort ||
		exit.Settings.Vnext[0].Users[0].ID != hop || exit.StreamSettings.Sockopt.DialerProxy != "leg" {
		t.Fatalf("exit must be the Hetzner hop reached through the backhaul leg: %+v", exit)
	}
	if ru.Protocol != "vless" || ru.Settings.Vnext[0].Address != "127.0.0.1" || ru.Settings.Vnext[0].Port != XrayRuHopPort ||
		ru.Settings.Vnext[0].Users[0].ID != hop || ru.StreamSettings.Sockopt.DialerProxy != "" {
		t.Fatalf("ru must be the local sing-box hop, dialled directly: %+v", ru)
	}
	if leg.Protocol != "socks" || leg.Settings.Servers[0].Address != "127.0.0.1" || leg.Settings.Servers[0].Port != XrayLegSocksPort {
		t.Fatalf("leg must be the relay selector: %+v", leg)
	}

	if c.Routing.DomainStrategy != "AsIs" {
		t.Fatalf("Xray must not resolve names on the Russian node, got %q", c.Routing.DomainStrategy)
	}
	privateAt, ruAt := -1, -1
	for i, r := range c.Routing.Rules {
		if len(r.IP) == 1 && r.IP[0] == "geoip:private" && r.OutboundTag == "block" {
			privateAt = i
		}
		if r.OutboundTag == "ru" && ruAt < 0 {
			ruAt = i
		}
	}
	if privateAt < 0 || ruAt < 0 || privateAt > ruAt {
		t.Fatalf("private addresses must be blocked before anything is sent to ru (private at %d, ru at %d)", privateAt, ruAt)
	}
	joined := string(raw)
	for _, want := range []string{`"geosite:category-ru"`, `"geoip:ru"`} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %s rule", want)
		}
	}
}

func TestBuildXrayRuVDSConfig_RejectsWhatXrayEntryCannotServe(t *testing.T) {
	_, users := xrayEntryFixture()
	base := database.InboundConfig{Tag: "RU-X", Protocol: "vless", Engine: "xray", ListenPort: 2063, TLSType: "reality",
		SNI: "moskva.live", RealityPrivateKey: "p", RealityShortIDs: database.JSONStringArray{"ab"}}

	grpc := base
	grpc.Transport = "grpc"
	noKey := base
	noKey.RealityPrivateKey = ""
	noSNI := base
	noSNI.SNI = ""
	cert := base
	cert.TLSType = "certificate"
	for name, ib := range map[string]database.InboundConfig{"grpc transport": grpc, "no private key": noKey, "no sni": noSNI, "certificate tls": cert} {
		if out, err := buildXrayRuVDSConfig([]database.InboundConfig{ib}, users, "h"); err == nil {
			t.Errorf("%s must be rejected, got config:\n%s", name, out)
		}
	}
}

// Без входов на Xray конфиг остаётся прежним: только маски.
func TestBuildXrayRuVDSConfig_MaskOnlyIsUnchanged(t *testing.T) {
	inbounds := []database.InboundConfig{
		{Tag: "RU-TCP", Protocol: "vless", ListenPort: 2060, Enabled: true},
		{Tag: "RU-MASK", Protocol: "mask", ListenPort: 2071, MaskInnerTag: "RU-TCP", MaskJSON: `{"tcp":[{"type":"sudoku"}]}`, Enabled: true},
	}
	want, err := buildXrayConfig(inbounds)
	if err != nil {
		t.Fatal(err)
	}
	got, err := buildXrayRuVDSConfig(inbounds, nil, "h")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("mask-only config changed:\n%s", got)
	}
	if none, _ := buildXrayRuVDSConfig([]database.InboundConfig{inbounds[0]}, nil, "h"); none != nil {
		t.Fatalf("no Xray inbounds must give nil (service stops), got %s", none)
	}
}

// Маска пересылает поток во внутренний вход sing-box на loopback. В полном
// конфиге по умолчанию стоит зарубежный выход, а локальные адреса закрыты —
// маске нужен свой прямой путь.
func TestBuildXrayRuVDSConfig_MaskKeepsItsLocalPath(t *testing.T) {
	inbounds, users := xrayEntryFixture()
	inbounds = append(inbounds,
		database.InboundConfig{Tag: "RU-TCP", Protocol: "vless", ListenPort: 2060, Enabled: true},
		database.InboundConfig{Tag: "RU-MASK", Protocol: "mask", ListenPort: 2071, MaskInnerTag: "RU-TCP", MaskJSON: `{"tcp":[{"type":"sudoku"}]}`, Enabled: true})
	raw, err := buildXrayRuVDSConfig(inbounds, users, "h")
	if err != nil {
		t.Fatal(err)
	}
	c := parseXray(t, raw)
	maskAt, privateAt, local := -1, -1, ""
	for i, r := range c.Routing.Rules {
		if len(r.InboundTag) == 1 && r.InboundTag[0] == "RU-MASK" {
			maskAt, local = i, r.OutboundTag
		}
		if len(r.IP) == 1 && r.IP[0] == "geoip:private" {
			privateAt = i
		}
	}
	if maskAt < 0 || maskAt > privateAt {
		t.Fatalf("mask rule must precede the private-address block (mask at %d, private at %d)", maskAt, privateAt)
	}
	for _, o := range c.Outbounds {
		if o.Tag == local && o.Protocol != "freedom" {
			t.Fatalf("mask must leave through a direct outbound, got %q", o.Protocol)
		}
	}
}

func TestHopUUID_StableAndTiedToSecret(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	a, b := hopUUID(), hopUUID()
	if a != b {
		t.Fatal("hop UUID must be stable: both servers get it from separate config builds")
	}
	if len(a) != 36 || a[14] != '4' || !strings.ContainsRune("89ab", rune(a[19])) {
		t.Fatalf("not a version-4-shaped UUID: %q", a)
	}
	t.Setenv("JWT_SECRET", "another-secret-another-secret-123")
	if hopUUID() == a {
		t.Fatal("hop UUID must change with the secret")
	}
}

// Внутренний вход на Hetzner принимает трафик от Xray и выпускает его под
// общими запретами. Нужен, только когда есть входы на Xray.
func TestBuildSingBoxConfig_ExitHopOnlyWithXrayEntry(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	inbounds, users := xrayEntryFixture()

	hasHop := func(cfg SingBoxConfig) (bool, string) {
		b, _ := json.Marshal(cfg)
		var parsed struct {
			Inbounds []map[string]any `json:"inbounds"`
		}
		json.Unmarshal(b, &parsed)
		for _, ib := range parsed.Inbounds {
			if ib["tag"] == "xray-exit" {
				return true, string(b)
			}
			if ib["tag"] == "RU-X-XHTTP" || ib["tag"] == "RU-X-TCP" {
				t.Fatalf("Xray-served inbound %v generated into sing-box", ib["tag"])
			}
		}
		return false, string(b)
	}

	ok, raw := hasHop(buildSingBoxConfig(inbounds, users, nil, ""))
	if !ok {
		t.Fatalf("exit hop missing:\n%s", raw)
	}
	for _, want := range []string{`"listen":"127.0.0.1"`, `"listen_port":2070`, hopUUID()} {
		if !strings.Contains(raw, want) {
			t.Fatalf("exit hop lacks %s:\n%s", want, raw)
		}
	}
	if ok, _ := hasHop(buildSingBoxConfig(inbounds[2:], users, nil, "")); ok {
		t.Fatal("no Xray entry inbounds: the hop must not be opened")
	}
}

func TestGenerateRuVDSConfig_RuHopOnlyWithXrayEntry(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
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
	if strings.Contains(string(b), `"xray-ru"`) {
		t.Fatal("ru hop opened without any Xray entry inbound")
	}

	database.DB.Create(&database.InboundConfig{Tag: "RU-X-TCP", Protocol: "vless", Engine: "xray", ListenPort: 2064, TLSType: "reality", Enabled: true})
	b, err = GenerateRuVDSConfig()
	if err != nil {
		t.Fatal(err)
	}
	raw := string(b)
	if !strings.Contains(raw, `"xray-ru"`) || !strings.Contains(raw, hopUUID()) || strings.Contains(raw, `"RU-X-TCP"`) {
		t.Fatalf("ru hop must be present and the Xray inbound absent:\n%s", raw)
	}
	assertLocalDestBlocked(t, b)
}

// Счётчик служебного входа API — не трафик пользователей.
func TestWithoutInboundStat_DropsOnlyThatInbound(t *testing.T) {
	got := withoutInboundStat([]*command.Stat{
		stat("inbound>>>api-in>>>traffic>>>uplink", 10),
		stat("inbound>>>RU-X-TCP>>>traffic>>>downlink", 20),
		stat("user>>>alice>>>traffic>>>uplink", 30),
	}, "api-in")
	if len(got) != 2 || got[0].Name != "inbound>>>RU-X-TCP>>>traffic>>>downlink" || got[1].Name != "user>>>alice>>>traffic>>>uplink" {
		t.Fatalf("got %v", got)
	}
}

// Пользователей добавляют через API Xray (`xray api adu`), а не перезапуском:
// для этого в конфиге должен быть включён HandlerService.
func TestBuildXrayRuVDSConfig_EnablesUserAPI(t *testing.T) {
	inbounds, users := xrayEntryFixture()
	raw, err := buildXrayRuVDSConfig(inbounds, users, "11111111-2222-4333-8444-555555555555")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		API struct {
			Services []string `json:"services"`
		} `json:"api"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	if strings.Join(c.API.Services, ",") != "HandlerService,StatsService" {
		t.Fatalf("api services = %v, want HandlerService and StatsService", c.API.Services)
	}
}

func xrayConfigFor(t *testing.T, inbounds []database.InboundConfig, users []database.User) []byte {
	t.Helper()
	raw, err := buildXrayRuVDSConfig(inbounds, users, "11111111-2222-4333-8444-555555555555")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// Новый пользователь — единственное отличие конфигов: Xray не перезапускаем,
// а файл для `xray api adu` несёт только его, по одному разу на каждый вход.
func TestXrayAddedUsers_NewUserOnly(t *testing.T) {
	inbounds, users := xrayEntryFixture()
	carol := database.User{Username: "carol", UUID: "7c9e6679-7425-40de-944b-e07fc1f90ae7"}
	add, n, ok := xrayAddedUsers(xrayConfigFor(t, inbounds, users), xrayConfigFor(t, inbounds, append(users, carol)))
	if !ok || n != 2 {
		t.Fatalf("ok=%v n=%d, want a hot add of 2 clients (one per Xray inbound)", ok, n)
	}
	c := parseXray(t, add)
	if len(c.Inbounds) != 2 {
		t.Fatalf("adu file must list both Xray inbounds and nothing else, got %d", len(c.Inbounds))
	}
	for _, ib := range c.Inbounds {
		if ib.Protocol != "vless" || ib.Port == 0 || len(ib.Settings.Clients) != 1 ||
			ib.Settings.Clients[0].ID != carol.UUID || ib.Settings.Clients[0].Email != "carol" {
			t.Fatalf("inbound %q must carry only the new user: %+v", ib.Tag, ib)
		}
		if wantFlow := map[string]string{"RU-X-TCP": "xtls-rprx-vision"}[ib.Tag]; ib.Settings.Clients[0].Flow != wantFlow {
			t.Fatalf("inbound %q: flow = %q, want %q", ib.Tag, ib.Settings.Clients[0].Flow, wantFlow)
		}
	}
	if strings.Contains(string(add), users[0].UUID) || strings.Contains(string(add), "priv-x") {
		t.Fatal("adu file must not repeat existing users or Reality keys")
	}
}

func TestXrayAddedUsers_SameConfig(t *testing.T) {
	inbounds, users := xrayEntryFixture()
	cfg := xrayConfigFor(t, inbounds, users)
	if _, n, ok := xrayAddedUsers(cfg, cfg); !ok || n != 0 {
		t.Fatalf("ok=%v n=%d, want ok with nothing to add", ok, n)
	}
}

// Всё, что не «только новые пользователи», требует перезапуска. Удаление —
// тоже: `xray api rmu` не рвёт уже открытые соединения удалённого
// пользователя (стенд 22.12.2026), а блокировка должна отрезать сразу.
func TestXrayAddedUsers_RestartCases(t *testing.T) {
	inbounds, users := xrayEntryFixture()
	old := xrayConfigFor(t, inbounds, users)
	carol := database.User{Username: "carol", UUID: "7c9e6679-7425-40de-944b-e07fc1f90ae7"}

	rekeyed := []database.User{users[0], {Username: "bob", UUID: carol.UUID}}
	otherKey := append([]database.InboundConfig{}, inbounds...)
	otherKey[0].RealityPrivateKey = "priv-new"

	cases := map[string][]byte{
		"user removed":                    xrayConfigFor(t, inbounds, users[:1]),
		"user got a new UUID":             xrayConfigFor(t, inbounds, rekeyed),
		"inbound changed and user added":  xrayConfigFor(t, otherKey, append(users, carol)),
		"inbound removed":                 xrayConfigFor(t, inbounds[1:], users),
		"new config is not JSON":          []byte("{"),
		"user added, api not enabled yet": xrayConfigFor(t, inbounds, append(users, carol)),
	}
	for name, newCfg := range cases {
		oldCfg := old
		if name == "user added, api not enabled yet" {
			// Конфиг, выложенный до этой правки: без HandlerService.
			oldCfg = []byte(strings.Replace(string(old), `"HandlerService",`, "", 1))
			if string(oldCfg) == string(old) {
				t.Fatal("fixture: HandlerService not found in the generated config")
			}
		}
		if _, _, ok := xrayAddedUsers(oldCfg, newCfg); ok {
			t.Errorf("%s: must fall back to a restart", name)
		}
	}
}
