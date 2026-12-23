package probe

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"vpnbot/database"
)

func run(runID, operator, profile string, at time.Time, rows ...database.ProbeResult) []database.ProbeResult {
	for i := range rows {
		rows[i].RunID, rows[i].Operator, rows[i].Profile, rows[i].TakenAt = runID, operator, profile, at
	}
	return rows
}

func target(id, kind, mode string, ok bool, bytes int64) database.ProbeResult {
	return database.ProbeResult{TargetID: id, Kind: kind, Mode: mode, OK: ok, Bytes: bytes}
}

func stat(op OperatorSummary, id string) (TargetStat, bool) {
	for _, ts := range op.Targets {
		if ts.ID == id {
			return ts, true
		}
	}
	return TargetStat{}, false
}

func TestSummarize(t *testing.T) {
	t1, t2, t3 := testNow.Add(-3*time.Hour), testNow.Add(-2*time.Hour), testNow.Add(-time.Hour)
	var rows []database.ProbeResult
	// МТС: сначала всё открыто, потом белый список. В прямом прогоне есть и проба
	// туннеля — она отвечает на вопрос «включён ли VPN», а не «работает ли туннель».
	rows = append(rows, run("r1", "МТС", "", t1,
		target("tunnel", KindTunnel, ModeBytes, false, 0),
		target("ru:ya.ru", KindRU, ModeReach, true, 0),
		target("world:github.com", KindWorld, ModeReach, true, 0),
		target("entry:www.site.test:443", KindEntry, ModeBytes, true, 262144))...)
	rows = append(rows, run("r3", "МТС", "", t3,
		target("tunnel", KindTunnel, ModeBytes, false, 0),
		target("ru:ya.ru", KindRU, ModeReach, true, 0),
		target("world:github.com", KindWorld, ModeReach, false, 0),
		target("entry:www.site.test:443", KindEntry, ModeBytes, false, 16000))...)
	// Тот же оператор, замер через VPN: на вывод о сети оператора не влияет.
	rows = append(rows, run("r4", "МТС", "DE-WL", testNow,
		target("tunnel", KindTunnel, ModeBytes, true, 262144))...)
	// Оператор не указан, VPN без названия профиля.
	rows = append(rows, run("r2", "", "", t2,
		target("tunnel", KindTunnel, ModeBytes, true, 262144))...)

	got := Summarize(rows)
	if len(got) != 2 {
		t.Fatalf("операторов %d, ждали 2: %+v", len(got), got)
	}
	mts, unknown := got[0], got[1]
	if mts.Operator != "МТС" || unknown.Operator != "не указан" {
		t.Fatalf("порядок: %q, %q; первым идёт тот, у кого замер свежее", mts.Operator, unknown.Operator)
	}
	if mts.Runs != 2 || !mts.LastAt.Equal(t3) || mts.LastVerdict != VerdictWhitelist {
		t.Errorf("МТС, сеть: прогонов %d, последний %v, вывод %q", mts.Runs, mts.LastAt, mts.LastVerdict)
	}
	if mts.VPNRuns != 1 || !mts.VPNLastAt.Equal(testNow) || mts.VPNLastVerdict != VerdictTunnel {
		t.Errorf("МТС, VPN: прогонов %d, последний %v, вывод %q", mts.VPNRuns, mts.VPNLastAt, mts.VPNLastVerdict)
	}
	if mts.Verdicts[VerdictOpen] != 1 || mts.Verdicts[VerdictWhitelist] != 1 || mts.Verdicts[VerdictTunnel] != 1 {
		t.Errorf("МТС: выводы %v", mts.Verdicts)
	}
	entry, _ := stat(mts, "entry:www.site.test:443")
	if entry.OK != 1 || entry.Fail != 1 || entry.LastOK || entry.LastBytes != 16000 || !entry.LastAt.Equal(t3) || entry.Mode != ModeBytes {
		t.Errorf("МТС, вход 443: %+v", entry)
	}
	if _, ok := stat(mts, "tunnel"); ok {
		t.Error("проба туннеля из прямого прогона попала в сводку как отказ туннеля")
	}
	if ts, ok := stat(mts, "tunnel: DE-WL"); !ok || ts.OK != 1 || ts.Fail != 0 {
		t.Errorf("МТС, туннель DE-WL: %+v, есть=%v", ts, ok)
	}
	for i := 1; i < len(mts.Targets); i++ {
		if mts.Targets[i-1].ID > mts.Targets[i].ID {
			t.Errorf("цели не по порядку: %q перед %q", mts.Targets[i-1].ID, mts.Targets[i].ID)
		}
	}
	if unknown.Runs != 0 || unknown.LastVerdict != "" || unknown.VPNRuns != 1 || unknown.VPNLastVerdict != VerdictTunnel {
		t.Errorf("замер только через VPN: %+v", unknown)
	}
	if len(unknown.Targets) != 1 || unknown.Targets[0].ID != "tunnel: профиль не указан" {
		t.Errorf("туннель без названия профиля: %+v", unknown.Targets)
	}
}

// Замер по Wi-Fi говорит о домашней сети, а не об операторе.
func TestSummarize_WifiIsSeparate(t *testing.T) {
	rows := run("r1", "МТС", "", testNow, target("ru:ya.ru", KindRU, ModeReach, true, 0))
	rows[0].NetType = "wifi"
	rows = append(rows, run("r2", "МТС", "", testNow.Add(-time.Hour), target("ru:ya.ru", KindRU, ModeReach, false, 0))...)
	got := Summarize(rows)
	if len(got) != 2 || got[0].Operator != "МТС, Wi-Fi" || got[1].Operator != "МТС" {
		t.Fatalf("ждали отдельные группы «МТС, Wi-Fi» и «МТС»: %+v", got)
	}
}

// «мтс», «МТС » и «МТС» — один оператор: иначе сводка дробится.
func TestSummarize_OperatorCase(t *testing.T) {
	var rows []database.ProbeResult
	for i, name := range []string{"МТС", "мтс", "Мтс"} {
		rows = append(rows, run(fmt.Sprintf("r%d", i), name, "", testNow.Add(time.Duration(i)*time.Minute),
			target("ru:ya.ru", KindRU, ModeReach, true, 0))...)
	}
	got := Summarize(rows)
	if len(got) != 1 || got[0].Runs != 3 || got[0].Operator != "МТС" {
		t.Fatalf("ждали одну группу «МТС» с тремя прогонами: %+v", got)
	}
}

func TestFormatSummary(t *testing.T) {
	msk := time.FixedZone("MSK", 3*3600)
	if got := FormatSummary(nil, msk); len(got) != 1 || got[0] != "Замеров нет." {
		t.Errorf("пустая сводка: %q", got)
	}

	at := time.Date(2026, 12, 22, 15, 40, 0, 0, time.UTC)
	got := FormatSummary([]OperatorSummary{{
		Operator: "МТС", Runs: 3, LastAt: at, LastVerdict: VerdictWhitelist,
		VPNRuns: 1, VPNLastAt: at.Add(time.Hour), VPNLastVerdict: VerdictTunnel,
		Verdicts: map[string]int{VerdictWhitelist: 2, VerdictOpen: 1, VerdictTunnel: 1},
		Targets: []TargetStat{
			{ID: "port:www.site.test:2056", Mode: ModeKnock, OK: 3, LastOK: true, LastAt: at},
			{ID: "port:www.site.test:2063", Mode: ModeBytes, OK: 2, Fail: 1, LastOK: false, LastAt: at, LastBytes: 16384},
			{ID: "ru:ya.ru", Mode: ModeReach, OK: 3, LastOK: true, LastAt: at},
		},
	}}, msk)
	if len(got) != 1 {
		t.Fatalf("ждали одно сообщение, получили %d", len(got))
	}
	for _, want := range []string{
		"МТС",
		"Сеть: прогонов 3, последний 22.12 18:40 — белый список",
		"VPN: прогонов 1, последний 22.12 19:40 — туннель работает",
		"❌ 2/3 port:www.site.test:2063 — 16 КБ, 22.12 18:40",
		"✅ 3/3 ru:ya.ru — 22.12 18:40",
		// Стук в порт — не выкачка: под белым списком он проходит почти всегда.
		"▫️ порт ответил 3/3 port:www.site.test:2056 — без данных, 22.12 18:40",
	} {
		if !strings.Contains(got[0], want) {
			t.Errorf("в сообщении нет %q:\n%s", want, got[0])
		}
	}
	if strings.Contains(got[0], "✅ 3/3 port:www.site.test:2056") {
		t.Errorf("стук в порт показан как удачная выкачка:\n%s", got[0])
	}

	// Telegram не примет сообщение длиннее 4096 знаков.
	big := OperatorSummary{Operator: "МТС", Runs: 1, LastAt: at, LastVerdict: VerdictOpen, Verdicts: map[string]int{VerdictOpen: 1}}
	for i := 0; i < 300; i++ {
		big.Targets = append(big.Targets, TargetStat{ID: fmt.Sprintf("port:www.site.test:%d", 20000+i), Mode: ModeBytes, OK: 1, LastOK: true, LastAt: at, LastBytes: 262144})
	}
	long := FormatSummary([]OperatorSummary{big}, msk)
	if n := utf8.RuneCountInString(long[0]); n > 4000 {
		t.Errorf("сообщение из %d знаков, ждали не больше 4000", n)
	}
	if !strings.Contains(long[0], "ещё") {
		t.Errorf("обрезанное сообщение должно говорить, сколько целей не показано")
	}
}

// Название оператора — свободный текст. Тридцать названий не должны давать
// тридцать сообщений: Telegram оборвёт рассылку.
func TestFormatSummary_CapsOperators(t *testing.T) {
	var ops []OperatorSummary
	for i := 0; i < 30; i++ {
		ops = append(ops, OperatorSummary{Operator: fmt.Sprintf("оператор %d", i), Runs: 1, LastAt: testNow, LastVerdict: VerdictOpen, Verdicts: map[string]int{VerdictOpen: 1}})
	}
	got := FormatSummary(ops, time.UTC)
	if len(got) != MaxSummaryOperators+1 {
		t.Fatalf("сообщений %d, ждали %d и строку об остальных", len(got), MaxSummaryOperators)
	}
	if want := fmt.Sprintf("ещё операторов: %d", 30-MaxSummaryOperators); !strings.Contains(got[len(got)-1], want) {
		t.Errorf("последнее сообщение %q, ждали %q", got[len(got)-1], want)
	}
}

func TestLoad_SinceAndOrder(t *testing.T) {
	db := testDB(t)
	old := goodReport("run-old-0001")
	old.TakenAt = testNow.Add(-10 * 24 * time.Hour).Unix()
	if _, err := Save(db, 7, old, testNow); err != nil {
		t.Fatal(err)
	}
	if _, err := Save(db, 7, goodReport("run-new-0001"), testNow); err != nil {
		t.Fatal(err)
	}
	rows := Load(db, testNow.Add(-7*24*time.Hour))
	if len(rows) != 2 {
		t.Fatalf("строк %d, ждали 2 — только свежий прогон", len(rows))
	}
	for _, r := range rows {
		if r.RunID != "run-new-0001" {
			t.Errorf("в выборке старый прогон %q", r.RunID)
		}
	}
}

// Прогон приложения идёт мимо туннеля и несёт цели вида path: в сводке это
// обычный прямой прогон, а каждый путь — отдельная строка.
func TestSummarize_AppRunIsDirectRunWithPathTargets(t *testing.T) {
	rows := run("r1", "МТС", "", testNow,
		target("ru:ya.ru", KindRU, ModeReach, true, 0),
		target("world:github.com", KindWorld, ModeReach, true, 0),
		target("path:DE-MSK-TCP", KindPath, ModeBytes, true, 262144),
		target("path:MSK-XHTTP", KindPath, ModeBytes, false, 0))

	got := Summarize(rows)
	if len(got) != 1 || got[0].Runs != 1 || got[0].VPNRuns != 0 || got[0].LastVerdict != VerdictOpen {
		t.Fatalf("сводка: %+v", got)
	}
	alive, ok := stat(got[0], "path:DE-MSK-TCP")
	if !ok || alive.OK != 1 || !alive.LastOK || alive.LastBytes != 262144 {
		t.Errorf("живой путь: %+v, найден %v", alive, ok)
	}
	if dead, ok := stat(got[0], "path:MSK-XHTTP"); !ok || dead.Fail != 1 || dead.LastOK {
		t.Errorf("мёртвый путь: %+v, найден %v", dead, ok)
	}
}
