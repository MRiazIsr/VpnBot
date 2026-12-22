package health

import (
	"testing"
	"time"

	"vpnbot/service"
)

func TestStatusString(t *testing.T) {
	cases := map[Status]string{StatusOK: "OK", StatusDegradation: "DEGRADATION", StatusDown: "DOWN"}
	for s, want := range cases {
		if got := s.String(); got != want {
			t.Fatalf("Status(%d).String() = %q, want %q", s, got, want)
		}
	}
}

func sig(service string, bad, partial bool) SignalResult {
	return SignalResult{Service: service, Label: service, Bad: bad, Partial: partial, Reason: "r"}
}

func TestEvaluate_OKStaysSilent(t *testing.T) {
	prev := Snapshot{}
	cfg := Config{DownHysteresis: 2}
	cur, tr := Evaluate(prev, []SignalResult{sig("s", false, false)}, cfg, time.Now())
	if cur["s"].Status != StatusOK {
		t.Fatalf("want OK, got %v", cur["s"].Status)
	}
	if len(tr) != 0 {
		t.Fatalf("want no transitions, got %v", tr)
	}
}

func TestEvaluate_FirstBadIsDegradationNotDown(t *testing.T) {
	cfg := Config{DownHysteresis: 2}
	cur, tr := Evaluate(Snapshot{}, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	if cur["s"].Status != StatusDegradation {
		t.Fatalf("first bad must be DEGRADATION (M=2), got %v", cur["s"].Status)
	}
	if len(tr) != 1 || tr[0].To != StatusDegradation || tr[0].From != StatusOK {
		t.Fatalf("want one OK->DEGRADATION transition, got %v", tr)
	}
}

func TestEvaluate_SustainedBadBecomesDownAfterHysteresis(t *testing.T) {
	cfg := Config{DownHysteresis: 2}
	s1, _ := Evaluate(Snapshot{}, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	s2, tr := Evaluate(s1, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	if s2["s"].Status != StatusDown {
		t.Fatalf("want DOWN after 2 bad cycles, got %v", s2["s"].Status)
	}
	if len(tr) != 1 || tr[0].To != StatusDown {
		t.Fatalf("want DEGRADATION->DOWN transition, got %v", tr)
	}
}

func TestEvaluate_DownIsDedupedNoRepeat(t *testing.T) {
	cfg := Config{DownHysteresis: 2}
	s1, _ := Evaluate(Snapshot{}, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	s2, _ := Evaluate(s1, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	_, tr := Evaluate(s2, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	if len(tr) != 0 {
		t.Fatalf("DOWN must not re-notify while staying DOWN, got %v", tr)
	}
}

func TestEvaluate_PartialIsImmediateDegradationEvenWithHysteresis(t *testing.T) {
	cfg := Config{DownHysteresis: 5}
	cur, tr := Evaluate(Snapshot{}, []SignalResult{sig("s", false, true)}, cfg, time.Now())
	if cur["s"].Status != StatusDegradation {
		t.Fatalf("partial must be immediate DEGRADATION, got %v", cur["s"].Status)
	}
	if len(tr) != 1 || tr[0].To != StatusDegradation {
		t.Fatalf("want OK->DEGRADATION, got %v", tr)
	}
}

func TestEvaluate_RecoveryEmitsOKTransition(t *testing.T) {
	cfg := Config{DownHysteresis: 2}
	s1, _ := Evaluate(Snapshot{}, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	s2, _ := Evaluate(s1, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	_, tr := Evaluate(s2, []SignalResult{sig("s", false, false)}, cfg, time.Now())
	if len(tr) != 1 || tr[0].From != StatusDown || tr[0].To != StatusOK {
		t.Fatalf("want DOWN->OK recovery transition, got %v", tr)
	}
}

func TestEvaluate_AlertAfterSuppressesSingleBlip(t *testing.T) {
	cfg := Config{DownHysteresis: 3, AlertAfter: 2}
	s1, tr := Evaluate(Snapshot{}, []SignalResult{sig("s", false, true)}, cfg, time.Now())
	if s1["s"].Status != StatusOK || len(tr) != 0 {
		t.Fatalf("одна неудача при AlertAfter=2 должна молчать, получили %v / %v", s1["s"].Status, tr)
	}
	s2, tr := Evaluate(s1, []SignalResult{sig("s", false, false)}, cfg, time.Now())
	if s2["s"].Status != StatusOK || len(tr) != 0 || s2["s"].FailStreak != 0 {
		t.Fatalf("после удачи не должно быть ни тревоги, ни «восстановлено»: %+v / %v", s2["s"], tr)
	}
}

func TestEvaluate_AlertAfterFiresOnConsecutiveFailures(t *testing.T) {
	cfg := Config{DownHysteresis: 3, AlertAfter: 2}
	s1, _ := Evaluate(Snapshot{}, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	s2, tr := Evaluate(s1, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	if s2["s"].Status != StatusDegradation || len(tr) != 1 || tr[0].From != StatusOK {
		t.Fatalf("вторая подряд неудача должна дать OK->DEGRADATION, получили %v / %v", s2["s"].Status, tr)
	}
	s3, tr := Evaluate(s2, []SignalResult{sig("s", true, false)}, cfg, time.Now())
	if s3["s"].Status != StatusDown || len(tr) != 1 {
		t.Fatalf("третья подряд неудача должна дать DOWN, получили %v / %v", s3["s"].Status, tr)
	}
}

// Вход, который обслуживает Xray на RuVDS, на Hetzner не слушает вовсе.
// Сравнивать его с Hetzner нельзя: получилась бы вечная ложная тревога.
func TestSignalFor_RuVDSOnlyInboundIgnoresHetzner(t *testing.T) {
	up := signalFor(service.PortCheck{Port: 2063, Protocol: "tcp", Tag: "RU-X-XHTTP", RuVDSOnly: true, RuVDSReachable: true})
	if up.Bad || up.Partial || up.Reason != "" {
		t.Fatalf("reachable RuVDS-only inbound must be healthy, got %+v", up)
	}
	down := signalFor(service.PortCheck{Port: 2063, Protocol: "tcp", Tag: "RU-X-XHTTP", RuVDSOnly: true})
	if !down.Bad || down.Partial || down.Reason == "" {
		t.Fatalf("unreachable RuVDS-only inbound must be bad with a reason, got %+v", down)
	}
}

func TestSignalFor_ChainInboundKeepsEarlyWarning(t *testing.T) {
	s := signalFor(service.PortCheck{Port: 2056, Protocol: "tcp", Tag: "DE-XHTTP", RuVDSReachable: true})
	if s.Bad || !s.Partial || s.Reason != "Hetzner недоступен, RuVDS ок" {
		t.Fatalf("one leg down must stay an early warning, got %+v", s)
	}
	if s.Service != "inbound:2056" {
		t.Fatalf("service id changed: %q", s.Service)
	}
}
