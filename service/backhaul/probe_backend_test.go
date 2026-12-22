package backhaul

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// fakeSocks5 — SOCKS5 без аутентификации, только CONNECT на IPv4. Заменяет
// адаптер плеча: соединяет с тем адресом, который попросил клиент.
func fakeSocks5(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 10)
				if _, err := io.ReadFull(c, buf[:3]); err != nil { // VER, NMETHODS=1, METHOD
					return
				}
				c.Write([]byte{5, 0})
				if _, err := io.ReadFull(c, buf[:10]); err != nil { // VER CMD RSV ATYP=1 IPv4 PORT
					return
				}
				addr := net.JoinHostPort(net.IP(buf[4:8]).String(), strconv.Itoa(int(buf[8])<<8|int(buf[9])))
				up, err := net.Dial("tcp", addr)
				if err != nil {
					c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0}) // connection refused
					return
				}
				defer up.Close()
				c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
				go io.Copy(up, c)
				io.Copy(c, up)
			}(c)
		}
	}()
	return ln.Addr().String()
}

// fakeProbeEndpoint — то же, что отдаёт cmd/backhaul-probe: /down и /up.
func fakeProbeEndpoint(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/down", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("bytes"))
		w.Write(make([]byte, n))
	})
	mux.HandleFunc("/up", func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(p)
	return n
}

func probeVia(t *testing.T, backendPorts []int) ProbeResult {
	t.Helper()
	endpoint := fakeProbeEndpoint(t)
	socks := fakeSocks5(t)
	cfg := ProbeConfig{
		BaseURL:       endpoint.URL,
		DownloadBytes: 64 << 10, UploadBytes: 64 << 10,
		TimeoutSec: 5, StallSec: 2,
		BackendPorts: backendPorts,
	}
	tier := Tier{Name: "x2", SocksPort: map[ServiceClass]int{ClassVLESS: portOf(t, socks)}}
	return Probe(context.Background(), cfg, tier, ClassVLESS)
}

// Плечо живо и пробник на выходе отвечает, но sing-box выхода не слушает ни
// один порт: людям такой выход не работает, и монитор обязан это увидеть.
func TestProbeFailsWhenExitBackendIsDown(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := portOf(t, closed.Addr().String())
	closed.Close()

	res := probeVia(t, []int{port})
	if res.OK {
		t.Fatal("выход без слушающего sing-box признан здоровым")
	}
	if res.Phase != "backend" {
		t.Fatalf("ожидали фазу backend, получили %q (%s)", res.Phase, res.Reason)
	}
}

// Достаточно одного открытого порта: выключенный в базе вход закрывает свой
// порт, и это не должно ронять все плечи разом.
func TestProbePassesWhenAnyBackendPortIsOpen(t *testing.T) {
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := portOf(t, closed.Addr().String())
	closed.Close()

	open, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer open.Close()

	res := probeVia(t, []int{closedPort, portOf(t, open.Addr().String())})
	if !res.OK {
		t.Fatalf("один порт выхода открыт, а проверка провалена: %s: %s", res.Phase, res.Reason)
	}
}

func TestProbeSkipsBackendCheckWhenNotConfigured(t *testing.T) {
	if res := probeVia(t, nil); !res.OK {
		t.Fatalf("без backend_ports проверка должна остаться прежней: %s: %s", res.Phase, res.Reason)
	}
}
