package probe

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"vpnbot/database"
)

const (
	// telegramLimit — с запасом от 4096: длиннее Telegram сообщение не примет.
	telegramLimit = 4000
	// MaxSummaryOperators — сколько операторов бот показывает. Название — свободный
	// текст, и сообщение на каждое Telegram оборвёт по лимиту частоты.
	MaxSummaryOperators = 8
)

// TargetStat — как одна цель вела себя у одного оператора за период.
type TargetStat struct {
	ID        string    `json:"id"`
	Mode      string    `json:"mode"`
	OK        int       `json:"ok"`
	Fail      int       `json:"fail"`
	LastOK    bool      `json:"last_ok"`
	LastAt    time.Time `json:"last_at"`
	LastBytes int64     `json:"last_bytes"`
}

// OperatorSummary — сводка по одному оператору. Прогоны через VPN считаются
// отдельно: они говорят о профиле, а не о сети оператора.
type OperatorSummary struct {
	Operator       string         `json:"operator"`
	Runs           int            `json:"runs"`
	LastAt         time.Time      `json:"last_at"`
	LastVerdict    string         `json:"last_verdict"`
	VPNRuns        int            `json:"vpn_runs"`
	VPNLastAt      time.Time      `json:"vpn_last_at"`
	VPNLastVerdict string         `json:"vpn_last_verdict"`
	Verdicts       map[string]int `json:"verdicts"`
	Targets        []TargetStat   `json:"targets"`
}

// freshest — время самого свежего замера оператора, прямого или через VPN.
func (o OperatorSummary) freshest() time.Time {
	if o.VPNLastAt.After(o.LastAt) {
		return o.VPNLastAt
	}
	return o.LastAt
}

// Load читает замеры с момента since, от старых к новым.
func Load(db *gorm.DB, since time.Time) []database.ProbeResult {
	var rows []database.ProbeResult
	// UTC: SQLite сравнивает времена как строки, а в базе они в UTC.
	db.Where("taken_at >= ?", since.UTC()).Order("taken_at, id").Find(&rows)
	return rows
}

// Summarize сводит замеры по операторам. Первым идёт оператор со свежим замером.
func Summarize(rows []database.ProbeResult) []OperatorSummary {
	// Прогоны в порядке времени: «последний» ниже — это просто последний увиденный.
	byRun := map[string][]database.ProbeResult{}
	var runIDs []string
	for _, r := range rows {
		if _, ok := byRun[r.RunID]; !ok {
			runIDs = append(runIDs, r.RunID)
		}
		byRun[r.RunID] = append(byRun[r.RunID], r)
	}
	sort.SliceStable(runIDs, func(i, j int) bool {
		return byRun[runIDs[i]][0].TakenAt.Before(byRun[runIDs[j]][0].TakenAt)
	})

	ops := map[string]*OperatorSummary{}
	stats := map[string]map[string]*TargetStat{}
	for _, id := range runIDs {
		run := byRun[id]

		// «мтс» и «МТС» — один оператор; показываем так, как написали первым.
		name := strings.Join(strings.Fields(run[0].Operator), " ")
		if name == "" {
			name = "не указан"
		}
		key := strings.ToLower(name)
		if run[0].NetType == "wifi" {
			// Замер по Wi-Fi говорит о домашней сети, а не об операторе.
			name, key = name+", Wi-Fi", key+"|wifi"
		}
		op := ops[key]
		if op == nil {
			op = &OperatorSummary{Operator: name, Verdicts: map[string]int{}}
			ops[key], stats[key] = op, map[string]*TargetStat{}
		}

		// Прогон через VPN состоит из одной пробы туннеля. В прямом прогоне та же
		// проба отвечает на вопрос «включён ли VPN», и её отказ — не отказ туннеля.
		viaVPN := true
		for _, r := range run {
			if r.Kind != KindTunnel {
				viaVPN = false
			}
		}
		verdict := RunVerdict(run)
		op.Verdicts[verdict]++
		if viaVPN {
			op.VPNRuns++
			op.VPNLastAt, op.VPNLastVerdict = run[0].TakenAt, verdict
		} else {
			op.Runs++
			op.LastAt, op.LastVerdict = run[0].TakenAt, verdict
		}

		for _, r := range run {
			tid := r.TargetID
			if r.Kind == KindTunnel {
				if !viaVPN {
					continue
				}
				profile := r.Profile
				if profile == "" {
					profile = "профиль не указан"
				}
				tid = "tunnel: " + profile
			}
			st := stats[key][tid]
			if st == nil {
				st = &TargetStat{ID: tid}
				stats[key][tid] = st
			}
			if r.OK {
				st.OK++
			} else {
				st.Fail++
			}
			st.Mode, st.LastOK, st.LastAt, st.LastBytes = r.Mode, r.OK, r.TakenAt, r.Bytes
		}
	}

	out := make([]OperatorSummary, 0, len(ops))
	for key, op := range ops {
		for _, st := range stats[key] {
			op.Targets = append(op.Targets, *st)
		}
		sort.Slice(op.Targets, func(i, j int) bool { return op.Targets[i].ID < op.Targets[j].ID })
		out = append(out, *op)
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := out[i].freshest(), out[j].freshest(); !a.Equal(b) {
			return a.After(b)
		}
		return out[i].Operator < out[j].Operator
	})
	return out
}

// FormatSummary готовит сводку для бота: одно сообщение на оператора, обычный
// текст без разметки — названия целей содержат символы, которые ломают Markdown.
func FormatSummary(s []OperatorSummary, loc *time.Location) []string {
	if len(s) == 0 {
		return []string{"Замеров нет."}
	}
	const stamp = "02.01 15:04"
	var out []string
	for n, op := range s {
		if n == MaxSummaryOperators {
			out = append(out, fmt.Sprintf("И ещё операторов: %d. Полный список — GET /api/probes.", len(s)-n))
			break
		}
		verdicts := make([]string, 0, len(op.Verdicts))
		for v, count := range op.Verdicts {
			verdicts = append(verdicts, fmt.Sprintf("%s — %d", v, count))
		}
		sort.Strings(verdicts)

		var b strings.Builder
		b.WriteString(op.Operator + "\n")
		if op.Runs > 0 {
			fmt.Fprintf(&b, "Сеть: прогонов %d, последний %s — %s\n", op.Runs, op.LastAt.In(loc).Format(stamp), op.LastVerdict)
		}
		if op.VPNRuns > 0 {
			fmt.Fprintf(&b, "VPN: прогонов %d, последний %s — %s\n", op.VPNRuns, op.VPNLastAt.In(loc).Format(stamp), op.VPNLastVerdict)
		}
		fmt.Fprintf(&b, "Выводы: %s\n", strings.Join(verdicts, "; "))

		used := len([]rune(b.String()))
		for i, t := range op.Targets {
			at := t.LastAt.In(loc).Format(stamp)
			var line string
			if t.Mode == ModeKnock {
				// Стук — не выкачка: под белым списком он проходит почти всегда,
				// поэтому знак «работает» ему не положен.
				line = fmt.Sprintf("\n▫️ порт ответил %d/%d %s — без данных, %s", t.OK, t.OK+t.Fail, t.ID, at)
			} else {
				mark, size := "❌", ""
				if t.LastOK {
					mark = "✅"
				}
				if t.LastBytes > 0 {
					size = fmt.Sprintf("%d КБ, ", t.LastBytes/1024)
				}
				line = fmt.Sprintf("\n%s %d/%d %s — %s%s", mark, t.OK, t.OK+t.Fail, t.ID, size, at)
			}
			if lineLen := len([]rune(line)); used+lineLen > telegramLimit-40 {
				fmt.Fprintf(&b, "\n… и ещё целей: %d", len(op.Targets)-i)
				break
			} else {
				used += lineLen
			}
			b.WriteString(line)
		}
		out = append(out, b.String())
	}
	return out
}
