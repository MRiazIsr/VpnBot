package handlers

import (
	"encoding/json"
	"testing"
	"vpnbot/database"
)

// Ссылка «белый список» (/sub/<токен>?wl=1) отдаёт готовые конфиги Xray для
// сетей с белыми списками. Скрытый вход в неё попадает: ссылку в боте не
// показывают, её выдают вручную для проверок.
func TestWhitelistConfigs(t *testing.T) {
	user := database.User{UUID: "550e8400-e29b-41d4-a716-446655440000"}
	xdns := database.InboundConfig{Tag: "XDNS", DisplayName: "XDNS (Happ)", Protocol: "xdns", ListenPort: 53, Hidden: true,
		XDNSDomain: "t.edgn.net", XDNSResolvers: "https://77.88.8.8/dns-query#common.dot.dns.yandex.net", XDNSEncryption: "enc"}
	noKeys := xdns
	noKeys.XDNSEncryption = "" // setup ещё не делали
	got := whitelistConfigs([]database.InboundConfig{
		{Tag: "DE-TCP", Protocol: "vless"}, xdns, noKeys,
	}, user)
	if len(got) != 1 {
		t.Fatalf("want 1 config (xdns with keys), got %d", len(got))
	}
	var cfg struct {
		Remarks   string `json:"remarks"`
		Outbounds []struct {
			Protocol string `json:"protocol"`
		} `json:"outbounds"`
	}
	if err := json.Unmarshal(got[0], &cfg); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	// Имя профиля в Happ берётся из remarks.
	if cfg.Remarks != "XDNS (Happ)" || len(cfg.Outbounds) == 0 || cfg.Outbounds[0].Protocol != "vless" {
		t.Fatalf("config = %+v", cfg)
	}
}

func TestInSubscription(t *testing.T) {
	cases := []struct {
		ib   database.InboundConfig
		want bool
	}{
		{database.InboundConfig{Tag: "DE-TCP", Protocol: "vless"}, true},
		{database.InboundConfig{Tag: "DE-Yandex", Protocol: "vless", ExitOutbound: "wg-out"}, true},
		{database.InboundConfig{Tag: "RU", Protocol: "vless", ExitOutbound: "direct"}, false},
		{database.InboundConfig{Tag: "RU-STLS", Protocol: "shadowtls", ExitOutbound: "direct"}, false},
		{database.InboundConfig{Tag: "RU-MASK", Protocol: "mask"}, false},
		{database.InboundConfig{Tag: "XDNS", Protocol: "xdns"}, false},
		// Скрытый вход работает на сервере, но новым людям не выдаётся.
		{database.InboundConfig{Tag: "DE-H2", Protocol: "vless", Hidden: true}, false},
	}
	for _, c := range cases {
		if got := inSubscription(c.ib); got != c.want {
			t.Errorf("inSubscription(%s) = %v, want %v", c.ib.Tag, got, c.want)
		}
	}
}

func TestSubscriptionUserinfo(t *testing.T) {
	u := database.User{TrafficUsed: 1000, TrafficLimit: 5000}
	if got := subscriptionUserinfo(u, 300); got != "upload=300; download=700; total=5000" {
		t.Fatalf("got %q", got)
	}
	// Учтённый upload больше traffic_used (старый счётчик сбрасывали вручную) —
	// download не уходит в минус, сумма не превышает upload.
	if got := subscriptionUserinfo(database.User{TrafficUsed: 100}, 300); got != "upload=300; download=0; total=0" {
		t.Fatalf("got %q", got)
	}
}

func TestValidateInboundCombination_Engine(t *testing.T) {
	ok := database.InboundConfig{Protocol: "vless", Engine: "xray", TLSType: "reality", Transport: "xhttp", UserType: "new"}
	if msg := validateInboundCombination(&ok); msg != "" {
		t.Fatalf("valid xray entry rejected: %s", msg)
	}
	for name, ib := range map[string]database.InboundConfig{
		"unknown engine":  {Protocol: "vless", Engine: "v2ray"},
		"grpc transport":  {Protocol: "vless", Engine: "xray", TLSType: "reality", Transport: "grpc", UserType: "new"},
		"hysteria2":       {Protocol: "hysteria2", Engine: "xray"},
		"certificate tls": {Protocol: "vless", Engine: "xray", TLSType: "certificate"},
	} {
		ib := ib
		if msg := validateInboundCombination(&ib); msg == "" {
			t.Errorf("%s must be rejected", name)
		}
	}
}
