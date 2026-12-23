package backhaul

import (
	"encoding/json"
	"testing"
)

// relayInbounds — inbound'ы собранного конфига relay по тегам.
func relayInbounds(t *testing.T, c *Config) map[string]map[string]any {
	t.Helper()
	raw, err := RenderRelayConfig(c)
	if err != nil {
		t.Fatalf("RenderRelayConfig: %v", err)
	}
	var got struct {
		Inbounds []map[string]any `json:"inbounds"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("невалидный JSON: %v", err)
	}
	out := map[string]map[string]any{}
	for _, in := range got.Inbounds {
		out[in["tag"].(string)] = in
	}
	return out
}

// Порт с target_host уходит на свой адрес: telemt на выходе слушает loopback,
// а не адрес backend_host.
func TestBuildRelayConfigUsesPortTargetHost(t *testing.T) {
	c := testConfig()
	c.Ports = append(c.Ports, PortMap{Tag: "in-mt-main", Class: ClassMTProto, ListenPort: 29443, TargetHost: "127.0.0.1", TargetPort: 9443})

	in := relayInbounds(t, c)["in-mt-main"]
	if got := in["override_address"]; got != "127.0.0.1" {
		t.Fatalf("override_address = %v, ожидался 127.0.0.1", got)
	}
	if got := in["override_port"]; got != float64(9443) {
		t.Fatalf("override_port = %v, ожидался 9443", got)
	}
}

// Без target_host ничего не меняется: сегодняшний backhaul.json даёт прежний relay.
func TestBuildRelayConfigKeepsBackendHostByDefault(t *testing.T) {
	c := testConfig()
	for tag, in := range relayInbounds(t, c) {
		if in["type"] == "direct" && in["override_address"] != c.BackendHost {
			t.Fatalf("%s: override_address = %v, ожидался %s", tag, in["override_address"], c.BackendHost)
		}
	}
}

func TestValidateRejectsBadTargetHost(t *testing.T) {
	for _, host := range []string{"telemt.local", "127.0.0.1:9443", "300.1.1.1"} {
		c := testConfig()
		c.Ports[0].TargetHost = host
		if err := c.Validate(); err == nil {
			t.Errorf("target_host %q принят", host)
		}
	}
}
