package handlers

import (
	"testing"
	"vpnbot/database"
)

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
