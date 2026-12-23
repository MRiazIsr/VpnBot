package handlers

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"vpnbot/database"
	"vpnbot/service"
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

// Сборка ссылок вынесена из GetSubscription, чтобы её же отдавать приложению.
// /sub при этом не меняется: тот же отбор, тот же порядок, те же строки.
func TestSubscriptionLinks_SameAsBefore(t *testing.T) {
	r, user := newProbeEnv(t)
	if err := database.DB.AutoMigrate(&database.TrafficDaily{}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SERVER_IP", "192.0.2.10")
	r.GET("/sub/:token", GetSubscription())

	vless := func(tag string, port int) database.InboundConfig {
		return database.InboundConfig{Tag: tag, DisplayName: tag, Protocol: "vless", ListenPort: port, SNI: "site.test",
			TLSType: "reality", RealityPublicKey: "pub", Enabled: true, SortOrder: port}
	}
	exit := func(ib database.InboundConfig, out string) database.InboundConfig {
		ib.ExitOutbound = out
		return ib
	}
	twoEntries := vless("DE-MSK", 2056)
	twoEntries.EntryAddresses = "192.0.2.21, 192.0.2.22"
	hidden := vless("DE-H2", 2059)
	hidden.Hidden = true
	// Набор из TestInSubscription плюс то, что даёт больше одной ссылки или не vless.
	inbounds := []database.InboundConfig{
		vless("DE-TCP", 2051),
		exit(vless("DE-Yandex", 2052), "wg-out"),
		exit(vless("RU", 2053), "direct"),
		{Tag: "RU-STLS", Protocol: "shadowtls", ListenPort: 2054, ExitOutbound: "direct", Enabled: true, SortOrder: 2054},
		{Tag: "RU-MASK", Protocol: "mask", ListenPort: 2055, Enabled: true, SortOrder: 2055},
		twoEntries,
		{Tag: "XDNS", Protocol: "xdns", ListenPort: 53, Enabled: true, SortOrder: 2057},
		{Tag: "DE-STLS", Protocol: "shadowtls", ListenPort: 2058, InnerMethod: "2022-blake3-aes-128-gcm", InnerPassword: "p",
			ShadowTLSVersion: 3, CoverDomain: "cover.test", ShadowTLSPassword: "s", Enabled: true, SortOrder: 2058},
		hidden,
		{Tag: "DE-HY2", DisplayName: "DE-HY2", Protocol: "hysteria2", ListenPort: 2060, Enabled: true, SortOrder: 2060},
	}

	// Прежний цикл GetSubscription, записанный здесь заново.
	want := []string{}
	for _, ib := range inbounds {
		if !inSubscription(ib) {
			continue
		}
		want = append(want, service.GenerateLinksForInbound(ib, user, "192.0.2.10")...)
	}
	if len(want) != 6 {
		t.Fatalf("в образце %d ссылок, ждали 6: %q", len(want), want)
	}

	got := subscriptionLinks(inbounds, user, "192.0.2.10")
	if !reflect.DeepEqual(got, want) {
		t.Errorf("subscriptionLinks:\n%q\nждали:\n%q", got, want)
	}
	if none := subscriptionLinks(nil, user, "192.0.2.10"); none == nil || len(none) != 0 {
		t.Errorf("без профилей ждали пустой список, не nil: %#v", none)
	}

	for i := range inbounds {
		if err := database.DB.Create(&inbounds[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	w := probeDo(r, "GET", "/sub/"+user.SubscriptionToken, "")
	body, err := base64.StdEncoding.DecodeString(w.Body.String())
	if w.Code != http.StatusOK || err != nil || string(body) != strings.Join(want, "\n") {
		t.Errorf("/sub: %d, %v\n%s\nждали:\n%s", w.Code, err, body, strings.Join(want, "\n"))
	}
}
