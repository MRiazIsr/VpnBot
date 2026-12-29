package dispatcher

import (
	"os"
	"strings"
	"time"

	"vpnbot/database"
	"vpnbot/service/probe"
)

// Числа, которые приложение получает с сервера и не хранит у себя.
const (
	refreshSeconds  = 6 * 60 * 60 // как часто приложение перечитывает настройки
	probePauseMs    = 2000        // пауза между целями: частые рукопожатия к одному SNI дают заморозку
	taskBudgetBytes = 2_000_000   // расход на пробы с сервера за сутки
	// Суточный расход приложения на проверку своих путей; считается только в мобильной сети.
	checkBudgetBytes = 15_000_000
	holdSeconds      = 300 // не уходить с нового пути раньше
	retrySeconds     = 300 // повтор, когда живых путей нет

	// minSecretLen — как у ключей зонда и JWT: с более коротким секретом хеши
	// кодов и ключей подбираются.
	minSecretLen = 32
)

// Settings — настройки раздела из окружения.
type Settings struct {
	Hosts      []string // адреса диспетчера для приложения, со схемой, без косой черты в конце
	SupportURL string
}

// SettingsFromEnv читает APP_HOSTS (адреса через запятую) и SUPPORT_URL.
func SettingsFromEnv() Settings {
	s := Settings{SupportURL: strings.TrimSpace(os.Getenv("SUPPORT_URL"))}
	for _, h := range strings.Split(os.Getenv("APP_HOSTS"), ",") {
		h = strings.TrimRight(strings.TrimSpace(h), "/")
		if h != "" && !strings.Contains(h, "://") {
			h = "https://" + h // в секреты часто вписывают одно имя
		}
		// Только https: по этому адресу приложение шлёт ключ устройства.
		if strings.HasPrefix(h, "https://") {
			s.Hosts = append(s.Hosts, h)
		}
	}
	return s
}

// Enabled — без адресов диспетчера раздел выключен целиком.
func (s Settings) Enabled() bool { return len(s.Hosts) > 0 }

// Ready — работает ли раздел: заданы адреса и секрет годится для хешей.
func Ready(s Settings, secret []byte) bool {
	return s.Enabled() && len(secret) >= minSecretLen
}

type Account struct {
	Status       string     `json:"status"`
	ExpiresAt    *time.Time `json:"expires_at"`
	TrafficUsed  int64      `json:"traffic_used"`
	TrafficLimit int64      `json:"traffic_limit"`
	Devices      int64      `json:"devices"`
}

type ProbePlan struct {
	Targets          []probe.Target `json:"targets"`            // без цели вида tunnel
	PathURL          string         `json:"path_url"`           // что качать через каждый путь
	MinBytes         int64          `json:"min_bytes"`          // сколько выкачать, чтобы путь считался живым
	PauseMs          int            `json:"pause_ms"`           // пауза между целями
	TaskBudgetBytes  int64          `json:"task_budget_bytes"`  // расход на пробы с сервера в сутки
	CheckBudgetBytes int64          `json:"check_budget_bytes"` // расход на проверку путей в сутки, в мобильной сети
	HoldSeconds      int            `json:"hold_seconds"`       // не уходить с нового пути раньше
	RetrySeconds     int            `json:"retry_seconds"`      // повтор, когда живых путей нет
}

// Update — последняя версия приложения. Пока только номер: файл человек берёт в
// боте. Адрес файла и контрольная сумма появятся здесь же вместе с обновлением
// из приложения.
type Update struct {
	Version string `json:"version"` // пусто, пока файл боту не прислан
}

// Config — всё, что приложение получает одним запросом.
type Config struct {
	Links          []string  `json:"links"`
	Calls          []string  `json:"calls"` // комнаты звонков (olcrtc://); отдельно от links: те разбирает Xray
	Account        Account   `json:"account"`
	Probe          ProbePlan `json:"probe"`
	Hosts          []string  `json:"hosts"`
	SupportURL     string    `json:"support_url"`
	Update         Update    `json:"update"` // заполняет вызывающий: LatestRelease
	RefreshSeconds int       `json:"refresh_seconds"`
}

// BuildConfig собирает ответ с настройками. Чистая функция: links, calls и
// targets готовит вызывающий.
func BuildConfig(user database.User, devices int64, links, calls []string, pc probe.Config, targets []probe.Target, s Settings) Config {
	cfg := Config{
		Links: []string{},
		Calls: []string{},
		Account: Account{
			Status: user.Status, ExpiresAt: user.ExpiryDate,
			TrafficUsed: user.TrafficUsed, TrafficLimit: user.TrafficLimit, Devices: devices,
		},
		Probe: ProbePlan{
			Targets: []probe.Target{}, MinBytes: probe.MinBytes, PauseMs: probePauseMs,
			TaskBudgetBytes: taskBudgetBytes, CheckBudgetBytes: checkBudgetBytes,
			HoldSeconds: holdSeconds, RetrySeconds: retrySeconds,
		},
		Hosts: s.Hosts, SupportURL: s.SupportURL, RefreshSeconds: refreshSeconds,
	}
	if user.Status == "active" {
		cfg.Links = append(cfg.Links, links...)
		cfg.Calls = append(cfg.Calls, calls...)
	}
	if !pc.Enabled() {
		return cfg
	}
	for _, t := range targets {
		// Туннель страница проверяет одной целью; приложение мерит каждый путь само.
		if t.Kind != probe.KindTunnel {
			cfg.Probe.Targets = append(cfg.Probe.Targets, t)
		}
	}
	cfg.Probe.PathURL = "https://" + pc.Host + "/check/blob.bin"
	if pc.TunnelURL != "" {
		cfg.Probe.PathURL = pc.TunnelURL + "/check/blob.bin"
	}
	return cfg
}
