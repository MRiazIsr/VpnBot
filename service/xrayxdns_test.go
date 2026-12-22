package service

import (
	"encoding/json"
	"strings"
	"testing"
	"vpnbot/database"
)

func xdnsFixture() database.InboundConfig {
	return database.InboundConfig{
		Tag: "XDNS", Protocol: "xdns", ListenPort: 53, Enabled: true,
		XDNSDomain:     "t.edgn.net:txt",
		XDNSResolvers:  "t.edgn.net:txt+udp://8.8.8.8:53,t.edgn.net:txt+udp://1.1.1.1:53",
		XDNSDecryption: "mlkem768x25519plus.native.600s.SERVERKEY",
		XDNSEncryption: "mlkem768x25519plus.native.0rtt.CLIENTKEY",
	}
}

func TestValidateXDNSInbound(t *testing.T) {
	ok := xdnsFixture()
	if err := ValidateXDNSInbound(ok); err != nil {
		t.Fatalf("valid inbound rejected: %v", err)
	}
	for _, bad := range []database.InboundConfig{
		func() database.InboundConfig { c := ok; c.ListenPort = 0; return c }(),
		func() database.InboundConfig { c := ok; c.XDNSDomain = ""; return c }(),
		func() database.InboundConfig { c := ok; c.XDNSResolvers = ""; return c }(),
	} {
		if err := ValidateXDNSInbound(bad); err == nil {
			t.Errorf("expected error for %+v", bad)
		}
	}
}

func TestBuildXrayXDNSConfig_None(t *testing.T) {
	out, err := buildXrayXDNSConfig([]database.InboundConfig{{Tag: "DE", Protocol: "vless"}}, nil, "", "HOP")
	if err != nil {
		t.Fatal(err)
	}
	if out != nil {
		t.Fatalf("expected nil when no xdns inbounds, got %s", out)
	}
}

func TestBuildXrayXDNSConfig_Single(t *testing.T) {
	users := []database.User{{Username: "alice", UUID: "550e8400-e29b-41d4-a716-446655440000"}}
	out, err := buildXrayXDNSConfig([]database.InboundConfig{xdnsFixture()}, users, "", "HOP-UUID")
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	got := string(out)
	for _, want := range []string{
		`"protocol": "vless"`, `"port": 53`, `"network": "kcp"`, `"mtu": 900`,
		`"type": "xdns"`, `SERVERKEY`,
		`550e8400-e29b-41d4-a716-446655440000`,
		`"listen": "0.0.0.0"`,
		// Формат Xray 26.10+: домен — объект с именами, без суффикса ":txt".
		`"names"`, `"t.edgn.net"`, `"edns0": 1232`,
		// Журнал адресов выключен.
		`"access": "none"`,
		// Наружу трафик выпускает sing-box со своими запретами, а не сам Xray.
		`"address": "127.0.0.1"`, `"port": 2070`, `HOP-UUID`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
	for _, bad := range []string{`CLIENTKEY`, `"freedom"`, `t.edgn.net:txt`} {
		if strings.Contains(got, bad) {
			t.Errorf("%s must NOT be in server config:\n%s", bad, got)
		}
	}

	outAddr, err := buildXrayXDNSConfig([]database.InboundConfig{xdnsFixture()}, users, "203.0.113.9", "HOP-UUID")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(outAddr), `"listen": "203.0.113.9"`) {
		t.Errorf("expected listen bound to 203.0.113.9, got:\n%s", outAddr)
	}
}

func TestBuildXrayXDNSConfig_MissingKeysErrors(t *testing.T) {
	c := xdnsFixture()
	c.XDNSDecryption = ""
	if _, err := buildXrayXDNSConfig([]database.InboundConfig{c}, nil, "", "HOP"); err == nil {
		t.Fatal("expected error when XDNSDecryption empty (setup not run)")
	}
}

func TestXDNSClientFinalmask(t *testing.T) {
	// В базе лежат значения в виде Xray до 26.10 ("домен:txt+udp://IP:53");
	// новый вид — просто адрес. Понимаем оба, отдаём формат 26.10+.
	fm := xdnsClientFinalmask("t.edgn.net:txt",
		"t.edgn.net:txt+udp://8.8.8.8:53, tcp://77.88.8.8 ,https://common.dot.dns.yandex.net/dns-query")
	var m struct {
		UDP []struct {
			Type     string `json:"type"`
			Settings struct {
				Domains []struct {
					Names []string `json:"names"`
					Edns0 int      `json:"edns0"`
				} `json:"domains"`
				Resolvers []struct {
					Addrs     []string `json:"addrs"`
					TLSConfig *struct {
						ServerName string `json:"serverName"`
					} `json:"tlsConfig"`
				} `json:"resolvers"`
			} `json:"settings"`
		} `json:"udp"`
	}
	if err := json.Unmarshal([]byte(fm), &m); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, fm)
	}
	if len(m.UDP) != 1 || m.UDP[0].Type != "xdns" {
		t.Fatalf("want one xdns mask, got %s", fm)
	}
	st := m.UDP[0].Settings
	if len(st.Domains) != 1 || len(st.Domains[0].Names) != 1 || st.Domains[0].Names[0] != "t.edgn.net" || st.Domains[0].Edns0 != 1232 {
		t.Errorf("domains = %+v", st.Domains)
	}
	if len(st.Resolvers) != 2 {
		t.Fatalf("want udp/tcp group + one DoH resolver, got %+v", st.Resolvers)
	}
	plain := st.Resolvers[0]
	if len(plain.Addrs) != 2 || plain.Addrs[0] != "udp://8.8.8.8:53" || plain.Addrs[1] != "tcp://77.88.8.8" || plain.TLSConfig != nil {
		t.Errorf("plain resolvers = %+v", plain)
	}
	doh := st.Resolvers[1]
	if len(doh.Addrs) != 1 || doh.Addrs[0] != "https://common.dot.dns.yandex.net/dns-query" ||
		doh.TLSConfig == nil || doh.TLSConfig.ServerName != "common.dot.dns.yandex.net" {
		t.Errorf("DoH resolver = %+v", doh)
	}
}

func TestGenerateXDNSClientConfig(t *testing.T) {
	ib := xdnsFixture()
	user := database.User{Username: "alice", UUID: "550e8400-e29b-41d4-a716-446655440000"}
	cfg := GenerateXDNSClientConfig(ib, user)
	var m map[string]any
	if err := json.Unmarshal([]byte(cfg), &m); err != nil {
		t.Fatalf("config is not valid JSON: %v\n%s", err, cfg)
	}
	for _, want := range []string{
		`"protocol": "socks"`,
		`"port": 10808`,
		`"protocol": "vless"`,
		`"address": "8.8.8.8"`,
		`"port": 53`,
		`"id": "550e8400-e29b-41d4-a716-446655440000"`,
		`"encryption": "mlkem768x25519plus`,
		`"network": "kcp"`,
		`"type": "xdns"`,
		`"names"`,
		`"addrs"`,
		`udp://8.8.8.8:53`,
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("missing %s in:\n%s", want, cfg)
		}
	}
	// В формате 26.10+ пакеты режет сам клиент: ручной MTU 130 больше не нужен,
	// а строка "домен+адрес" — формат прежних версий.
	for _, bad := range []string{`"mtu"`, `t.edgn.net:txt+udp`} {
		if strings.Contains(cfg, bad) {
			t.Errorf("%s must not be in client config:\n%s", bad, cfg)
		}
	}
}

func TestGenerateXDNSClientConfig_Empty(t *testing.T) {
	ib := xdnsFixture()
	ib.XDNSResolvers = ""
	if got := GenerateXDNSClientConfig(ib, database.User{UUID: "u"}); got != "" {
		t.Fatalf("expected empty config without resolvers, got %q", got)
	}
	ib2 := xdnsFixture()
	if got := GenerateXDNSClientConfig(ib2, database.User{UUID: ""}); got != "" {
		t.Fatalf("expected empty config without UUID, got %q", got)
	}
	ib3 := xdnsFixture()
	ib3.XDNSEncryption = ""
	if got := GenerateXDNSClientConfig(ib3, database.User{UUID: "u"}); got != "" {
		t.Fatalf("expected empty config without encryption, got %q", got)
	}
}

// Канал XDNS выходит через тот же внутренний вход sing-box на Hetzner, что и
// входы на Xray: вход должен появиться и тогда, когда входов на Xray нет.
func TestBuildSingBoxConfig_ExitHopWithXDNS(t *testing.T) {
	t.Setenv("JWT_SECRET", "0123456789abcdef0123456789abcdef")
	hasHop := func(inbounds []database.InboundConfig) bool {
		b, _ := json.Marshal(buildSingBoxConfig(inbounds, nil, nil, ""))
		return strings.Contains(string(b), `"tag":"xray-exit"`) && strings.Contains(string(b), `"listen_port":2070`)
	}
	if !hasHop([]database.InboundConfig{xdnsFixture()}) {
		t.Fatal("enabled xdns inbound: exit hop must be opened")
	}
	if hasHop([]database.InboundConfig{{Tag: "DE", Protocol: "vless", ListenPort: 2053, Enabled: true}}) {
		t.Fatal("no xdns and no Xray entry: the hop must not be opened")
	}
}
