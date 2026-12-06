package service

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"vpnbot/database"
)

func TestRouteRule_InboundOmitEmpty(t *testing.T) {
	// Пустой Inbound не должен сериализоваться (backwards compat).
	r := RouteRule{IPCIDR: []string{"10.0.0.0/8"}, Outbound: "block"}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "inbound") {
		t.Fatalf("empty Inbound must be omitted, got: %s", b)
	}
}

func TestRouteRule_InboundSerialized(t *testing.T) {
	r := RouteRule{Inbound: []string{"vless-direct-xhttp"}, Outbound: "direct"}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.Contains(got, `"inbound":["vless-direct-xhttp"]`) {
		t.Fatalf("expected inbound field, got: %s", got)
	}
	if !strings.Contains(got, `"outbound":"direct"`) {
		t.Fatalf("expected outbound=direct, got: %s", got)
	}
}

func TestLoadExtraOutbound_MissingEnv(t *testing.T) {
	os.Unsetenv("EXTRA_OUTBOUND_JSON_PATH")
	got, err := loadExtraOutbound()
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("expected nil when env missing, got %v", got)
	}
}

func TestLoadExtraOutbound_ReadsFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wg.json")
	content := `{"type":"wireguard","tag":"wg-out","server":"1.2.3.4","server_port":51820}`
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EXTRA_OUTBOUND_JSON_PATH", path)

	got, err := loadExtraOutbound()
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("expected non-nil outbound")
	}
	if got["tag"] != "wg-out" {
		t.Fatalf("expected tag=wg-out, got %v", got["tag"])
	}
}

func TestLoadExtraOutbound_MissingFileIsError(t *testing.T) {
	t.Setenv("EXTRA_OUTBOUND_JSON_PATH", "/nonexistent/wg.json")
	_, err := loadExtraOutbound()
	if err == nil {
		t.Fatal("expected error for missing file")
	}
}

func TestSingBoxConfig_OutboundsMixedTypes(t *testing.T) {
	cfg := SingBoxConfig{
		Outbounds: []any{
			map[string]any{"type": "wireguard", "tag": "wg-out", "server": "1.2.3.4"},
			OutboundConfig{Type: "direct", Tag: "direct"},
		},
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.Contains(got, `"tag":"wg-out"`) {
		t.Fatalf("expected wg-out, got %s", got)
	}
	if !strings.Contains(got, `"tag":"direct"`) {
		t.Fatalf("expected direct, got %s", got)
	}
}

func TestBuildSingBoxConfig_NoExtraOutbound(t *testing.T) {
	cfg := buildSingBoxConfig(nil, nil, nil, "")
	if len(cfg.Outbounds) != 2 {
		t.Fatalf("expected 2 outbounds (direct, block), got %d", len(cfg.Outbounds))
	}
	if cfg.Route.Final != "direct" {
		t.Fatalf("expected route.final=direct, got %q", cfg.Route.Final)
	}
}

func TestBuildSingBoxConfig_WithExtraOutbound(t *testing.T) {
	extra := map[string]any{"type": "wireguard", "tag": "wg-out"}
	cfg := buildSingBoxConfig(nil, nil, extra, "wg-out")
	if len(cfg.Outbounds) != 3 {
		t.Fatalf("expected 3 outbounds, got %d", len(cfg.Outbounds))
	}
	first, ok := cfg.Outbounds[0].(map[string]any)
	if !ok || first["tag"] != "wg-out" {
		t.Fatalf("expected first outbound wg-out, got %+v", cfg.Outbounds[0])
	}
	if cfg.Route.Final != "wg-out" {
		t.Fatalf("expected route.final=wg-out, got %q", cfg.Route.Final)
	}
}

func TestBuildSingBoxConfig_PerInboundRule(t *testing.T) {
	ib := database.InboundConfig{
		Tag:               "vless-direct-xhttp",
		Protocol:          "vless",
		ListenPort:        2059,
		TLSType:           "reality",
		Transport:         "xhttp",
		SNI:               "yastatic.net",
		UserType:          "new",
		Enabled:           true,
		ExitOutbound:      "direct",
		RealityPrivateKey: "x", RealityPublicKey: "y",
		RealityShortIDs: database.JSONStringArray{"abcd"},
	}
	cfg := buildSingBoxConfig([]database.InboundConfig{ib}, nil, nil, "")
	n := len(torrentBlockRules())
	if len(cfg.Route.Rules) < n+2 {
		t.Fatalf("expected >=%d rules, got %d", n+2, len(cfg.Route.Rules))
	}
	first := cfg.Route.Rules[n]
	if len(first.Inbound) != 1 || first.Inbound[0] != "vless-direct-xhttp" || first.Outbound != "direct" {
		t.Fatalf("expected first rule after torrent block to route direct-xhttp→direct, got %+v", first)
	}
	found := false
	for _, r := range cfg.Route.Rules {
		if len(r.IPCIDR) > 0 && r.Outbound == "block" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("bogon block rule missing")
	}
}

// assertTorrentBlockFirst — sniff и reject bittorrent обязаны стоять раньше
// любых правил с outbound: action route терминальный, и per-inbound правило,
// стоящее выше, увело бы торрент в direct/wg-out мимо блокировки.
func assertTorrentBlockFirst(t *testing.T, raw []byte) {
	t.Helper()
	var cfg struct {
		Route struct {
			Rules []map[string]any `json:"rules"`
		} `json:"route"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	rules := cfg.Route.Rules
	if len(rules) < 2 {
		t.Fatalf("expected torrent block rules, got %s", raw)
	}
	if rules[0]["action"] != "sniff" || len(rules[0]) != 1 {
		t.Fatalf("rule[0] must be bare {action:sniff}, got %v", rules[0])
	}
	proto, _ := rules[1]["protocol"].([]any)
	if rules[1]["action"] != "reject" || len(proto) != 1 || proto[0] != "bittorrent" {
		t.Fatalf("rule[1] must reject bittorrent, got %v", rules[1])
	}
	if _, ok := rules[1]["outbound"]; ok {
		t.Fatalf("reject rule must not carry outbound, got %v", rules[1])
	}
	if len(rules) < 4 {
		t.Fatalf("expected tracker and port reject rules, got %d rules", len(rules))
	}
	if rules[2]["action"] != "reject" || !anyListHas(rules[2]["domain"], "tracker.opentrackr.org") ||
		!anyListHas(rules[2]["domain_suffix"], "t-ru.org") {
		t.Fatalf("rule[2] must reject tracker domains, got action=%v", rules[2]["action"])
	}
	if _, ok := rules[2]["outbound"]; ok {
		t.Fatalf("tracker reject rule must not carry outbound")
	}
	ports, _ := rules[3]["port"].([]any)
	ranges, _ := rules[3]["port_range"].([]any)
	if rules[3]["action"] != "reject" || !slices.Contains(ports, any(float64(51413))) ||
		!slices.Contains(ports, any(float64(6969))) || len(ranges) != 1 || ranges[0] != "6881:6889" {
		t.Fatalf("rule[3] must reject torrent ports, got %v", rules[3])
	}
	// Только TCP: UDP 51413 попадает в голосовые порты Discord (50000–65535),
	// а UDP-торрент на этих портах и так ловят sniff (uTP, UDP-трекер) и nft (DHT).
	if network, _ := rules[3]["network"].([]any); len(network) != 1 || network[0] != "tcp" {
		t.Fatalf("rule[3] must match tcp only, got network=%v", rules[3]["network"])
	}
	if _, ok := rules[3]["outbound"]; ok {
		t.Fatalf("port reject rule must not carry outbound, got %v", rules[3])
	}
}

// anyListHas — есть ли строка s в JSON-массиве v (после json.Unmarshal в any).
func anyListHas(v any, s string) bool {
	list, _ := v.([]any)
	return slices.Contains(list, any(s))
}

func TestBuildSingBoxConfig_BlocksBitTorrent(t *testing.T) {
	ib := database.InboundConfig{
		Tag: "RU-TCP", Protocol: "vless", ListenPort: 2060, TLSType: "reality",
		UserType: "new", Enabled: true, ExitOutbound: "direct",
	}
	cfg := buildSingBoxConfig([]database.InboundConfig{ib}, nil, nil, "")
	b, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	assertTorrentBlockFirst(t, b)
}

func TestBuildSingBoxConfig_DirectExit_EndToEnd(t *testing.T) {
	users := []database.User{
		{Username: "alice", UUID: "550e8400-e29b-41d4-a716-446655440000"},
	}
	ib := database.InboundConfig{
		Tag:               "vless-direct-xhttp",
		Protocol:          "vless",
		ListenPort:        2059,
		TLSType:           "reality",
		SNI:               "yastatic.net",
		Transport:         "xhttp",
		UserType:          "new",
		Enabled:           true,
		ExitOutbound:      "direct",
		RealityPrivateKey: "priv",
		RealityPublicKey:  "pub",
		RealityShortIDs:   database.JSONStringArray{"abcd1234"},
	}
	cfg := buildSingBoxConfig([]database.InboundConfig{ib}, users, nil, "")

	b, _ := json.Marshal(cfg)
	got := string(b)
	for _, expected := range []string{
		`"tag":"vless-direct-xhttp"`,
		`"listen_port":2059`,
		`"server_name":"yastatic.net"`,
		`"private_key":"priv"`,
		`"inbound":["vless-direct-xhttp"]`,
		`"outbound":"direct"`,
	} {
		if !strings.Contains(got, expected) {
			t.Fatalf("missing %q in generated config: %s", expected, got)
		}
	}
}

func TestMultiplexConfig_PaddingAndMaxStreams(t *testing.T) {
	m := MultiplexConfig{Enabled: true, Padding: true, MaxStreams: 8}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	got := string(b)
	if !strings.Contains(got, `"padding":true`) {
		t.Fatalf("expected padding, got %s", got)
	}
	if !strings.Contains(got, `"max_streams":8`) {
		t.Fatalf("expected max_streams=8, got %s", got)
	}
}

func TestMultiplexConfig_OmitsWhenZero(t *testing.T) {
	m := MultiplexConfig{Enabled: true}
	b, _ := json.Marshal(m)
	got := string(b)
	if strings.Contains(got, "padding") {
		t.Fatalf("expected no padding for zero value, got %s", got)
	}
	if strings.Contains(got, "max_streams") {
		t.Fatalf("expected no max_streams for zero value, got %s", got)
	}
}

func TestBuildSingboxInbound_MuxPadding(t *testing.T) {
	ib := database.InboundConfig{
		Tag:           "vless-direct-xhttp",
		Protocol:      "vless",
		ListenPort:    2059,
		TLSType:       "reality",
		SNI:           "yastatic.net",
		Transport:     "xhttp",
		UserType:      "new",
		Multiplex:     true,
		MuxPadding:    true,
		MuxMaxStreams: 8,
	}
	sb := buildSingboxInbound(ib, nil)
	if sb.Multiplex == nil {
		t.Fatal("expected non-nil Multiplex")
	}
	if !sb.Multiplex.Padding {
		t.Fatal("expected padding=true")
	}
	if sb.Multiplex.MaxStreams != 8 {
		t.Fatalf("expected max_streams=8, got %d", sb.Multiplex.MaxStreams)
	}
}

func TestBuildInboundGroup_ShadowTLS(t *testing.T) {
	ib := database.InboundConfig{
		Tag:               "ru-stls-v3",
		Protocol:          "shadowtls",
		ListenPort:        8446,
		ShadowTLSVersion:  3,
		ShadowTLSPassword: "outer-password",
		CoverDomain:       "gosuslugi.ru",
		InnerMethod:       "2022-blake3-aes-128-gcm",
		InnerPassword:     "inner-password",
		ExitOutbound:      "direct",
	}
	users := []database.User{
		{Username: "alice", UUID: "550e8400-e29b-41d4-a716-446655440000"},
	}
	group := buildInboundGroup(ib, users)
	if len(group) != 2 {
		t.Fatalf("expected 2 inbounds (shadowtls + shadowsocks), got %d", len(group))
	}
	b0, _ := json.Marshal(group[0])
	got0 := string(b0)
	if !strings.Contains(got0, `"type":"shadowtls"`) {
		t.Fatalf("expected first inbound shadowtls, got %s", got0)
	}
	if !strings.Contains(got0, `"listen_port":8446`) {
		t.Fatalf("expected port 8446 on shadowtls, got %s", got0)
	}
	if !strings.Contains(got0, `"server":"gosuslugi.ru"`) {
		t.Fatalf("expected handshake server=gosuslugi.ru, got %s", got0)
	}
	if !strings.Contains(got0, `"detour":"ss-inner-ru-stls-v3"`) {
		t.Fatalf("expected detour, got %s", got0)
	}
	b1, _ := json.Marshal(group[1])
	got1 := string(b1)
	if !strings.Contains(got1, `"type":"shadowsocks"`) {
		t.Fatalf("expected second inbound shadowsocks, got %s", got1)
	}
	if !strings.Contains(got1, `"method":"2022-blake3-aes-128-gcm"`) {
		t.Fatalf("expected method, got %s", got1)
	}
}

func TestBuildInboundGroup_VLESS_ReturnsSingleElement(t *testing.T) {
	ib := database.InboundConfig{
		Tag:               "test-vless",
		Protocol:          "vless",
		ListenPort:        2059,
		TLSType:           "reality",
		SNI:               "yastatic.net",
		Transport:         "xhttp",
		UserType:          "new",
		RealityPrivateKey: "priv",
		RealityShortIDs:   database.JSONStringArray{"abcd"},
	}
	group := buildInboundGroup(ib, nil)
	if len(group) != 1 {
		t.Fatalf("expected 1 inbound for vless, got %d", len(group))
	}
}

func TestGenerateLinkForInbound_ShadowTLS(t *testing.T) {
	ib := database.InboundConfig{
		Tag:               "ru-stls-v3",
		Protocol:          "shadowtls",
		ListenPort:        8446,
		ShadowTLSVersion:  3,
		ShadowTLSPassword: "outer-pass",
		CoverDomain:       "gosuslugi.ru",
		InnerMethod:       "2022-blake3-aes-128-gcm",
		InnerPassword:     "inner-pass",
	}
	user := database.User{Username: "alice", UUID: "550e8400-e29b-41d4-a716-446655440000"}
	link := GenerateLinkForInbound(ib, user, "198.51.100.7")
	if !strings.HasPrefix(link, "ss://") {
		t.Fatalf("expected ss:// URI, got %q", link)
	}
	if !strings.Contains(link, "198.51.100.7:8446") {
		t.Fatalf("expected server:port in host, got %s", link)
	}
	if !strings.Contains(link, "#ru-stls-v3") {
		t.Fatalf("expected #tag fragment, got %s", link)
	}
	// url.Values.Encode() URL-encodes plugin params (; -> %3B, = -> %3D).
	if !strings.Contains(link, "plugin=shadow-tls") {
		t.Fatalf("expected shadow-tls plugin, got %s", link)
	}
	if !strings.Contains(link, "version%3D3") {
		t.Fatalf("expected version=3 URL-encoded, got %s", link)
	}
	if !strings.Contains(link, "host%3Dgosuslugi.ru") {
		t.Fatalf("expected host=gosuslugi.ru URL-encoded, got %s", link)
	}
	if !strings.Contains(link, "password%3Douter-pass") {
		t.Fatalf("expected outer password URL-encoded, got %s", link)
	}
}

// Пустой Fingerprint у Reality-инбаунда должен давать fp=chrome: "random"
// заставляет uTLS выбирать профиль случайно, включая редкие и устаревшие,
// что само по себе выделяет клиента.
func TestGenerateLinkForInbound_DefaultFingerprintIsChrome(t *testing.T) {
	ib := database.InboundConfig{
		Tag:              "DE-TCP",
		Protocol:         "vless",
		ListenPort:       2054,
		TLSType:          "reality",
		SNI:              "cdn.moskva.live",
		UserType:         "new",
		RealityPublicKey: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
		RealityShortIDs:  database.JSONStringArray{"0123456789abcdef"},
		// Fingerprint намеренно не задан.
	}
	user := database.User{Username: "alice", UUID: "550e8400-e29b-41d4-a716-446655440000"}
	link := GenerateLinkForInbound(ib, user, "cdn.moskva.live")
	if !strings.Contains(link, "fp=chrome") {
		t.Fatalf("expected fp=chrome for unset fingerprint, got %s", link)
	}
}

func TestBuildInboundGroup_MaskReturnsNothing(t *testing.T) {
	ib := database.InboundConfig{Tag: "RU-MASK", Protocol: "mask", ListenPort: 2071, MaskInnerTag: "vless-direct-tcp"}
	group := buildInboundGroup(ib, nil)
	if len(group) != 0 {
		t.Fatalf("mask inbound must not produce sing-box inbounds, got %d", len(group))
	}
}

func TestBuildSingBoxConfig_MaskNotEmitted(t *testing.T) {
	inner := database.InboundConfig{Tag: "vless-direct-tcp", Protocol: "vless", ListenPort: 2060, TLSType: "reality", ExitOutbound: "direct"}
	mask := database.InboundConfig{Tag: "RU-MASK", Protocol: "mask", ListenPort: 2071, MaskInnerTag: "vless-direct-tcp", ExitOutbound: "direct"}
	cfg := buildSingBoxConfig([]database.InboundConfig{inner, mask}, nil, nil, "")
	b, _ := json.Marshal(cfg)
	got := string(b)
	if strings.Contains(got, `"RU-MASK"`) {
		t.Fatalf("mask inbound leaked into sing-box config: %s", got)
	}
	if strings.Contains(got, `"listen_port":2071`) {
		t.Fatalf("mask port leaked into sing-box config: %s", got)
	}
	if !strings.Contains(got, `"listen_port":2060`) {
		t.Fatalf("inner inbound must stay, got: %s", got)
	}
}

func TestBuildInboundGroup_XDNSReturnsNothing(t *testing.T) {
	ib := database.InboundConfig{Tag: "XDNS", Protocol: "xdns", ListenPort: 53, XDNSDomain: "t.example.net"}
	group := buildInboundGroup(ib, nil)
	if len(group) != 0 {
		t.Fatalf("xdns inbound must not produce sing-box inbounds, got %d", len(group))
	}
}

// Регрессия 2026-09: xdns утёк в sing-box конфиг → "unknown inbound type: xdns",
// sing-box на RuVDS ушёл в рестарт-луп, все клиентские инбаунды легли.
func TestBuildSingBoxConfig_XDNSNotEmitted(t *testing.T) {
	vless := database.InboundConfig{Tag: "DE", Protocol: "vless", ListenPort: 443, TLSType: "reality"}
	xdns := database.InboundConfig{Tag: "XDNS", Protocol: "xdns", ListenPort: 53, XDNSDomain: "t.example.net"}
	cfg := buildSingBoxConfig([]database.InboundConfig{vless, xdns}, nil, nil, "")
	b, _ := json.Marshal(cfg)
	got := string(b)
	if strings.Contains(got, `"xdns"`) || strings.Contains(got, `"XDNS"`) {
		t.Fatalf("xdns inbound leaked into sing-box config: %s", got)
	}
	if !strings.Contains(got, `"listen_port":443`) {
		t.Fatalf("vless inbound must stay, got: %s", got)
	}
}

func TestServedBySingBox(t *testing.T) {
	for proto, want := range map[string]bool{"vless": true, "hysteria2": true, "shadowtls": true, "mask": false, "xdns": false} {
		if got := servedBySingBox(database.InboundConfig{Protocol: proto}); got != want {
			t.Errorf("servedBySingBox(%q) = %v, want %v", proto, got, want)
		}
	}
}

func TestWriteCheckedConfig_RejectedKeepsOldConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte("old"), 0644)
	err := writeCheckedConfig(path, []byte("bad"), func(p string) error {
		return fmt.Errorf("unknown inbound type: xdns")
	})
	if err == nil || !strings.Contains(err.Error(), "xdns") {
		t.Fatalf("expected checker error, got %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != "old" {
		t.Fatalf("working config must stay untouched, got %q", got)
	}
	if _, err := os.Stat(path + ".new"); !os.IsNotExist(err) {
		t.Fatalf("rejected .new must be removed")
	}
}

func TestWriteCheckedConfig_AcceptedReplaces(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	os.WriteFile(path, []byte("old"), 0644)
	var checked string
	err := writeCheckedConfig(path, []byte("new"), func(p string) error { checked = p; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if checked != path+".new" {
		t.Fatalf("checker must see the candidate file, got %q", checked)
	}
	if got, _ := os.ReadFile(path); string(got) != "new" {
		t.Fatalf("config must be replaced, got %q", got)
	}
}

func entryTestInbound() database.InboundConfig {
	return database.InboundConfig{
		Tag: "DE-MSK", DisplayName: "DE-MSK", Protocol: "vless", ListenPort: 2061,
		TLSType: "reality", SNI: "moskva.live", UserType: "new",
		RealityPublicKey: "pub", RealityShortIDs: database.JSONStringArray{"ab"},
	}
}

func TestEntryAddressList(t *testing.T) {
	ib := database.InboundConfig{EntryAddresses: " 203.0.113.1 , ,203.0.113.2,"}
	got := EntryAddressList(ib)
	if len(got) != 2 || got[0] != "203.0.113.1" || got[1] != "203.0.113.2" {
		t.Fatalf("хотели два адреса без пробелов и пустых, получили %q", got)
	}
	if got := EntryAddressList(database.InboundConfig{}); len(got) != 0 {
		t.Fatalf("пустое поле должно давать пустой список, получили %q", got)
	}
}

func TestGenerateLinksForInbound_NoEntryAddressesIsSingleLegacyLink(t *testing.T) {
	ib := entryTestInbound()
	user := database.User{UUID: "u-1", Username: "user_1"}
	got := GenerateLinksForInbound(ib, user, "198.51.100.1")
	want := GenerateLinkForInbound(ib, user, "198.51.100.1")
	if len(got) != 1 || got[0] != want || want == "" {
		t.Fatalf("без EntryAddresses вывод обязан совпасть с прежним: %q против %q", got, want)
	}
}

func TestGenerateLinksForInbound_OneLinkPerEntryAddress(t *testing.T) {
	ib := entryTestInbound()
	ib.ServerAddress = "203.0.113.1"
	ib.EntryAddresses = "203.0.113.1,203.0.113.2"
	got := GenerateLinksForInbound(ib, database.User{UUID: "u-1", Username: "user_1"}, "198.51.100.1")
	if len(got) != 2 {
		t.Fatalf("хотели по ссылке на адрес, получили %d: %q", len(got), got)
	}
	for i, wantHost := range []string{"203.0.113.1:2061", "203.0.113.2:2061"} {
		u, err := url.Parse(got[i])
		if err != nil {
			t.Fatalf("ссылка %d не разбирается: %v", i, err)
		}
		wantName := fmt.Sprintf("DE-MSK-%d-user_1", i+1)
		if u.Host != wantHost || u.Fragment != wantName {
			t.Fatalf("ссылка %d: host=%q имя=%q, хотели %q / %q", i, u.Host, u.Fragment, wantHost, wantName)
		}
		if u.Query().Get("sni") != "moskva.live" {
			t.Fatalf("ссылка %d потеряла SNI: %q", i, got[i])
		}
	}
}

func TestGenerateLinksForInbound_SingleAddressHasNoSuffix(t *testing.T) {
	ib := entryTestInbound()
	ib.EntryAddresses = "203.0.113.9"
	got := GenerateLinksForInbound(ib, database.User{UUID: "u-1", Username: "user_1"}, "198.51.100.1")
	if len(got) != 1 {
		t.Fatalf("хотели одну ссылку, получили %q", got)
	}
	u, _ := url.Parse(got[0])
	if u.Host != "203.0.113.9:2061" || u.Fragment != "DE-MSK-user_1" {
		t.Fatalf("один адрес — без суффикса: host=%q имя=%q", u.Host, u.Fragment)
	}
}

func TestGenerateLinksForInbound_EntryAddressesSurviveClearedServerAddress(t *testing.T) {
	// /sub-ruvds обнуляет ServerAddress — запасные адреса должны остаться.
	ib := entryTestInbound()
	ib.EntryAddresses = "203.0.113.1,203.0.113.2"
	got := GenerateLinksForInbound(ib, database.User{UUID: "u-1", Username: "user_1"}, "198.51.100.1")
	if len(got) != 2 || !strings.Contains(got[1], "@203.0.113.2:2061") {
		t.Fatalf("получили %q", got)
	}
}

func TestGenerateLinksForInbound_UnlinkableProtocolIsEmpty(t *testing.T) {
	ib := database.InboundConfig{Protocol: "xdns", EntryAddresses: "203.0.113.1,203.0.113.2"}
	if got := GenerateLinksForInbound(ib, database.User{UUID: "u-1"}, "198.51.100.1"); len(got) != 0 {
		t.Fatalf("для xdns ссылок нет, получили %q", got)
	}
}

func realityTestInbound(tag, sni string, port int) database.InboundConfig {
	return database.InboundConfig{
		Tag: tag, Protocol: "vless", ListenPort: port, TLSType: "reality", SNI: sni,
		UserType: "new", RealityPrivateKey: "priv", RealityShortIDs: database.JSONStringArray{"ab"},
	}
}

func handshakeOf(t *testing.T, cfg SingBoxConfig, tag string) map[string]any {
	t.Helper()
	raw, _ := json.Marshal(cfg)
	var parsed struct {
		Inbounds []map[string]any `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatal(err)
	}
	for _, ib := range parsed.Inbounds {
		if ib["tag"] == tag {
			return ib["tls"].(map[string]any)["reality"].(map[string]any)["handshake"].(map[string]any)
		}
	}
	t.Fatalf("инбаунд %s не найден", tag)
	return nil
}

func TestBindRealityHandshakes_OnlyForHostsOnRuVDS(t *testing.T) {
	cfg := buildSingBoxConfig([]database.InboundConfig{
		realityTestInbound("DE-TCP", "yastatic.net", 2054),
		realityTestInbound("DE-MSK-TCP", "moskva.live", 2062),
	}, nil, nil, "")
	bindRealityHandshakes(&cfg, "198.51.100.7", func(host string) bool { return host == "moskva.live" })

	if got := handshakeOf(t, cfg, "DE-MSK-TCP")["inet4_bind_address"]; got != "198.51.100.7" {
		t.Fatalf("рукопожатие к сайту на RuVDS должно уходить с 198.51.100.7, получили %v", got)
	}
	if _, has := handshakeOf(t, cfg, "DE-TCP")["inet4_bind_address"]; has {
		t.Fatal("рукопожатие к чужому домену привязывать нельзя")
	}
}

func TestBindRealityHandshakes_EmptyBindIsNoop(t *testing.T) {
	cfg := buildSingBoxConfig([]database.InboundConfig{realityTestInbound("DE-MSK-TCP", "moskva.live", 2062)}, nil, nil, "")
	bindRealityHandshakes(&cfg, "", func(string) bool { return true })
	if _, has := handshakeOf(t, cfg, "DE-MSK-TCP")["inet4_bind_address"]; has {
		t.Fatal("без адреса привязки конфиг меняться не должен")
	}
}

func TestHostOnAddrs(t *testing.T) {
	lookup := func(host string) ([]string, error) {
		switch host {
		case "moskva.live":
			return []string{"203.0.113.10"}, nil
		case "broken.example":
			return nil, fmt.Errorf("нет ответа")
		}
		return []string{"192.0.2.99"}, nil
	}
	on := hostOnAddrs([]string{"203.0.113.10", "203.0.113.11"}, lookup)
	if !on("moskva.live") {
		t.Fatal("moskva.live указывает на наш адрес — ожидали true")
	}
	if on("yastatic.net") {
		t.Fatal("чужой домен — ожидали false")
	}
	if on("broken.example") {
		t.Fatal("при ошибке резолва без прошлого ответа — false (поведение как раньше)")
	}
}
