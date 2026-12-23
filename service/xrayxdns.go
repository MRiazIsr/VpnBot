package service

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"vpnbot/database"
)

// Формат маски xdns — Xray 26.10 и новее: домены и резолверы заданы объектами.
// Сервер и клиент прежних версий (до 26.9.x) с ним не совместимы.
const (
	// XDNSServerMTU — сколько несёт один ответ. При edns0 1232 запись TXT
	// вмещает до 932 байт; пакет крупнее ответа теряется.
	XDNSServerMTU = 900
	xdnsEdns0     = 1232
	// xdnsTTI — интервал mKCP в мс; для xdns документация Xray советует 200.
	xdnsTTI = 200
	// xdnsInnerDNS — резолвер имён внутри туннеля; запрос к нему выходит с
	// сервера выхода, а не с устройства.
	xdnsInnerDNS = "1.1.1.1"
)

// ValidateXDNSInbound — проверки полей xdns-инбаунда (без ключей: они
// заполняются при setup).
func ValidateXDNSInbound(ib database.InboundConfig) error {
	if ib.ListenPort == 0 {
		return fmt.Errorf("listen_port is required for xdns")
	}
	if ib.XDNSDomain == "" {
		return fmt.Errorf("xdns_domain is required (e.g. \"t.edgn.net\")")
	}
	if ib.XDNSResolvers == "" {
		return fmt.Errorf("xdns_resolvers is required (comma-separated resolver specs)")
	}
	return nil
}

// splitResolvers — режет XDNSResolvers по запятой, срезая пробелы и пустые.
func splitResolvers(s string) []string {
	out := []string{}
	for _, r := range strings.Split(s, ",") {
		if r = strings.TrimSpace(r); r != "" {
			out = append(out, r)
		}
	}
	return out
}

// xdnsDomainName — имя зоны из XDNSDomain. Суффикс ":txt" остался в базе от
// формата Xray до 26.10; тип записи теперь выбирает сам Xray (клиент — TXT).
func xdnsDomainName(s string) string {
	name, _, _ := strings.Cut(strings.TrimSpace(s), ":")
	return name
}

// xdnsResolverAddr — адрес резолвера: "udp://IP:53", "tcp://IP" или
// "https://…/dns-query" (с "#имя" — имя для TLS, если DoH задан адресом). Прежний вид "домен:txt+udp://IP:53" сводится к адресу.
func xdnsResolverAddr(s string) string {
	if i := strings.Index(s, "://"); i >= 0 {
		if j := strings.LastIndex(s[:i], "+"); j >= 0 {
			return s[j+1:]
		}
	}
	return s
}

func xdnsDomains(domain string) []map[string]any {
	return []map[string]any{{"names": []string{xdnsDomainName(domain)}, "edns0": xdnsEdns0}}
}

// xdnsClientResolvers — резолверы клиента. UDP и TCP идут одной группой;
// у каждого DoH своё имя в TLS, поэтому он отдельным элементом.
func xdnsClientResolvers(resolvers string) []map[string]any {
	plain := []string{}
	doh := []map[string]any{}
	for _, r := range splitResolvers(resolvers) {
		addr := xdnsResolverAddr(r)
		if u, err := url.Parse(addr); err == nil && u.Scheme == "https" {
			// "https://IP/dns-query#имя": DoH по адресу, имя только для TLS.
			sni := u.Hostname()
			if u.Fragment != "" {
				sni, u.Fragment = u.Fragment, ""
				addr = u.String()
			}
			doh = append(doh, map[string]any{
				"addrs":     []string{addr},
				"tlsConfig": map[string]any{"serverName": sni},
			})
			continue
		}
		plain = append(plain, addr)
	}
	if len(plain) == 0 {
		return doh
	}
	return append([]map[string]any{{"addrs": plain}}, doh...)
}

// xdnsClientFinalmask — клиентский блок finalmask.
func xdnsClientFinalmask(domain, resolvers string) string {
	block := map[string]any{
		"udp": []any{map[string]any{
			"type": "xdns",
			"settings": map[string]any{
				"domains":   xdnsDomains(domain),
				"resolvers": xdnsClientResolvers(resolvers),
			},
		}},
	}
	b, _ := json.Marshal(block)
	return string(b)
}

type xdnsVLessClient struct {
	ID string `json:"id"`
}

type xdnsInboundSettings struct {
	Clients    []xdnsVLessClient `json:"clients"`
	Decryption string            `json:"decryption"`
}

type xdnsKCPSettings struct {
	MTU int `json:"mtu"`
	TTI int `json:"tti"`
}

type xdnsStreamSettings struct {
	Network     string          `json:"network"`
	KCPSettings xdnsKCPSettings `json:"kcpSettings"`
	Finalmask   json.RawMessage `json:"finalmask"`
}

type xdnsInbound struct {
	Tag            string              `json:"tag"`
	Listen         string              `json:"listen"`
	Port           int                 `json:"port"`
	Protocol       string              `json:"protocol"`
	Settings       xdnsInboundSettings `json:"settings"`
	StreamSettings xdnsStreamSettings  `json:"streamSettings"`
}

type xdnsConfig struct {
	Log       xrayLog       `json:"log"`
	Inbounds  []xdnsInbound `json:"inbounds"`
	Outbounds []any         `json:"outbounds"`
}

// buildXrayXDNSConfig — чистая функция: JSON Xray для XDNS на Hetzner.
// nil,nil если xdns-инбаундов нет. Ошибка если у enabled нет ключей (setup).
// listen — адрес bind инбаунда; "" по умолчанию даёт "0.0.0.0". Специфический
// публичный адрес нужен, чтобы не конфликтовать с systemd-resolved
// (127.0.0.53:53) и не ловить его на порт-53 guard (Port53Owner).
//
// Наружу трафик выпускает не этот Xray, а sing-box на том же сервере через
// внутренний вход xray-exit (hop — его служебный UUID): там стоят общие
// запреты routeRules(). С выходом freedom пользователь канала дотягивался бы
// до служб на loopback Hetzner и шёл мимо запрета торрентов.
func buildXrayXDNSConfig(inbounds []database.InboundConfig, users []database.User, listen, hop string) ([]byte, error) {
	if listen == "" {
		listen = "0.0.0.0"
	}
	clients := []xdnsVLessClient{}
	for _, u := range buildNewUsers(users) {
		clients = append(clients, xdnsVLessClient{ID: u.UUID})
	}
	cfg := xdnsConfig{
		// access none: иначе Xray пишет в журнал каждое соединение с адресом сайта.
		Log:       xrayLog{Access: "none", Loglevel: "warning"},
		Inbounds:  []xdnsInbound{},
		Outbounds: []any{xrayHopOutbound("exit", XrayExitHopPort, hop, "")},
	}
	for _, ib := range inbounds {
		if ib.Protocol != "xdns" {
			continue
		}
		if err := ValidateXDNSInbound(ib); err != nil {
			return nil, fmt.Errorf("xdns %q: %w", ib.Tag, err)
		}
		if ib.XDNSDecryption == "" {
			return nil, fmt.Errorf("xdns %q: нет ключей VLESS — выполните POST /api/xray/xdns/setup", ib.Tag)
		}
		serverFM, _ := json.Marshal(map[string]any{
			"udp": []any{map[string]any{
				"type":     "xdns",
				"settings": map[string]any{"domains": xdnsDomains(ib.XDNSDomain)},
			}},
		})
		cfg.Inbounds = append(cfg.Inbounds, xdnsInbound{
			Tag:      ib.Tag,
			Listen:   listen,
			Port:     ib.ListenPort,
			Protocol: "vless",
			Settings: xdnsInboundSettings{Clients: clients, Decryption: ib.XDNSDecryption},
			StreamSettings: xdnsStreamSettings{
				Network:     "kcp",
				KCPSettings: xdnsKCPSettings{MTU: XDNSServerMTU, TTI: xdnsTTI},
				Finalmask:   json.RawMessage(serverFM),
			},
		})
	}
	if len(cfg.Inbounds) == 0 {
		return nil, nil
	}
	return json.MarshalIndent(cfg, "", "  ")
}
