package probe

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"vpnbot/database"
)

const (
	// MinBytes — сколько надо выкачать, чтобы считать канал живым. Под белым
	// списком соединение устанавливается, а данные не идут.
	MinBytes = 200_000
	// BlobBytes — размер файла выкачки.
	BlobBytes = 262_144

	MaxResults     = 64
	MaxRunsPerHour = 30

	maxResultIDLen = 96
	maxSkewPast    = 30 * 24 * time.Hour // отчёт мог пролежать в очереди телефона
	maxSkewFuture  = 24 * time.Hour
)

var (
	ErrInvalid     = errors.New("probe: invalid report")
	ErrRateLimited = errors.New("probe: too many runs")

	runIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,40}$`)
)

// ReportResult — замер одной цели, как его прислала страница или приложение.
type ReportResult struct {
	ID    string `json:"id"`
	Mode  string `json:"mode"`
	Kind  string `json:"kind"`
	OK    bool   `json:"ok"`
	Bytes int64  `json:"bytes"`
	Ms    int64  `json:"ms"`
	Err   string `json:"err"`
}

// Report — один прогон.
type Report struct {
	RunID    string         `json:"run_id"`
	TakenAt  int64          `json:"taken_at"` // unix-секунды по часам телефона
	Operator string         `json:"operator"`
	NetType  string         `json:"net_type"`
	Profile  string         `json:"profile"`
	Results  []ReportResult `json:"results"`

	// Источник ставит обработчик, а не клиент: "page" — страница, "app" — приложение.
	Source     string `json:"source"`
	AppVersion string `json:"app_version"`
	Trigger    string `json:"trigger"` // повод замера, см. validTrigger
}

// Clean делает из чужой строки одну строку не длиннее max знаков: она попадёт
// в сообщение бота и в сводку.
func Clean(s string, max int) string {
	// Невидимые разделители строк и знаки направления письма (U+2028, U+202E…)
	// дали бы в сообщении бота поддельные строки, поэтому уходят вместе с управляющими.
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
	}
	return s
}

func validKind(k string) bool {
	switch k {
	case KindRU, KindWorld, KindEntry, KindPort, KindTunnel, KindExtra, KindPath:
		return true
	}
	return false
}

// validTrigger — поводы, по которым приложение мерит само.
func validTrigger(s string) bool {
	switch s {
	case "connect", "netchange", "stall", "daily", "task", "manual":
		return true
	}
	return false
}

// Normalize проверяет отчёт и приводит его поля к виду, годному для базы.
// Отклоняется только то, что нельзя сохранить осмысленно; всё остальное
// исправляется на месте: замер из мобильной сети дороже аккуратности формы.
func (r *Report) Normalize(now time.Time) error {
	if !runIDRe.MatchString(r.RunID) || len(r.Results) == 0 || len(r.Results) > MaxResults {
		return ErrInvalid
	}
	taken := time.Unix(r.TakenAt, 0)
	if taken.Before(now.Add(-maxSkewPast)) || taken.After(now.Add(maxSkewFuture)) {
		r.TakenAt = now.Unix()
	}
	r.Operator = Clean(r.Operator, 32)
	r.NetType = Clean(r.NetType, 16)
	r.Profile = Clean(r.Profile, 64)
	r.Source = Clean(r.Source, 8)
	r.AppVersion = Clean(r.AppVersion, 24)
	if !validTrigger(r.Trigger) {
		r.Trigger = ""
	}
	for i := range r.Results {
		res := &r.Results[i]
		if res.ID == "" || len(res.ID) > maxResultIDLen || res.ID != Clean(res.ID, maxResultIDLen) || !validMode(res.Mode) {
			return ErrInvalid
		}
		if !validKind(res.Kind) {
			res.Kind = KindExtra
		}
		if res.Bytes < 0 {
			res.Bytes = 0
		}
		if res.Ms < 0 {
			res.Ms = 0
		}
		if res.Mode == ModeBytes {
			// Итог выкачки считает сервер: правило 200 КБ не зависит от страницы.
			res.OK = res.Bytes >= MinBytes
		}
		res.Err = Clean(res.Err, 80)
	}
	return nil
}

// Save проверяет и сохраняет прогон. Возвращает число новых строк: повтор
// уже принятого прогона даёт 0 и не считается ошибкой.
func Save(db *gorm.DB, userID uint, r Report, now time.Time) (int, error) {
	if err := r.Normalize(now); err != nil {
		return 0, err
	}

	var known int64
	db.Model(&database.ProbeResult{}).Where("user_id = ? AND run_id = ?", userID, r.RunID).Count(&known)
	if known > 0 {
		// Прогон принят целиком одной вставкой. Дозапись в него новых целей
		// обходила бы лимит прогонов, поэтому повтор ничего не меняет.
		return 0, nil
	}
	{
		var runs int64
		db.Model(&database.ProbeResult{}).
			// UTC: SQLite сравнивает времена как строки, а в базе они в UTC.
			Where("user_id = ? AND received_at > ?", userID, now.Add(-time.Hour).UTC()).
			Distinct("run_id").Count(&runs)
		if runs >= MaxRunsPerHour {
			return 0, ErrRateLimited
		}
	}

	rows := make([]database.ProbeResult, 0, len(r.Results))
	for _, res := range r.Results {
		rows = append(rows, database.ProbeResult{
			RunID: r.RunID, TargetID: res.ID, UserID: userID,
			TakenAt: time.Unix(r.TakenAt, 0).UTC(), ReceivedAt: now.UTC(),
			Operator: r.Operator, NetType: r.NetType, Profile: r.Profile,
			Source: r.Source, AppVersion: r.AppVersion, Trigger: r.Trigger,
			Mode: res.Mode, Kind: res.Kind, OK: res.OK, Bytes: res.Bytes, Ms: res.Ms, Err: res.Err,
		})
	}
	tx := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows)
	return int(tx.RowsAffected), tx.Error
}
