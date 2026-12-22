package backhaul

import (
	"encoding/json"
	"testing"
)

// Вход на Xray выбирает плечо тем же selector'ом, что и порты relay: для этого
// в relay стоит SOCKS-вход на loopback. Генератор обязан его выпускать, иначе
// пересборка конфига молча отключает все профили на Xray.
func TestBuildRelayConfigEmitsLocalSocks(t *testing.T) {
	c := testConfig()
	c.LocalSocks = []LocalSocks{{Tag: "in-xray-exit", Class: ClassVLESS, ListenPort: 11070}}

	raw, err := RenderRelayConfig(c)
	if err != nil {
		t.Fatalf("RenderRelayConfig: %v", err)
	}
	var got struct {
		Inbounds []map[string]any `json:"inbounds"`
		Route    struct {
			Rules []struct {
				Inbound  []string `json:"inbound"`
				Outbound string   `json:"outbound"`
			} `json:"rules"`
		} `json:"route"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("невалидный JSON: %v", err)
	}

	var socks map[string]any
	for _, ib := range got.Inbounds {
		if ib["tag"] == "in-xray-exit" {
			socks = ib
		}
	}
	if socks == nil {
		t.Fatal("SOCKS-вход in-xray-exit не попал в конфиг relay")
	}
	if socks["type"] != "socks" || socks["listen"] != "127.0.0.1" || socks["listen_port"] != float64(11070) {
		t.Fatalf("SOCKS-вход должен слушать только loopback:11070, получили %v", socks)
	}

	routed := false
	for _, r := range got.Route.Rules {
		if r.Outbound != SelectorTag(ClassVLESS) {
			continue
		}
		for _, tag := range r.Inbound {
			if tag == "in-xray-exit" {
				routed = true
			}
		}
	}
	if !routed {
		t.Fatal("in-xray-exit не направлен в sel-vless: трафик упрётся в reject")
	}
}

func TestValidateRejectsBadLocalSocks(t *testing.T) {
	cases := map[string]LocalSocks{
		"порт занят адаптером плеча": {Tag: "in-x", Class: ClassVLESS, ListenPort: 11080},
		"порт занят входом relay":    {Tag: "in-x", Class: ClassVLESS, ListenPort: 2059},
		"тег занят входом relay":     {Tag: "in-ru-2059", Class: ClassVLESS, ListenPort: 11070},
		"неизвестный класс":          {Tag: "in-x", Class: "udp", ListenPort: 11070},
		"пустой тег":                 {Class: ClassVLESS, ListenPort: 11070},
	}
	for name, ls := range cases {
		c := testConfig()
		c.LocalSocks = []LocalSocks{ls}
		if err := c.Validate(); err == nil {
			t.Errorf("%s: ожидали отказ", name)
		}
	}
}
