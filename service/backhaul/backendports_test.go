package backhaul

import "testing"

func TestValidateRejectsBadBackendPort(t *testing.T) {
	c := testConfig()
	c.Probe.BackendPorts = []int{2061, 0}
	if err := c.Validate(); err == nil {
		t.Fatal("ожидали отказ: порт 0 не открыт никогда, и все плечи стали бы мёртвыми")
	}
}
