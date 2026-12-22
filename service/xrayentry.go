package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"vpnbot/database"

	"github.com/v2fly/v2ray-core/v4/app/stats/command"
)

// Вход на Xray (InboundConfig.Engine == "xray"): Reality завершается на
// российском узле, а не пробрасывается на Hetzner.
//
//	клиент → Xray на RuVDS ─┬─ российские домены ─→ sing-box на RuVDS ─→ интернет
//	                        └─ всё остальное ─→ плечо ─→ sing-box на Hetzner ─→ интернет
//
// Xray только принимает людей (Reality, UUID, счётчики) и делит трафик. Наружу
// он его не выпускает: это делают sing-box на обоих серверах, у которых стоят
// общие запреты (routeRules). Причины, проверенные на стенде 22.12.2026:
//   - домен с A-записью 127.0.0.1 проходит мимо запрета по адресу, а проверить
//     адрес Xray может, только разрешив имя — тогда DNS российского узла видел
//     бы все сайты пользователей. Поэтому domainStrategy = AsIs, а имена
//     разрешает тот sing-box, который выпускает трафик;
//   - внутренний переход идёт по VLESS, а не SOCKS: он несёт UDP поверх TCP-плеча.
const (
	// XrayRealityTarget — куда Reality отдаёт тех, кто пришёл без ключа:
	// локальный сайт на RuVDS. SNI входа должен обслуживаться этим сайтом.
	XrayRealityTarget = "127.0.0.1:8443"
	// Внутренние входы sing-box на loopback: Hetzner (зарубежный выход) и RuVDS.
	XrayExitHopPort = 2070
	XrayRuHopPort   = 2072
	// XrayLegSocksPort — SOCKS-вход relay на RuVDS; за ним выбор плеча до Hetzner.
	XrayLegSocksPort = 11070
	// XrayAPIPort — StatsService Xray на loopback RuVDS (учёт трафика).
	XrayAPIPort = 10085

	xrayExitHopTag = "xray-exit"
	xrayRuHopTag   = "xray-ru"
)

func hasXrayEntry(inbounds []database.InboundConfig) bool {
	for _, ib := range inbounds {
		if ib.Engine == "xray" {
			return true
		}
	}
	return false
}

// hopUUID — служебный UUID внутренних переходов Xray → sing-box. Выводится из
// JWT_SECRET, поэтому нигде не хранится и одинаков во всех трёх конфигах,
// которые собираются порознь. Меняется вместе с секретом.
func hopUUID() string {
	mac := hmac.New(sha256.New, []byte(os.Getenv("JWT_SECRET")))
	mac.Write([]byte("xray-internal-hop"))
	b := mac.Sum(nil)[:16]
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// hopInbound — внутренний VLESS-вход sing-box на loopback, без TLS: до него
// доходят только локальный Xray (RuVDS) или плечо (Hetzner), которое уже шифрует.
func hopInbound(tag string, port int) map[string]any {
	return map[string]any{
		"type":        "vless",
		"tag":         tag,
		"listen":      "127.0.0.1",
		"listen_port": port,
		"users":       []map[string]any{{"name": "xray-hop", "uuid": hopUUID()}},
	}
}

func xrayEntryInbound(ib database.InboundConfig, users []database.User) (map[string]any, error) {
	switch {
	case ib.Protocol != "vless":
		return nil, fmt.Errorf("xray entry %q: protocol must be vless, got %q", ib.Tag, ib.Protocol)
	case ib.TLSType != "reality":
		return nil, fmt.Errorf("xray entry %q: tls_type must be reality, got %q", ib.Tag, ib.TLSType)
	case ib.Transport != "" && ib.Transport != "xhttp":
		return nil, fmt.Errorf("xray entry %q: transport must be empty (tcp) or xhttp, got %q", ib.Tag, ib.Transport)
	case ib.SNI == "" || ib.RealityPrivateKey == "" || len(ib.RealityShortIDs) == 0:
		return nil, fmt.Errorf("xray entry %q: sni, reality private key and short id are required", ib.Tag)
	case ib.ListenPort == 0:
		return nil, fmt.Errorf("xray entry %q: listen_port is required", ib.Tag)
	}

	network := "tcp"
	stream := map[string]any{
		"security": "reality",
		"realitySettings": map[string]any{
			"target":      XrayRealityTarget,
			"serverNames": []string{ib.SNI},
			"privateKey":  ib.RealityPrivateKey,
			"shortIds":    []string(ib.RealityShortIDs),
		},
	}
	if ib.Transport == "xhttp" {
		network = "xhttp"
		stream["xhttpSettings"] = map[string]any{"path": ib.ServiceName}
	}
	stream["network"] = network

	clients := make([]map[string]any, 0, len(users))
	for _, u := range users {
		c := map[string]any{"id": u.UUID, "email": u.Username}
		if network == "tcp" && ib.Flow != "" {
			c["flow"] = ib.Flow // Vision работает только поверх TCP
		}
		clients = append(clients, c)
	}

	return map[string]any{
		"tag":            ib.Tag,
		"listen":         "0.0.0.0",
		"port":           ib.ListenPort,
		"protocol":       "vless",
		"settings":       map[string]any{"clients": clients, "decryption": "none"},
		"streamSettings": stream,
		// routeOnly: домен из рукопожатия нужен только для выбора пути.
		"sniffing": map[string]any{"enabled": true, "destOverride": []string{"http", "tls", "quic"}, "routeOnly": true},
	}, nil
}

func xrayHopOutbound(tag string, port int, hop, dialerProxy string) map[string]any {
	stream := map[string]any{"network": "tcp"}
	if dialerProxy != "" {
		stream["sockopt"] = map[string]any{"dialerProxy": dialerProxy}
	}
	return map[string]any{
		"tag":      tag,
		"protocol": "vless",
		"settings": map[string]any{"vnext": []map[string]any{{
			"address": "127.0.0.1", "port": port,
			"users": []map[string]any{{"id": hop, "encryption": "none"}},
		}}},
		"streamSettings": stream,
	}
}

// buildXrayRuVDSConfig — конфиг Xray на RuVDS: маски (как раньше) и входы с
// Engine == "xray". Без таких входов результат совпадает с buildXrayConfig.
// users — только активные: остальных в конфиге быть не должно.
func buildXrayRuVDSConfig(inbounds []database.InboundConfig, users []database.User, hop string) ([]byte, error) {
	maskJSON, err := buildXrayConfig(inbounds)
	if err != nil {
		return nil, err
	}
	entry := []any{}
	for _, ib := range inbounds {
		if ib.Engine != "xray" {
			continue
		}
		obj, err := xrayEntryInbound(ib, users)
		if err != nil {
			return nil, err
		}
		entry = append(entry, obj)
	}
	if len(entry) == 0 {
		return maskJSON, nil
	}

	xrayInbounds := []any{map[string]any{
		"tag": "api-in", "listen": "127.0.0.1", "port": XrayAPIPort,
		"protocol": "dokodemo-door", "settings": map[string]any{"address": "127.0.0.1"},
	}}
	maskTags := []string{}
	if maskJSON != nil {
		var masks xrayConfig
		if err := json.Unmarshal(maskJSON, &masks); err != nil {
			return nil, err
		}
		for _, m := range masks.Inbounds {
			xrayInbounds = append(xrayInbounds, m)
			maskTags = append(maskTags, m.Tag)
		}
	}
	xrayInbounds = append(xrayInbounds, entry...)

	// Первый outbound — путь по умолчанию: зарубежный выход.
	outbounds := []any{
		xrayHopOutbound("exit", XrayExitHopPort, hop, "leg"),
		xrayHopOutbound("ru", XrayRuHopPort, hop, ""),
		map[string]any{"tag": "leg", "protocol": "socks", "settings": map[string]any{
			"servers": []map[string]any{{"address": "127.0.0.1", "port": XrayLegSocksPort}}}},
		map[string]any{"tag": "block", "protocol": "blackhole"},
	}
	rules := []any{
		map[string]any{"type": "field", "inboundTag": []string{"api-in"}, "outboundTag": "api"},
	}
	if len(maskTags) > 0 {
		// Маска пересылает поток во внутренний вход sing-box на loopback: ей
		// нужен прямой путь, и раньше запрета локальных адресов.
		outbounds = append(outbounds, map[string]any{"tag": "local", "protocol": "freedom"})
		rules = append(rules, map[string]any{"type": "field", "inboundTag": maskTags, "outboundTag": "local"})
	}
	rules = append(rules,
		map[string]any{"type": "field", "ip": []string{"geoip:private"}, "outboundTag": "block"},
		map[string]any{"type": "field", "domain": []string{"geosite:category-ru"}, "outboundTag": "ru"},
		map[string]any{"type": "field", "ip": []string{"geoip:ru"}, "outboundTag": "ru"},
	)

	cfg := map[string]any{
		// Без access-журнала: на российском узле не пишем, кто куда ходил.
		"log":   map[string]any{"loglevel": "warning"},
		"stats": map[string]any{},
		"api":   map[string]any{"tag": "api", "services": []string{"StatsService"}},
		"policy": map[string]any{
			"levels": map[string]any{"0": map[string]any{"statsUserUplink": true, "statsUserDownlink": true}},
			"system": map[string]any{"statsInboundUplink": true, "statsInboundDownlink": true},
		},
		"inbounds":  xrayInbounds,
		"outbounds": outbounds,
		"routing":   map[string]any{"domainStrategy": "AsIs", "rules": rules},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// withoutInboundStat убирает счётчики одного входа: у Xray считается и
// служебный вход API, а он к трафику пользователей не относится.
func withoutInboundStat(stats []*command.Stat, tag string) []*command.Stat {
	prefix := "inbound>>>" + tag + ">>>"
	out := stats[:0:0]
	for _, s := range stats {
		if !strings.HasPrefix(s.Name, prefix) {
			out = append(out, s)
		}
	}
	return out
}
