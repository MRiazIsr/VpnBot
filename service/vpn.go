package service

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"vpnbot/database"
)

const ConfigPath = "/etc/sing-box/config.json"
const ApiAddr = "127.0.0.1:10000" // Порт для gRPC API

// --- Config Structures ---

type SingBoxConfig struct {
	Log          LogConfig           `json:"log"`
	Experimental *ExperimentalConfig `json:"experimental,omitempty"`
	Inbounds     []any               `json:"inbounds"`
	Outbounds    []any               `json:"outbounds"`
	Route        *RouteConfig        `json:"route,omitempty"`
}

type RouteConfig struct {
	Rules []RouteRule `json:"rules,omitempty"`
	Final string      `json:"final,omitempty"`
}

type RouteRule struct {
	Inbound      []string `json:"inbound,omitempty"`
	Network      []string `json:"network,omitempty"`
	Protocol     []string `json:"protocol,omitempty"`
	Domain       []string `json:"domain,omitempty"`
	DomainSuffix []string `json:"domain_suffix,omitempty"`
	IPCIDR       []string `json:"ip_cidr,omitempty"`
	Port         []uint16 `json:"port,omitempty"`
	PortRange    []string `json:"port_range,omitempty"`
	// Action пусто = route (sing-box ≥1.11); sniff/reject идут без Outbound.
	Action   string `json:"action,omitempty"`
	Outbound string `json:"outbound,omitempty"`
}

type ExperimentalConfig struct {
	V2RayAPI V2RayAPIConfig `json:"v2ray_api"`
}

type V2RayAPIConfig struct {
	Listen string      `json:"listen"`
	Stats  StatsConfig `json:"stats"`
}

type StatsConfig struct {
	Enabled  bool     `json:"enabled"`
	Inbounds []string `json:"inbounds"`
	Users    []string `json:"users"`
}

type LogConfig struct {
	Level     string `json:"level"`
	Timestamp bool   `json:"timestamp"`
	Output    string `json:"output,omitempty"`
}

type SingboxInbound struct {
	Type       string           `json:"type"`
	Tag        string           `json:"tag"`
	Listen     string           `json:"listen"`
	ListenPort int              `json:"listen_port"`
	Users      interface{}      `json:"users,omitempty"`
	TLS        *TLSConfig       `json:"tls,omitempty"`
	Transport  *TransportConfig `json:"transport,omitempty"`
	Multiplex  *MultiplexConfig `json:"multiplex,omitempty"`
}

type TransportConfig struct {
	Type        string `json:"type"`
	ServiceName string `json:"service_name,omitempty"`
	Path        string `json:"path,omitempty"`
	Mode        string `json:"mode,omitempty"` // xhttp only: "auto" | "packet-up" | "stream-up" | "stream-one"
}

type MultiplexConfig struct {
	Enabled    bool `json:"enabled"`
	Padding    bool `json:"padding,omitempty"`
	MaxStreams int  `json:"max_streams,omitempty"`
}

type Hysteria2User struct {
	Name     string `json:"name"`
	Password string `json:"password"`
}

type VLessUser struct {
	Name string `json:"name"`
	UUID string `json:"uuid"`
	Flow string `json:"flow,omitempty"`
}

type TLSConfig struct {
	Enabled         bool           `json:"enabled"`
	ServerName      string         `json:"server_name,omitempty"`
	Reality         *RealityConfig `json:"reality,omitempty"`
	CertificatePath string         `json:"certificate_path,omitempty"`
	KeyPath         string         `json:"key_path,omitempty"`
}

type RealityConfig struct {
	Enabled           bool     `json:"enabled"`
	Handshake         ServerEP `json:"handshake"`
	PrivateKey        string   `json:"private_key"`
	ShortID           []string `json:"short_id"`
	MaxTimeDifference string   `json:"max_time_difference,omitempty"`
}

type ServerEP struct {
	Server     string `json:"server"`
	ServerPort int    `json:"server_port"`
	// Inet4BindAddress — исходящий адрес для обращения к handshake-серверу
	// (dial-поле sing-box). Пусто = маршрут по умолчанию.
	Inet4BindAddress string `json:"inet4_bind_address,omitempty"`
}

// bindRealityHandshakes привязывает Reality-рукопожатие к исходящему адресу
// bindIP у тех инбаундов, чей handshake-сервер живёт на RuVDS (viaRuVDS).
//
// Зачем: sing-box на каждое входящее соединение сам идёт на handshake-сервер.
// Если это наш сайт-приманка на RuVDS, а идём мы с основного адреса Hetzner,
// около четверти обращений теряется (адрес режут из России) — клиент получает
// обрыв: «REALITY: failed to dial dest: i/o timeout» (06.12.2026). С плавающего
// адреса проходит всё. Только для конфига Hetzner: на RuVDS такого адреса нет.
func bindRealityHandshakes(cfg *SingBoxConfig, bindIP string, viaRuVDS func(host string) bool) {
	if bindIP == "" {
		return
	}
	for i, raw := range cfg.Inbounds {
		ib, ok := raw.(SingboxInbound)
		if !ok || ib.TLS == nil || ib.TLS.Reality == nil {
			continue
		}
		if !viaRuVDS(ib.TLS.Reality.Handshake.Server) {
			continue
		}
		// TLS и Reality — указатели: копируем, чтобы не задеть зеркало RuVDS,
		// если оно когда-нибудь будет строиться из того же значения.
		tlsCopy := *ib.TLS
		reality := *tlsCopy.Reality
		reality.Handshake.Inet4BindAddress = bindIP
		tlsCopy.Reality = &reality
		ib.TLS = &tlsCopy
		cfg.Inbounds[i] = ib
	}
}

// hostOnAddrsCache — последний удачный ответ резолва по имени: при сбое DNS
// решение не «мигает» между перезагрузками конфига.
var hostOnAddrsCache sync.Map

// hostOnAddrs возвращает проверку «указывает ли имя на один из наших адресов».
// Ошибка резолва → прошлый ответ, а если его нет — false (как до привязки).
func hostOnAddrs(addrs []string, lookup func(host string) ([]string, error)) func(host string) bool {
	return func(host string) bool {
		ips, err := lookup(host)
		if err != nil {
			prev, _ := hostOnAddrsCache.Load(host)
			on, _ := prev.(bool)
			return on
		}
		on := false
		for _, ip := range ips {
			if slices.Contains(addrs, ip) {
				on = true
				break
			}
		}
		hostOnAddrsCache.Store(host, on)
		return on
	}
}

// ruvdsAddrs — все адреса RuVDS, известные vpnbot: RUVDS_IP и адреса входа
// из EntryAddresses включённых инбаундов.
func ruvdsAddrs(inbounds []database.InboundConfig) []string {
	var out []string
	if ip := GetRuVDSIP(); ip != "" {
		out = append(out, ip)
	}
	for _, ib := range inbounds {
		out = append(out, EntryAddressList(ib)...)
	}
	return out
}

func lookupHostTimeout(host string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return net.DefaultResolver.LookupHost(ctx, host)
}

type OutboundConfig struct {
	Type string `json:"type"`
	Tag  string `json:"tag"`
	// Поля для type="wireguard" (sing-box userspace WG outbound)
	Server        string   `json:"server,omitempty"`
	ServerPort    int      `json:"server_port,omitempty"`
	LocalAddress  []string `json:"local_address,omitempty"`
	PrivateKey    string   `json:"private_key,omitempty"`
	PeerPublicKey string   `json:"peer_public_key,omitempty"`
	MTU           int      `json:"mtu,omitempty"`
	// DomainStrategy — как резолвить имена перед подключением.
	// На RuVDS обязателен "prefer_ipv4": глобального IPv6 у машины нет,
	// и без этого sing-box берёт AAAA, уходит по IPv6 и соединение молча
	// умирает. Проверено 02.08.2026: RU-профили падали именно так.
	DomainStrategy string `json:"domain_strategy,omitempty"`
}

// --- Logic ---

func buildLegacyUsers(users []database.User) []VLessUser {
	result := []VLessUser{}
	for _, u := range users {
		result = append(result, VLessUser{
			Name: u.Username,
			UUID: u.UUID,
			Flow: "xtls-rprx-vision",
		})
	}
	return result
}

func buildNewUsers(users []database.User) []VLessUser {
	result := []VLessUser{}
	for _, u := range users {
		result = append(result, VLessUser{
			Name: u.Username,
			UUID: u.UUID,
		})
	}
	return result
}

func buildHy2Users(users []database.User) []Hysteria2User {
	result := []Hysteria2User{}
	for _, u := range users {
		result = append(result, Hysteria2User{
			Name:     u.Username,
			Password: u.UUID,
		})
	}
	return result
}

func buildUserNames(users []database.User) []string {
	result := []string{}
	for _, u := range users {
		result = append(result, u.Username)
	}
	return result
}

// servedBySingBox — false для протоколов, которые обслуживает Xray, а не
// sing-box: mask (сайдкар на RuVDS, service/xray.go) и xdns (xray-xdns на
// Hetzner, service/xrayxdns.go). Такой инбаунд в sing-box конфиге = FATAL
// "unknown inbound type" и неподнимающийся sing-box.
func servedBySingBox(ib database.InboundConfig) bool {
	return ib.Protocol != "mask" && ib.Protocol != "xdns" && ib.Engine != "xray"
}

// buildInboundGroup возвращает 1+ sing-box inbound-объектов для одной DB-записи.
// Для vless/hysteria2 — 1 элемент (типизированный SingboxInbound).
// Для shadowtls — 2 элемента (shadowtls + inner shadowsocks).
func buildInboundGroup(ib database.InboundConfig, users []database.User) []any {
	if !servedBySingBox(ib) {
		return []any{}
	}
	if ib.Protocol == "shadowtls" {
		return buildShadowTLSGroup(ib, users)
	}
	return []any{buildSingboxInbound(ib, users)}
}

// buildShadowTLSGroup строит пару shadowtls+shadowsocks для одного inbound.
// ShadowTLS сам по себе не даёт proxy — оборачивает inner shadowsocks на loopback.
func buildShadowTLSGroup(ib database.InboundConfig, users []database.User) []any {
	innerTag := "ss-inner-" + ib.Tag

	// shadowtls-users: общий пароль внешней инкапсуляции.
	stlsUsers := []map[string]any{
		{"name": "default", "password": ib.ShadowTLSPassword},
	}
	shadowtls := map[string]any{
		"type":        "shadowtls",
		"tag":         ib.Tag,
		"listen":      "::",
		"listen_port": ib.ListenPort,
		"version":     ib.ShadowTLSVersion,
		"users":       stlsUsers,
		"handshake": map[string]any{
			"server":      ib.CoverDomain,
			"server_port": 443,
		},
		"detour": innerTag,
	}

	// shadowsocks-users: per-user (UUID как pre-shared уникальный per-user password).
	// Note: InnerPassword — общий inbound-password. Per-user password добавлен для future extension.
	innerUsers := []map[string]any{}
	for _, u := range users {
		innerUsers = append(innerUsers, map[string]any{
			"name":     u.Username,
			"password": ib.InnerPassword,
		})
	}
	shadowsocks := map[string]any{
		"type":        "shadowsocks",
		"tag":         innerTag,
		"listen":      "127.0.0.1",
		"listen_port": 0,
		"method":      ib.InnerMethod,
		"password":    ib.InnerPassword,
		"users":       innerUsers,
	}

	return []any{shadowtls, shadowsocks}
}

func buildSingboxInbound(ib database.InboundConfig, users []database.User) SingboxInbound {
	var ibUsers interface{}
	switch ib.UserType {
	case "legacy":
		ibUsers = buildLegacyUsers(users)
	case "new":
		ibUsers = buildNewUsers(users)
	case "hy2":
		ibUsers = buildHy2Users(users)
	}

	sb := SingboxInbound{
		Type:       ib.Protocol,
		Tag:        ib.Tag,
		Listen:     "::",
		ListenPort: ib.ListenPort,
		Users:      ibUsers,
	}

	// TLS
	switch ib.TLSType {
	case "reality":
		sb.TLS = &TLSConfig{
			Enabled:    true,
			ServerName: ib.SNI,
			Reality: &RealityConfig{
				Enabled:    true,
				PrivateKey: ib.RealityPrivateKey,
				ShortID:    []string(ib.RealityShortIDs),
				Handshake: ServerEP{
					Server:     ib.SNI,
					ServerPort: 443,
				},
				MaxTimeDifference: "1m",
			},
		}
	case "certificate":
		sb.TLS = &TLSConfig{
			Enabled:         true,
			CertificatePath: ib.CertPath,
			KeyPath:         ib.KeyPath,
		}
	}

	// Transport
	if ib.Transport != "" {
		sb.Transport = &TransportConfig{Type: ib.Transport}
		switch ib.Transport {
		case "grpc":
			sb.Transport.ServiceName = ib.ServiceName
		case "httpupgrade", "ws", "xhttp":
			sb.Transport.Path = ib.ServiceName
			if ib.Transport == "xhttp" {
				sb.Transport.Mode = "auto"
			}
		}
	}

	// Multiplex
	if ib.Multiplex {
		sb.Multiplex = &MultiplexConfig{
			Enabled:    true,
			Padding:    ib.MuxPadding,
			MaxStreams: ib.MuxMaxStreams,
		}
	}

	return sb
}

// loadExtraOutbound читает JSON-файл, указанный в EXTRA_OUTBOUND_JSON_PATH.
// Возвращает (nil, nil) если env не задан. Возвращает ошибку если файл указан, но нечитаем.
func loadExtraOutbound() (map[string]any, error) {
	path := os.Getenv("EXTRA_OUTBOUND_JSON_PATH")
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read extra outbound: %w", err)
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, fmt.Errorf("parse extra outbound: %w", err)
	}
	return out, nil
}

// statsExperimental — блок V2Ray Stats API (учёт трафика, service/traffic.go)
// по тегам sing-box инбаундов и active-пользователям.
func statsExperimental(inboundTags []string, users []database.User) *ExperimentalConfig {
	return &ExperimentalConfig{
		V2RayAPI: V2RayAPIConfig{
			Listen: ApiAddr,
			Stats: StatsConfig{
				Enabled:  true,
				Inbounds: inboundTags,
				Users:    buildUserNames(users),
			},
		},
	}
}

// buildSingBoxConfig строит sing-box конфиг из inbound'ов + пользователей.
// extraOutbound (nil ok) инжектится в начало outbounds.
// finalTag (пусто ok) — тег route.final; если пусто, используется "direct".
func buildSingBoxConfig(inbounds []database.InboundConfig, users []database.User, extraOutbound map[string]any, finalTag string) SingBoxConfig {
	singboxInbounds := []any{}
	inboundTags := []string{}
	perInboundRules := []RouteRule{}
	for _, ib := range inbounds {
		if !servedBySingBox(ib) {
			continue
		}
		group := buildInboundGroup(ib, users)
		singboxInbounds = append(singboxInbounds, group...)
		inboundTags = append(inboundTags, ib.Tag)
		if ib.ExitOutbound != "" {
			perInboundRules = append(perInboundRules, RouteRule{
				Inbound:  []string{ib.Tag},
				Outbound: ib.ExitOutbound,
			})
		}
	}

	// Зарубежный выход для входов на Xray и канала XDNS (см. xrayentry.go):
	// общие запреты стоят раньше правил инбаундов, поэтому действуют и на него.
	if needsExitHop(inbounds) {
		singboxInbounds = append(singboxInbounds, hopInbound(xrayExitHopTag, XrayExitHopPort))
		perInboundRules = append(perInboundRules, RouteRule{Inbound: []string{xrayExitHopTag}, Outbound: "direct"})
	}

	outbounds := []any{}
	if extraOutbound != nil {
		outbounds = append(outbounds, extraOutbound)
	}
	outbounds = append(outbounds,
		OutboundConfig{Type: "direct", Tag: "direct"},
		OutboundConfig{Type: "block", Tag: "block"},
	)

	if finalTag == "" {
		finalTag = "direct"
	}

	return SingBoxConfig{
		Log: LogConfig{
			Level:     "info",
			Timestamp: true,
			Output:    "/etc/sing-box/access.log",
		},
		Experimental: statsExperimental(inboundTags, users),
		Inbounds:     singboxInbounds,
		Outbounds:    outbounds,
		Route: &RouteConfig{
			Rules: routeRules(perInboundRules),
			Final: finalTag,
		},
	}
}

func GenerateAndReload() error {
	var users []database.User
	database.DB.Where("status = ?", "active").Find(&users)

	var inbounds []database.InboundConfig
	database.DB.Where("enabled = ?", true).Order("sort_order").Find(&inbounds)

	extraOutbound, err := loadExtraOutbound()
	if err != nil {
		log.Println("Warning: extra outbound not loaded:", err)
	}
	finalTag := os.Getenv("ROUTE_FINAL")

	cfg := buildSingBoxConfig(inbounds, users, extraOutbound, finalTag)
	if src := net.ParseIP(os.Getenv("RUVDS_SOURCE_IP")); src != nil {
		bindRealityHandshakes(&cfg, src.String(), hostOnAddrs(ruvdsAddrs(inbounds), lookupHostTimeout))
	}

	file, _ := json.MarshalIndent(cfg, "", "  ")

	// Ошибки копятся и возвращаются вместе: POST /api/reload должен показать
	// отказ любого из серверов, а не рапортовать успех (сентябрь 2026:
	// xdns-инбаунд 9 дней молча ронял reload, а RuVDS лежал в рестарт-лупе).
	var errs []error
	if err := writeCheckedConfig(ConfigPath, file, checkSingboxConfig); err != nil {
		log.Println("Hetzner sing-box config rejected:", err)
		errs = append(errs, fmt.Errorf("Hetzner: %w", err))
	} else if err := ReloadService(); err != nil {
		log.Println("Hetzner sing-box reload error:", err)
		errs = append(errs, fmt.Errorf("Hetzner reload: %w", err))
	}

	// Страж DHT не зависит от конфига sing-box: ставится, даже если тот отвергнут.
	if err := EnsureTorrentGuardLocal(); err != nil {
		log.Println("Hetzner torrent guard error:", err)
		errs = append(errs, fmt.Errorf("Hetzner %w", err))
	}

	// Зеркало конфига на RuVDS (если WG включён)
	if IsRuVDSEnabled() {
		if err := GenerateAndReloadRuVDS(); err != nil {
			log.Println("RuVDS sing-box reload error:", err)
			errs = append(errs, fmt.Errorf("RuVDS: %w", err))
		}
	}

	// Удалённые выходы (EXIT2_…) получают копию локального конфига.
	if err := deployExits(inbounds, users); err != nil {
		log.Println("exit deploy error:", err)
		errs = append(errs, err)
	}

	// XDNS-канал на Hetzner (локальный Xray). Ошибка не мешает остальным шагам.
	if HasXDNSInbounds() {
		if err := GenerateAndReloadXDNS(); err != nil {
			log.Println("XDNS reload error:", err)
			errs = append(errs, fmt.Errorf("XDNS: %w", err))
		}
	}
	return errors.Join(errs...)
}

// writeCheckedConfig пишет конфиг во временный <path>.new, прогоняет check и
// только при успехе подменяет рабочий файл. Отвергнутый конфиг не попадает на
// диск под боевым именем — иначе он убьёт sing-box на ближайшем рестарте.
func writeCheckedConfig(path string, data []byte, check func(path string) error) error {
	newPath := path + ".new"
	// В конфиге ключи Reality и UUID всех пользователей: чужим он закрыт.
	os.Remove(newPath) // перезапись сохранила бы права оставшегося файла
	if err := os.WriteFile(newPath, data, 0640); err != nil {
		return fmt.Errorf("запись %s: %w", newPath, err)
	}
	if err := chownToDirGroup(newPath); err != nil {
		os.Remove(newPath)
		return fmt.Errorf("группа %s: %w", newPath, err)
	}
	if err := check(newPath); err != nil {
		os.Remove(newPath)
		return fmt.Errorf("sing-box check отверг конфиг: %w", err)
	}
	if err := os.Rename(newPath, path); err != nil {
		return fmt.Errorf("замена %s: %w", path, err)
	}
	return nil
}

// checkSingboxConfig — `sing-box check` локального бинаря.
func checkSingboxConfig(path string) error {
	out, err := exec.Command("sing-box", "check", "--disable-color", "-c", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(string(out)))
	}
	return nil
}

// GenerateAndReloadXDNS — перегенерация + деплой config.json XDNS-канала
// (локальный Xray на Hetzner, :53). Мирроит GenerateAndReloadRuVDS: вызывающая
// сторона решает, фатальна ли ошибка (GenerateAndReload — нет, ReloadXrayXDNS
// handler — да).
func GenerateAndReloadXDNS() error {
	cfgJSON, err := GenerateXDNSConfig()
	if err != nil {
		return err
	}
	if cfgJSON == nil {
		return DeployXDNSConfig(nil)
	}
	return DeployXDNSConfig(cfgJSON)
}

// GenerateRuVDSConfig строит JSON-конфиг sing-box для RuVDS-фронта:
// те же inbounds что и на Hetzner + WireGuard outbound на Hetzner.
// Маршрутизация: всё по умолчанию через wg-out (egress = Hetzner public IP);
// inbound'ы с ExitOutbound="direct" выходят локально с RuVDS-IP.
func GenerateRuVDSConfig() ([]byte, error) {
	wgCfg, err := GetWireGuardConfig()
	if err != nil {
		return nil, fmt.Errorf("WG config не найден: %w", err)
	}
	if !wgCfg.Enabled {
		return nil, fmt.Errorf("WireGuard выключен")
	}
	if wgCfg.RuVDSPrivateKey == "" || wgCfg.HetznerPublicKey == "" {
		return nil, fmt.Errorf("WG-ключи не сгенерированы — запустите SetupWireGuard сначала")
	}

	var users []database.User
	database.DB.Where("status = ?", "active").Find(&users)

	var inbounds []database.InboundConfig
	database.DB.Where("enabled = ?", true).Order("sort_order").Find(&inbounds)

	singboxInbounds := []any{}
	inboundTags := []string{}
	perInboundRules := []RouteRule{}
	for _, ib := range inbounds {
		if !servedBySingBox(ib) {
			continue
		}
		group := buildInboundGroup(ib, users)
		singboxInbounds = append(singboxInbounds, group...)
		inboundTags = append(inboundTags, ib.Tag)
		if ib.ExitOutbound != "" {
			perInboundRules = append(perInboundRules, RouteRule{
				Inbound:  []string{ib.Tag},
				Outbound: ib.ExitOutbound,
			})
		}
	}

	// Российский выход для входов на Xray: трафик к российским доменам.
	if hasXrayEntry(inbounds) {
		singboxInbounds = append(singboxInbounds, hopInbound(xrayRuHopTag, XrayRuHopPort))
		perInboundRules = append(perInboundRules, RouteRule{Inbound: []string{xrayRuHopTag}, Outbound: "direct"})
	}

	hetznerEndpoint := GetHetznerServerIP()
	wgOutbound := BuildWireguardOutbound(wgCfg, hetznerEndpoint)

	cfg := SingBoxConfig{
		// warn, а не info: info пишет адрес клиента, пользователя и назначение
		// каждого соединения. На российском узле такой журнал не ведём.
		Log: LogConfig{
			Level:     "warn",
			Timestamp: true,
			Output:    "/etc/sing-box/access.log",
		},
		Experimental: statsExperimental(inboundTags, users),
		Inbounds:     singboxInbounds,
		Outbounds: []any{
			wgOutbound,
			OutboundConfig{Type: "direct", Tag: "direct", DomainStrategy: "prefer_ipv4"},
			OutboundConfig{Type: "block", Tag: "block"},
		},
		Route: &RouteConfig{
			Rules: routeRules(perInboundRules),
			// Не "wg-out". Туннель wg0 RuVDS↔Hetzner не передал ни одного
			// пакета за всё время существования: 02.08.2026 счётчик правила
			// ufw на udp/51820 показывал packets 0, `wg show` — ноль
			// рукопожатий. Пока DNAT перехватывает DE-порты в PREROUTING
			// раньше локального сокета, это незаметно; но стоит DNAT слететь,
			// и весь трафик по умолчанию уходит в мёртвый outbound — то есть
			// в тишину, которую нечем диагностировать.
			//
			// "direct" в том же сценарии даёт рабочий выход с российским
			// адресом. Это не тот экзит, который задумывался для DE-*, зато
			// это работающий экзит, а не чёрная дыра.
			Final: "direct",
		},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// GenerateAndReloadRuVDS — перегенерация + деплой config.json на RuVDS через SSH.
// Xray-сайдкар деплоится после sing-box; его ошибка не откатывает sing-box,
// а возвращается отдельным сообщением.
//
// Xray-шаг целиком пропускается, если в БД вообще нет ни одной записи
// Protocol="mask" (HasXrayRuVDSInbounds) — иначе каждый reload инбаундов без
// масок всё равно ходил бы по SSH на RuVDS и мог бы остановить Xray, которого
// там даже не должно быть.
func GenerateAndReloadRuVDS() error {
	if !IsRuVDSEnabled() {
		return nil
	}
	// Страж DHT ставится всегда, даже если sing-box на RuVDS не обновился:
	// российские выходы так же приносят абузы, как выход Hetzner.
	return errors.Join(reloadRuVDSConfigs(), EnsureTorrentGuardRuVDS())
}

// reloadRuVDSConfigs — sing-box, затем Xray-сайдкар на RuVDS.
func reloadRuVDSConfigs() error {
	cfgJSON, err := GenerateRuVDSConfig()
	if err != nil {
		return err
	}
	if err := DeploySingboxConfigRuVDS(cfgJSON); err != nil {
		return err
	}
	if !HasXrayRuVDSInbounds() {
		return nil
	}
	xrayJSON, err := GenerateXrayRuVDSConfig()
	if err != nil {
		// Конфиг Xray собрать не удалось (например, inner-инбаунд маски выключен,
		// удалён или сменил протокол/транспорт) — останавливаем Xray явно, чтобы
		// он не продолжал форвардить публичный порт на мёртвый 127.0.0.1-листенер.
		// Fail closed: лучше маска недоступна, чем маска тихо ведёт в никуда.
		DeployXrayConfigRuVDS(nil)
		return fmt.Errorf("xray RuVDS: %w", err)
	}
	if err := DeployXrayConfigRuVDS(xrayJSON); err != nil {
		return fmt.Errorf("xray RuVDS: %w", err)
	}
	return nil
}

// EntryAddressList разбирает InboundConfig.EntryAddresses: адреса через
// запятую, пробелы и пустые элементы отбрасываются.
func EntryAddressList(ib database.InboundConfig) []string {
	var out []string
	for _, a := range strings.Split(ib.EntryAddresses, ",") {
		if a = strings.TrimSpace(a); a != "" {
			out = append(out, a)
		}
	}
	return out
}

// GenerateLinksForInbound — ссылки инбаунда для подписки. Без EntryAddresses
// это одна ссылка от GenerateLinkForInbound. С ними — по ссылке на каждый
// адрес входа; при нескольких адресах к имени добавляется «-N», чтобы строки
// в клиенте различались (только ASCII: пробел во фрагменте ссылки QueryEscape
// превращает в «+», и клиент показал бы его буквально). Протокол без ссылки (xdns и т. п.) даёт пустой список.
func GenerateLinksForInbound(ib database.InboundConfig, user database.User, serverAddr string) []string {
	addrs := EntryAddressList(ib)
	if len(addrs) == 0 {
		if link := GenerateLinkForInbound(ib, user, serverAddr); link != "" {
			return []string{link}
		}
		return nil
	}
	var links []string
	for i, addr := range addrs {
		cp := ib
		cp.ServerAddress = addr
		if len(addrs) > 1 {
			cp.DisplayName = fmt.Sprintf("%s-%d", ib.DisplayName, i+1)
		}
		if link := GenerateLinkForInbound(cp, user, serverAddr); link != "" {
			links = append(links, link)
		}
	}
	return links
}

// GenerateLinkForInbound generates a subscription link for a given inbound config
func GenerateLinkForInbound(ib database.InboundConfig, user database.User, serverAddr string) string {
	if ib.ServerAddress != "" {
		serverAddr = ib.ServerAddress
	}

	if ib.Protocol == "mask" {
		inner, ok := lookupInboundByTag(ib.MaskInnerTag)
		if !ok {
			return ""
		}
		return GenerateMaskLink(ib, inner, user, serverAddr)
	}

	if ib.Protocol == "xdns" {
		// xdns раздаётся не share-ссылкой, а полным JSON-конфигом Xray
		// (см. GenerateXDNSClientConfig): vless-ссылка не тянет
		// пост-квантовое шифрование + finalmask + client MTU, Happ её
		// отвергает. Бот шлёт JSON документом.
		return ""
	}

	if ib.Protocol == "shadowtls" {
		return generateShadowTLSLink(ib, user, serverAddr)
	}

	// Почему именно это значение — см. database.DefaultFingerprint.
	fingerprint := ib.Fingerprint
	if fingerprint == "" {
		fingerprint = database.DefaultFingerprint
	}

	switch ib.Protocol {
	case "vless":
		v := url.Values{}
		v.Add("encryption", "none")
		v.Add("fp", fingerprint)

		if ib.TLSType == "reality" {
			v.Add("security", "reality")
			v.Add("pbk", ib.RealityPublicKey)
			v.Add("sni", ib.SNI)
			if len(ib.RealityShortIDs) > 0 {
				v.Add("sid", ib.RealityShortIDs[0])
			}
		}

		if ib.Flow != "" {
			v.Add("flow", ib.Flow)
		}

		switch ib.Transport {
		case "http":
			v.Add("type", "http")
		case "grpc":
			v.Add("type", "grpc")
			if ib.ServiceName != "" {
				v.Add("serviceName", ib.ServiceName)
			}
		case "httpupgrade":
			v.Add("type", "httpupgrade")
			if ib.ServiceName != "" {
				v.Add("path", ib.ServiceName)
			}
		case "ws":
			v.Add("type", "ws")
			if ib.ServiceName != "" {
				v.Add("path", ib.ServiceName)
			}
		case "xhttp":
			v.Add("type", "xhttp")
			if ib.ServiceName != "" {
				v.Add("path", ib.ServiceName)
			}
			v.Add("mode", "auto")
		default:
			v.Add("type", "tcp")
		}

		fragment := url.QueryEscape(ib.DisplayName + "-" + user.Username)
		return fmt.Sprintf("vless://%s@%s:%d?%s#%s",
			user.UUID, serverAddr, ib.ListenPort, v.Encode(), fragment)

	case "hysteria2":
		v := url.Values{}
		v.Add("insecure", "1")

		fragment := url.QueryEscape(ib.DisplayName + "-" + user.Username)
		return fmt.Sprintf("hysteria2://%s@%s:%d?%s#%s",
			user.UUID, serverAddr, ib.ListenPort, v.Encode(), fragment)
	}

	return ""
}

// generateShadowTLSLink returns a Shadowsocks SIP002 URI with the shadow-tls
// plugin, which Hiddify / Nekoray / v2rayN / sing-box all parse.
// Format:
//
//	ss://<b64url(method:inner_password)>@server:port/?plugin=shadow-tls%3Bversion%3D3%3Bhost%3D...%3Bpassword%3D...#tag
func generateShadowTLSLink(ib database.InboundConfig, _ database.User, serverAddr string) string {
	userInfo := ib.InnerMethod + ":" + ib.InnerPassword
	b64 := base64.URLEncoding.WithPadding(base64.NoPadding).EncodeToString([]byte(userInfo))

	pluginOpts := fmt.Sprintf(
		"shadow-tls;version=%d;host=%s;password=%s",
		ib.ShadowTLSVersion,
		ib.CoverDomain,
		ib.ShadowTLSPassword,
	)
	q := url.Values{}
	q.Set("plugin", pluginOpts)

	u := url.URL{
		Scheme:   "ss",
		User:     url.User(b64),
		Host:     fmt.Sprintf("%s:%d", serverAddr, ib.ListenPort),
		Path:     "/",
		RawQuery: q.Encode(),
		Fragment: ib.Tag,
	}
	return u.String()
}

// lookupInboundByTag — внутренний инбаунд маски из БД. false — если БД не
// инициализирована (юнит-тесты), тег не найден, или найденный инбаунд
// выключен (тогда маска, указывающая на него, тоже недоступна).
func lookupInboundByTag(tag string) (database.InboundConfig, bool) {
	if database.DB == nil || tag == "" {
		return database.InboundConfig{}, false
	}
	var ib database.InboundConfig
	if err := database.DB.Where("tag = ? AND enabled = ?", tag, true).First(&ib).Error; err != nil {
		return database.InboundConfig{}, false
	}
	return ib, true
}

// GenerateMaskLink — ссылка внутреннего VLESS-инбаунда с портом маски и
// параметром fm. Формат fm (v2rayN BaseFmt.cs, v2rayNG FmtBase.kt):
// компактный JSON блока finalmask, URL-encoded. Понимают только
// Xray-клиенты: v2rayNG, v2rayN, Happ, Streisand.
func GenerateMaskLink(mask, inner database.InboundConfig, user database.User, serverAddr string) string {
	// Внутренний инбаунд должен быть VLESS, иначе mask→mask рекурсия
	// (циклический путь = stack overflow). Совпадает с findMaskInner.
	if inner.Protocol != "vless" {
		return ""
	}
	inner.ServerAddress = "" // адрес маски — тот, что передан (RuVDS), не override внутреннего
	innerLink := GenerateLinkForInbound(inner, user, serverAddr)
	u, err := url.Parse(innerLink)
	if err != nil || u.Scheme != "vless" {
		return ""
	}
	u.Host = fmt.Sprintf("%s:%d", serverAddr, mask.ListenPort)

	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(mask.MaskJSON)); err != nil {
		return ""
	}
	q := u.Query()
	q.Set("fm", compact.String())
	u.RawQuery = q.Encode()
	u.Fragment = mask.Tag
	return u.String()
}

// xdnsOutboundAddr — адрес и порт для vnext клиента: первый резолвер из
// XDNSResolvers. Маска xdns шлёт запросы на резолверы из finalmask, а это поле
// Xray требует заполнить. "", 0 — если резолверов нет.
func xdnsOutboundAddr(resolvers string) (string, int) {
	for _, r := range splitResolvers(resolvers) {
		addr := xdnsResolverAddr(r)
		if !strings.Contains(addr, "://") {
			addr = "udp://" + addr
		}
		u, err := url.Parse(addr)
		if err != nil || u.Hostname() == "" {
			continue
		}
		port := 53
		if u.Scheme == "https" {
			port = 443
		}
		if p, err := strconv.Atoi(u.Port()); err == nil {
			port = p
		}
		return u.Hostname(), port
	}
	return "", 0
}

// GenerateXDNSClientConfig — полный клиентский Xray JSON для xdns: socks на
// 127.0.0.1:10808 и vless через mKCP с маской xdns (домен и все резолверы из
// XDNSResolvers: udp://, tcp://, https://). Формат Xray 26.10+; клиентский MTU
// больше не задаётся — пакеты по запросам режет сам клиент. "" если нет
// резолверов, ключа или UUID (setup ещё не делали).
//
// Имена клиент разрешает сам: UDP 53 перехватывает выход dns, встроенный DNS
// спрашивает xdnsInnerDNS через туннель. Без этого запрос устройства к
// домашнему роутеру (частный адрес) сервер отклоняет: «интернета нет».
func GenerateXDNSClientConfig(ib database.InboundConfig, user database.User) string {
	host, port := xdnsOutboundAddr(ib.XDNSResolvers)
	if host == "" || ib.XDNSEncryption == "" || user.UUID == "" {
		return ""
	}
	name := ib.DisplayName
	if name == "" {
		name = ib.Tag
	}
	cfg := map[string]any{
		// remarks — имя профиля в Happ и v2rayNG; ядро Xray поле не читает.
		"remarks": name,
		"log":     map[string]any{"loglevel": "warning"},
		"dns": map[string]any{
			"tag": "dns-internal", "queryStrategy": "UseIPv4",
			// Ответ через туннель идёт секунды: штатных 4 с мало.
			"servers": []any{map[string]any{"address": xdnsInnerDNS, "timeoutMs": 15000}},
		},
		// Порядок правил важен: сначала запросы самого встроенного DNS — в
		// туннель, иначе их поймает перехват и они зациклятся.
		"routing": map[string]any{"rules": []any{
			map[string]any{"type": "field", "inboundTag": []string{"dns-internal"}, "outboundTag": "xdns-out"},
			map[string]any{"type": "field", "network": "udp", "port": "53", "outboundTag": "dns-out"},
		}},
		"inbounds": []any{map[string]any{
			"tag": "socks-in", "listen": "127.0.0.1", "port": 10808,
			"protocol": "socks",
			"settings": map[string]any{"udp": true},
			"sniffing": map[string]any{"enabled": true, "destOverride": []string{"http", "tls"}},
		}},
		"outbounds": []any{map[string]any{
			"tag": "xdns-out", "protocol": "vless",
			"settings": map[string]any{"vnext": []any{map[string]any{
				"address": host, "port": port,
				"users": []any{map[string]any{"id": user.UUID, "encryption": ib.XDNSEncryption}},
			}}},
			"streamSettings": map[string]any{
				"network":     "kcp",
				"kcpSettings": map[string]any{"tti": xdnsTTI},
				"finalmask":   json.RawMessage(xdnsClientFinalmask(ib.XDNSDomain, ib.XDNSResolvers)),
			},
		}, map[string]any{"tag": "dns-out", "protocol": "dns"}},
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return ""
	}
	return string(b)
}

func ReloadService() error {
	cmd := exec.Command("systemctl", "reload", "sing-box")
	if err := cmd.Run(); err != nil {
		log.Println("Warning: Failed to reload sing-box:", err)
		return err
	}
	log.Println("Sing-box config reloaded successfully")
	return nil
}

func ValidateRealitySNI(domain string) bool {
	_, err := net.LookupHost(domain)
	if err != nil {
		return false
	}

	conn, err := net.DialTimeout("tcp", domain+":443", 3*time.Second)
	if err != nil {
		return false
	}
	defer conn.Close()

	tlsConn := tls.Client(conn, &tls.Config{
		ServerName:         domain,
		InsecureSkipVerify: true,
	})
	defer tlsConn.Close()

	tlsConn.SetDeadline(time.Now().Add(3 * time.Second))
	err = tlsConn.Handshake()
	return err == nil
}

// checkLimits — перевод в expired при исчерпании лимита (за всё время).
// Сбор трафика — service/traffic.go.
func checkLimits(username string) {
	var user database.User
	if err := database.DB.Where("username = ?", username).First(&user).Error; err == nil {
		if user.TrafficLimit > 0 && user.TrafficUsed >= user.TrafficLimit {
			if user.Status == "active" {
				database.DB.Model(&user).Update("status", "expired")
				log.Printf("User %s expired due to traffic limit", username)
				GenerateAndReload()
				GenerateAndReloadTelemet()
			}
		}
	}
}
