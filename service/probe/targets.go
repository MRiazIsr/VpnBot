package probe

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"

	"vpnbot/database"
)

// Способы замера. Страница умеет ровно эти четыре.
const (
	ModeBytes = "bytes" // выкачка с подсчётом байт; нужен CORS на стороне цели
	ModeReach = "reach" // запрос без чтения ответа: цель ответила по HTTP
	ModeKnock = "knock" // любой исход до тайм-аута: порт ответил (сертификат чужой)
	ModeImg   = "img"   // картинка загрузилась целиком; для чужих хостов без CORS
)

// Виды целей: по ним сервер делает вывод о прогоне.
const (
	KindRU     = "control_ru"    // российский адрес из белых списков
	KindWorld  = "control_world" // зарубежный адрес, не заблокированный в России
	KindEntry  = "entry"         // наш адрес входа, порт 443
	KindPort   = "port"          // порт профиля
	KindTunnel = "tunnel"        // адрес, достижимый из России только через VPN
	KindExtra  = "extra"         // своя цель из файла
	KindPath   = "path"          // путь своего приложения: настоящее соединение ядра и выкачка
)

const (
	maxExtraTargets = 32
	maxTargetIDLen  = 64
)

// Target — одна цель замера, как её получает страница.
type Target struct {
	ID    string `json:"id"`
	URL   string `json:"url"`
	Mode  string `json:"mode"`
	Kind  string `json:"kind"`
	Label string `json:"label,omitempty"`
}

// Config — настройки зонда из окружения.
type Config struct {
	Host       string   // хост страницы, например www.example.org
	EntryHosts []string // имена адресов входа; у каждого адреса своё имя
	TunnelURL  string   // адрес API, закрытый из России: его выкачка доказывает VPN
	ExtraPath  string   // файл со своими целями (JSON-массив Target)
}

// Enabled — без хоста страницы зонд выключен целиком.
func (c Config) Enabled() bool { return c.Host != "" }

// CleanHost оставляет от значения только имя хоста: люди вписывают в секреты
// адрес со схемой и косой чертой.
func CleanHost(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "https://"), "http://")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	return s
}

func ConfigFromEnv() Config {
	cfg := Config{
		Host:      CleanHost(os.Getenv("PROBE_HOST")),
		TunnelURL: strings.TrimRight(strings.TrimSpace(os.Getenv("PROBE_TUNNEL_URL")), "/"),
		ExtraPath: strings.TrimSpace(os.Getenv("PROBE_TARGETS_PATH")),
	}
	for _, h := range strings.Split(os.Getenv("PROBE_ENTRY_HOSTS"), ",") {
		if h = CleanHost(h); h != "" {
			cfg.EntryHosts = append(cfg.EntryHosts, h)
		}
	}
	if len(cfg.EntryHosts) == 0 && cfg.Host != "" {
		cfg.EntryHosts = []string{cfg.Host}
	}
	return cfg
}

func validMode(m string) bool {
	return m == ModeBytes || m == ModeReach || m == ModeKnock || m == ModeImg
}

// LoadExtra читает свои цели. Файл правят руками на сервере, поэтому любая
// его ошибка — строка в лог и пустой список, а не отказ всей выдачи.
func LoadExtra(path string) []Target {
	if path == "" {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("probe: extra targets: %v", err)
		}
		return nil
	}
	var raw []Target
	if err := json.Unmarshal(data, &raw); err != nil {
		log.Printf("probe: extra targets %s: %v", path, err)
		return nil
	}
	var out []Target
	for _, t := range raw {
		if t.ID == "" || len(t.ID) > maxTargetIDLen || !validMode(t.Mode) || !strings.HasPrefix(t.URL, "https://") {
			log.Printf("probe: extra target %q skipped", t.ID)
			continue
		}
		if t.Kind != KindRU && t.Kind != KindWorld {
			t.Kind = KindExtra
		}
		if out = append(out, t); len(out) == maxExtraTargets {
			break
		}
	}
	return out
}

// BuildTargets собирает список целей прогона. Чистая функция: порядок в списке —
// порядок замера на телефоне.
func BuildTargets(cfg Config, inbounds []database.InboundConfig, extra []Target) []Target {
	var out []Target
	if cfg.TunnelURL != "" {
		out = append(out, Target{ID: "tunnel", URL: cfg.TunnelURL + "/check/blob.bin", Mode: ModeBytes, Kind: KindTunnel})
	}
	out = append(out,
		Target{ID: "ru:ya.ru", URL: "https://ya.ru/", Mode: ModeReach, Kind: KindRU},
		Target{ID: "ru:vk.com", URL: "https://vk.com/", Mode: ModeReach, Kind: KindRU},
		Target{ID: "world:wikipedia.org", URL: "https://www.wikipedia.org/", Mode: ModeReach, Kind: KindWorld},
		Target{ID: "world:github.com", URL: "https://github.com/", Mode: ModeReach, Kind: KindWorld},
	)
	if len(cfg.EntryHosts) == 0 {
		return append(out, extra...)
	}
	for _, h := range cfg.EntryHosts {
		out = append(out, Target{ID: "entry:" + h + ":443", URL: "https://" + h + "/check/blob.bin", Mode: ModeBytes, Kind: KindEntry})
	}

	// Браузер умеет только TCP+TLS: hysteria2 и xdns идут по UDP, mask ждёт не TLS.
	var tcp []database.InboundConfig
	for _, ib := range inbounds {
		if ib.Enabled && (ib.Protocol == "vless" || ib.Protocol == "shadowtls") {
			tcp = append(tcp, ib)
		}
	}
	sort.SliceStable(tcp, func(i, j int) bool { return tcp[i].ListenPort < tcp[j].ListenPort })

	own := strings.TrimPrefix(cfg.Host, "www.")
	seen := map[int]bool{}
	for _, ib := range tcp {
		if seen[ib.ListenPort] {
			continue
		}
		seen[ib.ListenPort] = true
		sni := strings.ToLower(ib.SNI)
		if sni == own || strings.HasSuffix(sni, "."+own) {
			// Reality отдаёт чужого клиента сайту с нашим сертификатом, поэтому
			// через такой порт браузер качает настоящие данные.
			for _, h := range cfg.EntryHosts {
				out = append(out, Target{
					ID:   fmt.Sprintf("port:%s:%d", h, ib.ListenPort),
					URL:  fmt.Sprintf("https://%s:%d/check/blob.bin", h, ib.ListenPort),
					Mode: ModeBytes, Kind: KindPort, Label: ib.Tag,
				})
			}
			continue
		}
		h := cfg.EntryHosts[0]
		out = append(out, Target{
			ID:   fmt.Sprintf("port:%s:%d", h, ib.ListenPort),
			URL:  fmt.Sprintf("https://%s:%d/", h, ib.ListenPort),
			Mode: ModeKnock, Kind: KindPort, Label: ib.Tag,
		})
	}
	return append(out, extra...)
}

// Profiles — названия профилей, которые человеку выдавали: из них он выбирает
// включённый, когда замер идёт через VPN.
func Profiles(inbounds []database.InboundConfig) []string {
	var out []string
	for _, ib := range inbounds {
		if !ib.Enabled || ib.Hidden {
			continue
		}
		name := ib.DisplayName
		if name == "" {
			name = ib.Tag
		}
		out = append(out, name)
	}
	return out
}
