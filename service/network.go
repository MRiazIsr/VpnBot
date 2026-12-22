package service

import (
	"errors"
	"fmt"
	"net"
	"os"
	"time"
	"vpnbot/database"
)

// --- Public types ---

type PortCheck struct {
	Port     int    `json:"port"`
	Protocol string `json:"protocol"`
	Tag      string `json:"tag,omitempty"`
	// RuVDSOnly — вход обслуживается только на RuVDS (маска, вход на Xray):
	// на Hetzner его порта нет, и сверять с Hetzner нечего.
	RuVDSOnly bool `json:"ruvds_only,omitempty"`

	// Проверка через RuVDS (полная цепочка: клиент → RuVDS → Hetzner)
	RuVDSReachable bool   `json:"ruvds_reachable"`
	RuVDSLatencyMs int64  `json:"ruvds_latency_ms,omitempty"`
	RuVDSError     string `json:"ruvds_error,omitempty"`

	// Прямая проверка Hetzner (фаервол + sing-box)
	HetznerReachable bool   `json:"hetzner_reachable"`
	HetznerLatencyMs int64  `json:"hetzner_latency_ms,omitempty"`
	HetznerError     string `json:"hetzner_error,omitempty"`
}

type NetworkStatus struct {
	Firewall    *FirewallInfo    `json:"firewall"`
	PortForward *PortForwardInfo `json:"port_forward"`
}

// --- Public API ---

// portCheckAttempts — сколько раз пробуем порт, прежде чем признать его
// недоступным. Одиночный потерянный SYN на трансграничном пути — не авария.
const portCheckAttempts = 3

// dialerFor возвращает дозвонщик до host. Соединения к RuVDS уходят с адреса
// RUVDS_SOURCE_IP, если он задан: основной адрес Hetzner из России режут
// (теряется около трети новых соединений), а плавающий проходит целиком.
// Остальные хосты и пустая/кривая переменная — маршрут по умолчанию.
func dialerFor(host string, timeout time.Duration) *net.Dialer {
	d := &net.Dialer{Timeout: timeout}
	if ruvds := GetRuVDSIP(); ruvds == "" || host != ruvds {
		return d
	}
	if ip := net.ParseIP(os.Getenv("RUVDS_SOURCE_IP")); ip != nil {
		d.LocalAddr = &net.TCPAddr{IP: ip}
	}
	return d
}

// checkWithRetry повторяет проверку, пока она упирается в таймаут. Любой
// другой ответ (успех, отказ порта) окончательный: повтор его не изменит.
func checkWithRetry(attempts int, check func() (bool, int64, error)) (bool, int64, error) {
	var (
		ok  bool
		ms  int64
		err error
	)
	for i := 0; i < attempts; i++ {
		ok, ms, err = check()
		var ne net.Error
		if ok || !errors.As(err, &ne) || !ne.Timeout() {
			break
		}
	}
	return ok, ms, err
}

func CheckPort(host string, port int, timeout time.Duration) (bool, int64, error) {
	addr := net.JoinHostPort(host, fmt.Sprint(port))
	start := time.Now()
	conn, err := dialerFor(host, timeout).Dial("tcp", addr)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return false, latency, err
	}
	conn.Close()
	return true, latency, nil
}

// checkPortRetry — CheckPort с повтором при таймауте, для фоновых проверок.
func checkPortRetry(host string, port int, timeout time.Duration) (bool, int64, error) {
	return checkWithRetry(portCheckAttempts, func() (bool, int64, error) {
		return CheckPort(host, port, timeout)
	})
}

// portCheckable — годится ли вход для проверки порта. XDNS слушает UDP 53 и
// только на Hetzner, а проверка идёт по TCP на обоих серверах: для него она
// всегда «не отвечает» и поднимает ложную тревогу.
func portCheckable(ib database.InboundConfig) bool {
	return ib.ListenPort != 0 && ib.Protocol != "xdns"
}

func CheckAllInboundPorts() []PortCheck {
	var inbounds []database.InboundConfig
	database.DB.Where("enabled = ?", true).Order("sort_order").Find(&inbounds)

	ruvdsIP := GetRuVDSIP()
	hetznerIP := GetHetznerServerIP()
	timeout := 5 * time.Second

	checks := []PortCheck{}
	for _, ib := range inbounds {
		if !portCheckable(ib) {
			continue
		}

		check := PortCheck{
			Port:      ib.ListenPort,
			Protocol:  inboundNetProtocol(ib),
			Tag:       ib.Tag,
			RuVDSOnly: ib.Protocol == "mask" || ib.Engine == "xray",
		}

		// TCP-проверка через RuVDS (полная цепочка)
		if ruvdsIP != "" {
			ok, ms, err := checkPortRetry(ruvdsIP, ib.ListenPort, timeout)
			check.RuVDSReachable = ok
			check.RuVDSLatencyMs = ms
			if err != nil {
				check.RuVDSError = err.Error()
			}
		}

		// Прямая TCP-проверка Hetzner
		if hetznerIP != "" && !check.RuVDSOnly {
			ok, ms, err := checkPortRetry(hetznerIP, ib.ListenPort, timeout)
			check.HetznerReachable = ok
			check.HetznerLatencyMs = ms
			if err != nil {
				check.HetznerError = err.Error()
			}
		}

		checks = append(checks, check)
	}

	// Проверка порта telemt если включён
	var telemetCfg database.TelemetConfig
	if database.DB.First(&telemetCfg).Error == nil && telemetCfg.Enabled && telemetCfg.Port > 0 {
		check := PortCheck{
			Port:     telemetCfg.Port,
			Protocol: "tcp",
			Tag:      "telemt-proxy",
		}

		if ruvdsIP != "" {
			ok, ms, err := checkPortRetry(ruvdsIP, telemetCfg.Port, timeout)
			check.RuVDSReachable = ok
			check.RuVDSLatencyMs = ms
			if err != nil {
				check.RuVDSError = err.Error()
			}
		}

		if hetznerIP != "" {
			ok, ms, err := checkPortRetry(hetznerIP, telemetCfg.Port, timeout)
			check.HetznerReachable = ok
			check.HetznerLatencyMs = ms
			if err != nil {
				check.HetznerError = err.Error()
			}
		}

		checks = append(checks, check)
	}

	return checks
}

func GetNetworkStatus() NetworkStatus {
	var status NetworkStatus

	fwInfo, err := GetFirewallInfo()
	if err != nil {
		status.Firewall = &FirewallInfo{Configured: false}
	} else {
		status.Firewall = fwInfo
	}

	pfInfo, err := GetPortForwardInfo()
	if err != nil {
		status.PortForward = &PortForwardInfo{Configured: false}
	} else {
		status.PortForward = pfInfo
	}

	return status
}

// InboundNetProtocol возвращает сетевой протокол для инбаунда
func InboundNetProtocol(ib database.InboundConfig) string {
	return inboundNetProtocol(ib)
}

func inboundNetProtocol(ib database.InboundConfig) string {
	if ib.Protocol == "hysteria2" {
		return "udp"
	}
	return "tcp"
}
