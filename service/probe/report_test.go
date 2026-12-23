package probe

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"vpnbot/database"
)

var testNow = time.Date(2026, 12, 22, 18, 0, 0, 0, time.UTC)

func testDB(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared", strings.ReplaceAll(t.Name(), "/", "_"))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&database.ProbeResult{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	return db
}

func goodReport(runID string) Report {
	return Report{
		RunID: runID, TakenAt: testNow.Add(-time.Minute).Unix(), Operator: "МТС", NetType: "cellular",
		Results: []ReportResult{
			{ID: "entry:www.site.test:443", Mode: ModeBytes, Kind: KindEntry, OK: true, Bytes: 262144, Ms: 900},
			{ID: "ru:ya.ru", Mode: ModeReach, Kind: KindRU, OK: true, Ms: 120},
		},
	}
}

// Часы телефона врут часто. Замер из-за этого терять нельзя: берём время приёма.
func TestNormalize_ClockSkewUsesNow(t *testing.T) {
	for _, taken := range []time.Time{
		time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
		{},
	} {
		r := goodReport("run-00000001")
		r.TakenAt = taken.Unix()
		if err := r.Normalize(testNow); err != nil {
			t.Fatalf("время %v: отчёт отклонён: %v", taken, err)
		}
		if r.TakenAt != testNow.Unix() {
			t.Errorf("время %v: TakenAt = %d, ждали время приёма %d", taken, r.TakenAt, testNow.Unix())
		}
	}
	r := goodReport("run-00000001")
	want := r.TakenAt
	if r.Normalize(testNow); r.TakenAt != want {
		t.Errorf("правдоподобное время замера изменено: %d → %d", want, r.TakenAt)
	}
}

// Канал живой только при 200 КБ. Что прислал телефон в поле ok — не важно.
func TestNormalize_RecomputesOK(t *testing.T) {
	r := goodReport("run-00000001")
	r.Results = []ReportResult{
		{ID: "a", Mode: ModeBytes, Kind: KindEntry, OK: true, Bytes: 10_000},
		{ID: "b", Mode: ModeBytes, Kind: KindEntry, OK: false, Bytes: 250_000},
		{ID: "c", Mode: ModeBytes, Kind: KindEntry, OK: true, Bytes: -5, Ms: -1},
		{ID: "d", Mode: ModeReach, Kind: KindRU, OK: true},
	}
	if err := r.Normalize(testNow); err != nil {
		t.Fatal(err)
	}
	if r.Results[0].OK {
		t.Error("10 КБ засчитаны как живой канал")
	}
	if !r.Results[1].OK {
		t.Error("250 КБ не засчитаны")
	}
	if r.Results[2].OK || r.Results[2].Bytes != 0 || r.Results[2].Ms != 0 {
		t.Errorf("отрицательные числа должны стать нулём: %+v", r.Results[2])
	}
	if !r.Results[3].OK {
		t.Error("для reach итог берётся из отчёта")
	}
}

// Строки приходят от чужого браузера и попадают в сообщение бота.
func TestNormalize_TrimsStrings(t *testing.T) {
	r := goodReport("run-00000001")
	r.Operator = "МТС\n" + strings.Repeat("я", 200)
	r.NetType = strings.Repeat("w", 100)
	r.Profile = strings.Repeat("п", 100) + "\t"
	r.Results[0].Err = "TypeError:\r\n" + strings.Repeat("e", 300)
	r.Results[0].Kind = "что-то своё"
	if err := r.Normalize(testNow); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		got string
		max int
	}{"оператор": {r.Operator, 32}, "сеть": {r.NetType, 16}, "профиль": {r.Profile, 64}, "ошибка": {r.Results[0].Err, 80}} {
		if n := utf8.RuneCountInString(c.got); n > c.max {
			t.Errorf("%s: %d знаков, ждали не больше %d", name, n, c.max)
		}
		if strings.ContainsAny(c.got, "\n\r\t") {
			t.Errorf("%s: остались управляющие символы: %q", name, c.got)
		}
	}
	if !strings.HasPrefix(r.Operator, "МТС ") {
		t.Errorf("оператор = %q, ждали начало «МТС »", r.Operator)
	}
	if r.Results[0].Kind != KindExtra {
		t.Errorf("неизвестный вид цели = %q, ждали %q", r.Results[0].Kind, KindExtra)
	}
}

func TestNormalize_Rejects(t *testing.T) {
	many := make([]ReportResult, 65)
	for i := range many {
		many[i] = ReportResult{ID: fmt.Sprintf("t%d", i), Mode: ModeReach, Kind: KindExtra}
	}
	cases := map[string]func(*Report){
		"пробел в run_id":     func(r *Report) { r.RunID = "a b c d e f" },
		"короткий run_id":     func(r *Report) { r.RunID = "short" },
		"длинный run_id":      func(r *Report) { r.RunID = strings.Repeat("a", 41) },
		"нет результатов":     func(r *Report) { r.Results = nil },
		"65 результатов":      func(r *Report) { r.Results = many },
		"неизвестный способ":  func(r *Report) { r.Results[0].Mode = "x" },
		"пустой id цели":      func(r *Report) { r.Results[0].ID = "" },
		"длинный id цели":     func(r *Report) { r.Results[0].ID = strings.Repeat("a", 97) },
		"перевод строки в id": func(r *Report) { r.Results[0].ID = "a\nb" },
	}
	for name, breakIt := range cases {
		r := goodReport("run-00000001")
		breakIt(&r)
		if err := r.Normalize(testNow); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, ждали ErrInvalid", name, err)
		}
	}
}

func TestSave_StoresRows(t *testing.T) {
	db := testDB(t)
	n, err := Save(db, 7, goodReport("run-00000001"), testNow)
	if err != nil || n != 2 {
		t.Fatalf("Save = %d, %v; ждали 2, nil", n, err)
	}
	var row database.ProbeResult
	if err := db.Where("target_id = ?", "entry:www.site.test:443").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.UserID != 7 || row.RunID != "run-00000001" || row.Operator != "МТС" || row.NetType != "cellular" ||
		row.Mode != ModeBytes || row.Kind != KindEntry || !row.OK || row.Bytes != 262144 || row.Ms != 900 {
		t.Errorf("строка в базе: %+v", row)
	}
	if !row.TakenAt.Equal(testNow.Add(-time.Minute)) || !row.ReceivedAt.Equal(testNow) {
		t.Errorf("времена: taken %v, received %v", row.TakenAt, row.ReceivedAt)
	}
}

// Телефон шлёт отчёт повторно, если не дождался ответа: дублей быть не должно.
func TestSave_ResendDoesNotDuplicate(t *testing.T) {
	db := testDB(t)
	if _, err := Save(db, 7, goodReport("run-00000001"), testNow); err != nil {
		t.Fatal(err)
	}
	n, err := Save(db, 7, goodReport("run-00000001"), testNow.Add(time.Minute))
	if err != nil || n != 0 {
		t.Errorf("повтор: Save = %d, %v; ждали 0, nil", n, err)
	}
	var count int64
	db.Model(&database.ProbeResult{}).Count(&count)
	if count != 2 {
		t.Errorf("в базе %d строк, ждали 2", count)
	}
}

func TestSave_RateLimit(t *testing.T) {
	db := testDB(t)
	for i := 1; i <= MaxRunsPerHour; i++ {
		if _, err := Save(db, 7, goodReport(fmt.Sprintf("run-%08d", i)), testNow); err != nil {
			t.Fatalf("прогон %d: %v", i, err)
		}
	}
	if _, err := Save(db, 7, goodReport("run-99999999"), testNow); !errors.Is(err, ErrRateLimited) {
		t.Errorf("31-й прогон за час: err = %v, ждали ErrRateLimited", err)
	}
	if _, err := Save(db, 7, goodReport(fmt.Sprintf("run-%08d", MaxRunsPerHour)), testNow); err != nil {
		t.Errorf("повтор уже принятого прогона отклонён: %v", err)
	}
	if _, err := Save(db, 8, goodReport("run-88888888"), testNow); err != nil {
		t.Errorf("лимит одного человека задел другого: %v", err)
	}
	if _, err := Save(db, 7, goodReport("run-77777777"), testNow.Add(61*time.Minute)); err != nil {
		t.Errorf("через час лимит должен отпустить: %v", err)
	}
}

func TestSave_InvalidStoresNothing(t *testing.T) {
	db := testDB(t)
	r := goodReport("bad id")
	if _, err := Save(db, 7, r, testNow); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, ждали ErrInvalid", err)
	}
	var count int64
	db.Model(&database.ProbeResult{}).Count(&count)
	if count != 0 {
		t.Errorf("негодный отчёт оставил %d строк", count)
	}
}

// SQLite сравнивает времена как строки: часы сервера не в UTC не должны ломать
// ни лимит, ни выборку за период.
func TestSave_RateLimit_NonUTCClock(t *testing.T) {
	db := testDB(t)
	now := testNow.In(time.FixedZone("MSK", 3*3600))
	for i := 1; i <= MaxRunsPerHour; i++ {
		if _, err := Save(db, 7, goodReport(fmt.Sprintf("run-%08d", i)), now); err != nil {
			t.Fatalf("прогон %d: %v", i, err)
		}
	}
	if _, err := Save(db, 7, goodReport("run-99999999"), now); !errors.Is(err, ErrRateLimited) {
		t.Errorf("31-й прогон за час при часах в MSK: err = %v, ждали ErrRateLimited", err)
	}
}

func TestLoad_NonUTCClock(t *testing.T) {
	db := testDB(t)
	r := goodReport("run-edge-0001")
	r.TakenAt = testNow.Add(-(7*24 - 1) * time.Hour).Unix() // на час свежее границы
	if _, err := Save(db, 7, r, testNow); err != nil {
		t.Fatal(err)
	}
	since := testNow.In(time.FixedZone("MSK", 3*3600)).AddDate(0, 0, -7)
	if rows := Load(db, since); len(rows) != 2 {
		t.Errorf("строк %d, ждали 2: замер свежее границы потерян", len(rows))
	}
}

// Лимит прогонов нельзя обойти, дописывая новые цели в уже принятый прогон.
func TestSave_KnownRunDoesNotGrow(t *testing.T) {
	db := testDB(t)
	if _, err := Save(db, 7, goodReport("run-00000001"), testNow); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		more := goodReport("run-00000001")
		more.Results = []ReportResult{{ID: fmt.Sprintf("extra-%d", i), Mode: ModeReach, Kind: KindExtra, OK: true}}
		if n, err := Save(db, 7, more, testNow); err != nil || n != 0 {
			t.Fatalf("дозапись в принятый прогон: Save = %d, %v; ждали 0, nil", n, err)
		}
	}
	var count int64
	db.Model(&database.ProbeResult{}).Count(&count)
	if count != 2 {
		t.Errorf("в базе %d строк, ждали 2: принятый прогон вырос", count)
	}
}

// Невидимые знаки из чужой строки дают в сообщении бота поддельные строки.
func TestNormalize_StripsInvisibleAndCollapsesSpaces(t *testing.T) {
	r := goodReport("run-00000001")
	r.Operator = "  Мой\u2028❌ 0/9   оператор\u202e\u200b  "
	if err := r.Normalize(testNow); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(r.Operator, "\u2028\u2029\u202e\u200b") {
		t.Errorf("в названии остались невидимые знаки: %q", r.Operator)
	}
	if r.Operator != "Мой ❌ 0/9 оператор" {
		t.Errorf("оператор = %q, ждали одну строку с одиночными пробелами", r.Operator)
	}
}

// Замер своего приложения: путь проверен настоящим соединением ядра (вид path),
// к прогону приложены версия приложения и повод замера.
func TestNormalize_AppFields(t *testing.T) {
	r := goodReport("run-00000001")
	r.Source, r.AppVersion, r.Trigger = "app", "1.0.0\n(7)", "stall"
	r.Results[0].Kind = KindPath
	if err := r.Normalize(testNow); err != nil || r.Results[0].Kind != KindPath || r.Trigger != "stall" || r.AppVersion != "1.0.0 (7)" || r.Source != "app" {
		t.Fatalf("%+v, %v", r, err)
	}
	r.Trigger = "что-то"
	_ = r.Normalize(testNow)
	if r.Trigger != "" {
		t.Error("неизвестный повод должен стать пустым")
	}
	for _, trig := range []string{"connect", "netchange", "stall", "daily", "task", "manual"} {
		r.Trigger = trig
		if _ = r.Normalize(testNow); r.Trigger != trig {
			t.Errorf("повод %q не принят: %q", trig, r.Trigger)
		}
	}
	r.AppVersion, r.Source = strings.Repeat("9", 40), "приложение\nномер два"
	_ = r.Normalize(testNow)
	if utf8.RuneCountInString(r.AppVersion) != 24 || utf8.RuneCountInString(r.Source) != 8 || strings.Contains(r.Source, "\n") {
		t.Errorf("версия %q и источник %q не обрезаны до 24 и 8 знаков", r.AppVersion, r.Source)
	}
}

func TestSave_StoresAppFields(t *testing.T) {
	db := testDB(t)
	r := goodReport("run-00000001")
	r.Source, r.AppVersion, r.Trigger = "app", "1.0.0", "netchange"
	r.Results[0].ID, r.Results[0].Kind = "path:DE-MSK-TCP", KindPath
	if n, err := Save(db, 7, r, testNow); err != nil || n != 2 {
		t.Fatalf("Save = %d, %v", n, err)
	}
	var rows []database.ProbeResult
	db.Find(&rows)
	for _, row := range rows {
		if row.Source != "app" || row.AppVersion != "1.0.0" || row.Trigger != "netchange" {
			t.Errorf("строка %s: источник %q, версия %q, повод %q", row.TargetID, row.Source, row.AppVersion, row.Trigger)
		}
	}
	var path database.ProbeResult
	if err := db.Where("target_id = ?", "path:DE-MSK-TCP").First(&path).Error; err != nil || path.Kind != KindPath || !path.OK {
		t.Errorf("строка пути: %+v, %v", path, err)
	}
}
