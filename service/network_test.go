package service

import (
	"errors"
	"net"
	"os"
	"testing"
	"time"
)

func TestDialerFor_BindsSourceIPOnlyForRuVDS(t *testing.T) {
	t.Setenv("RUVDS_IP", "203.0.113.10")
	t.Setenv("RUVDS_SOURCE_IP", "198.51.100.7")

	d := dialerFor("203.0.113.10", time.Second)
	tcp, ok := d.LocalAddr.(*net.TCPAddr)
	if !ok || !tcp.IP.Equal(net.ParseIP("198.51.100.7")) || tcp.Port != 0 {
		t.Fatalf("к RuVDS исходящий адрес должен быть 198.51.100.7, получили %v", d.LocalAddr)
	}
	if d.Timeout != time.Second {
		t.Fatalf("таймаут потерян: %v", d.Timeout)
	}
	if other := dialerFor("192.0.2.1", time.Second); other.LocalAddr != nil {
		t.Fatalf("к чужому хосту адрес привязывать нельзя, получили %v", other.LocalAddr)
	}
}

func TestDialerFor_NoSourceIPMeansDefaultRoute(t *testing.T) {
	t.Setenv("RUVDS_IP", "203.0.113.10")
	for _, v := range []string{"", "не-адрес"} {
		t.Setenv("RUVDS_SOURCE_IP", v)
		if d := dialerFor("203.0.113.10", time.Second); d.LocalAddr != nil {
			t.Fatalf("RUVDS_SOURCE_IP=%q: адрес привязан (%v), а не должен", v, d.LocalAddr)
		}
	}
}

func timeoutErr() error { return &net.OpError{Op: "dial", Err: os.ErrDeadlineExceeded} }

func TestCheckWithRetry_TimeoutIsRetriedUntilSuccess(t *testing.T) {
	calls := 0
	ok, _, err := checkWithRetry(3, func() (bool, int64, error) {
		calls++
		if calls < 3 {
			return false, 5000, timeoutErr()
		}
		return true, 12, nil
	})
	if !ok || err != nil || calls != 3 {
		t.Fatalf("хотели успех с третьей попытки, получили ok=%v err=%v calls=%d", ok, err, calls)
	}
}

func TestCheckWithRetry_AllTimeoutsFail(t *testing.T) {
	calls := 0
	ok, _, err := checkWithRetry(3, func() (bool, int64, error) {
		calls++
		return false, 5000, timeoutErr()
	})
	if ok || err == nil || calls != 3 {
		t.Fatalf("хотели отказ после трёх попыток, получили ok=%v err=%v calls=%d", ok, err, calls)
	}
}

func TestCheckWithRetry_RefusedIsNotRetried(t *testing.T) {
	calls := 0
	ok, _, err := checkWithRetry(3, func() (bool, int64, error) {
		calls++
		return false, 1, errors.New("connect: connection refused")
	})
	if ok || err == nil || calls != 1 {
		t.Fatalf("отказ порта — окончательный ответ, повторять нельзя: ok=%v err=%v calls=%d", ok, err, calls)
	}
}
