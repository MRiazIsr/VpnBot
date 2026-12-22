# Страница-зонд (этап 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Любой пользователь открывает личную ссылку, нажимает одну кнопку, и владелец видит по операторам, через какие входы проходят данные.

**Architecture:** Чистая логика в новом пакете `service/probe` (ключ, цели, проверка отчёта, вывод, сводка). Тонкие обработчики в `api/handlers/probe.go`, публичные маршруты `/check/...`. Страница и service worker вшиты в бинарь через `go:embed`; страница только меряет и шлёт сырые числа.

**Tech Stack:** Go 1.21, gin 1.9.1, GORM + SQLite, telebot.v3, обычный JavaScript без сборки.

**Spec:** `docs/superpowers/specs/2026-12-22-mobile-probe-page-design.md`

## Global Constraints

- Канал живой, только если выкачано не меньше 200 КБ: `probe.MinBytes = 200_000`. Файл выкачки — 256 КБ: `probe.BlobBytes = 262_144`.
- Адрес клиента не хранится и не пишется в лог.
- Без `PROBE_HOST` или при `JWT_SECRET` короче 32 байт всё выключено: маршруты отвечают 404, бот отвечает «не включена».
- Неверный ключ, чужой или неактивный пользователь — `404 Not found`, как у `/sub`.
- Комментарии и тексты для людей — по-русски; идентификаторы и ответы API — по-английски.
- Новых зависимостей нет.
- Тесты не ходят в сеть и не трогают sing-box, telemt, systemd.
- Push в `main` не делать: он запускает боевую выкладку.

## Review Focus

1. Часы телефона врут (год 2020 или 2030) — отчёт принимается, время замера заменяется временем приёма. → задача 3.
2. Отчёт пришёл второй раз после обрыва связи — дублей нет, ответ 200. → задача 3.
3. Телефон прислал `ok=true` при 10 КБ — сервер считает итог сам по байтам. → задача 3.
4. Файл своих целей отсутствует или испорчен — встроенные цели отдаются, 500 нет. → задача 2.
5. Оператор или ошибка — длинная строка с переводами строк — обрезается, сводка в боте не ломается. → задача 3.

---

### Task 1: Ключ ссылки

**Files:** Create `service/probe/key.go`, `service/probe/key_test.go`.

**Interfaces — Produces:**
- `func Key(secret []byte, userID uint) string` — `"<id>-<16 hex>"`, hex = первые 8 байт HMAC-SHA256(secret, `"probe:"+id`).
- `func ParseKey(secret []byte, key string) (uint, bool)` — сравнение за постоянное время; `false`, если секрет короче 32 байт.
- `func EnvSecret() []byte` — `JWT_SECRET` из окружения.

- [ ] Тест `TestKey_RoundTrip`: `ParseKey(s, Key(s, 12))` → `12, true`; ключ совпадает с `^12-[0-9a-f]{16}$`.
- [ ] Тест `TestParseKey_Rejects`: чужой секрет, изменённый id (`13-<mac от 12>`), `""`, `"12"`, `"x-00"`, `"0-<mac>"`, секрет из 8 байт — всё `false`.
- [ ] `go test ./service/probe/ -run Key` — падает, затем код, затем проходит. Коммит.

### Task 2: Цели

**Files:** Create `service/probe/targets.go`, `service/probe/targets_test.go`.

**Interfaces — Produces:**
```go
const (ModeBytes="bytes"; ModeReach="reach"; ModeKnock="knock"; ModeImg="img")
const (KindRU="control_ru"; KindWorld="control_world"; KindEntry="entry"; KindPort="port"; KindTunnel="tunnel"; KindExtra="extra")
type Target struct { ID, URL, Mode, Kind string; Label string `json:",omitempty"` } // json: id,url,mode,kind,label
type Config struct { Host string; EntryHosts []string; TunnelURL, ExtraPath string }
func ConfigFromEnv() Config            // PROBE_HOST, PROBE_ENTRY_HOSTS (через запятую; пусто = [Host]), PROBE_TUNNEL_URL, PROBE_TARGETS_PATH
func (c Config) Enabled() bool         // Host != ""
func LoadExtra(path string) []Target   // пусто, нет файла, плохой JSON → nil и строка в лог
func BuildTargets(cfg Config, inbounds []database.InboundConfig, extra []Target) []Target
func Profiles(inbounds []database.InboundConfig) []string // видимые включённые: DisplayName, иначе Tag
```
Правила `BuildTargets` (порядок выдачи такой же):
1. Туннель, если задан `TunnelURL`: `{ID:"tunnel", URL: TunnelURL+"/check/blob.bin", bytes, tunnel}`.
2. Контрольные: `ru:ya.ru` `https://ya.ru/`, `ru:vk.com` `https://vk.com/` (reach, control_ru); `world:wikipedia.org` `https://www.wikipedia.org/`, `world:github.com` `https://github.com/` (reach, control_world).
3. На каждый хост входа `h`: `entry:h:443` → `https://h/check/blob.bin` (bytes, entry).
4. Включённые профили `vless` и `shadowtls`, по порту, один раз на порт. Свой домен = `Host` без `www.`. SNI равен ему или кончается на `.<домен>` → на каждый хост `port:h:<порт>` → `https://h:<порт>/check/blob.bin` (bytes, port, Label=Tag). Иначе один `port:<первый хост>:<порт>` → `https://<первый хост>:<порт>/` (knock, port, Label=Tag).
5. Свои цели из файла: только `https://`, режим из четырёх, id до 64 знаков, не больше 32 штук; kind — `control_ru`/`control_world`, иначе `extra`. Негодные пропускаются.

- [ ] Тест `TestBuildTargets`: хосты `www.site.test, m2.site.test`; профили: 2063 SNI `site.test` vless; 2056 SNI `yastatic.net` vless; 2058 выключен; 53 xdns; 2059 hysteria2; 2071 mask; второй профиль на 2063. Ждём: `entry:www.site.test:443`, `entry:m2.site.test:443`, `port:www.site.test:2063` и `port:m2.site.test:2063` (bytes), ровно один `port:www.site.test:2056` (knock, URL `https://www.site.test:2056/`), нет 2058/53/2059/2071, нет дублей id, первый элемент `tunnel` при заданном `TunnelURL` и его нет при пустом.
- [ ] Тест `TestLoadExtra_BrokenFileGivesNil`: нет файла; файл `{oops`; файл с `http://`, пустым id, режимом `ftp` и одной годной записью → одна запись, kind `extra`.
- [ ] Тест `TestConfigFromEnv`: `PROBE_HOST=" WWW.Site.Test/ "` → `www.site.test`; пустой `PROBE_ENTRY_HOSTS` → `[Host]`; `PROBE_TUNNEL_URL="https://api.test:8443/"` → без косой черты в конце.
- [ ] Красный → код → зелёный. Коммит.

### Task 3: Таблица, приём отчёта, вывод по прогону

**Files:** Modify `database/database.go` (модель + `AutoMigrate`), `bot/fakeapi_test.go` (`newTestDB`: добавить модель). Create `service/probe/report.go`, `service/probe/verdict.go`, `service/probe/report_test.go`, `service/probe/verdict_test.go`.

**Interfaces — Produces:**
```go
// database
type ProbeResult struct {
    ID uint `gorm:"primaryKey"`
    RunID string `gorm:"uniqueIndex:idx_probe_run_target;not null"`; TargetID string `gorm:"uniqueIndex:idx_probe_run_target;not null"`
    UserID uint `gorm:"index"`; TakenAt time.Time `gorm:"index"`; ReceivedAt time.Time
    Operator, NetType, Profile, Mode, Kind string; OK bool; Bytes, Ms int64; Err string
}
// probe
const (MinBytes = 200_000; BlobBytes = 262_144; MaxResults = 64; MaxRunsPerHour = 30)
type ReportResult struct { ID, Mode, Kind string; OK bool; Bytes, Ms int64; Err string } // json: id,mode,kind,ok,bytes,ms,err
type Report struct { RunID string; TakenAt int64; Operator, NetType, Profile string; Results []ReportResult } // json: run_id,taken_at,operator,net_type,profile,results
var ErrInvalid, ErrRateLimited error
func (r *Report) Normalize(now time.Time) error // ErrInvalid; иначе чистит поля на месте
func Save(db *gorm.DB, userID uint, r Report, now time.Time) (int, error)
func RunVerdict(rows []database.ProbeResult) string
const (VerdictTunnel="туннель работает"; VerdictOpen="открыто"; VerdictWhitePass="белый список, наш адрес проходит"; VerdictWhitelist="белый список"; VerdictFreeze="заморозка"; VerdictBlocked="адрес закрыт"; VerdictOffline="нет сети")
```
`Normalize`: `run_id` — `^[A-Za-z0-9_-]{8,40}$`, результатов 1..64, режим из четырёх, id непустой до 96 знаков — иначе `ErrInvalid`. Время вне `[now−30 дней, now+1 день]` заменяется на `now`. Строки: управляющие символы → пробел, обрезка по рунам: оператор 32, сеть 16, профиль 64, ошибка 80. Для `bytes` поле `OK = Bytes >= MinBytes`; отрицательные числа → 0.
`Save`: если у пользователя за час уже 30 разных прогонов и этот новый — `ErrRateLimited`. Вставка с `OnConflict{DoNothing}`; возвращает число вставленных строк.
`RunVerdict` (own = цель kind entry/port в режиме bytes с OK): туннель OK → Tunnel; нет ни одного OK в контрольных и own → Offline; own и ru и не world → WhitePass; own → Open; ru и не world → Whitelist; есть entry/port bytes с `0 < Bytes < MinBytes` → Freeze; иначе Blocked.

- [ ] Тесты `Normalize`: `TestNormalize_ClockSkewUsesNow` (2020 и 2030 → now); `TestNormalize_RecomputesOK` (ok=true, 10 000 байт → false; 250 000 → true); `TestNormalize_TrimsStrings` (оператор 200 знаков с `\n` → 32 руны без `\n`); `TestNormalize_Rejects` (run_id `"a b"`, 0 результатов, 65 результатов, режим `"x"`).
- [ ] Тесты `Save` на in-memory SQLite: `TestSave_ResendDoesNotDuplicate` (второй вызов → 0 вставлено, строк столько же); `TestSave_RateLimit` (31-й прогон за час → `ErrRateLimited`, повтор 30-го → nil).
- [ ] Тест `TestRunVerdict` — таблица на все семь выводов.
- [ ] Красный → код → зелёный. `go test ./bot/` проходит. Коммит.

### Task 4: Сводка

**Files:** Create `service/probe/summary.go`, `service/probe/summary_test.go`.

**Interfaces — Produces:**
```go
type TargetStat struct { ID string; OK, Fail int; LastOK bool; LastAt time.Time; LastBytes int64 } // json snake_case
type OperatorSummary struct { Operator string; Runs int; LastAt time.Time; LastVerdict string; Verdicts map[string]int; Targets []TargetStat }
func Summarize(rows []database.ProbeResult) []OperatorSummary // по убыванию LastAt; цели по ID
func Load(db *gorm.DB, since time.Time) []database.ProbeResult
func FormatSummary(s []OperatorSummary, loc *time.Location) []string // одно сообщение на оператора, каждое ≤ 4000 знаков; пусто → ["Замеров нет."]
```
Пустой оператор → `"не указан"`. Цель туннеля с профилем получает ID `"tunnel: <профиль>"`. Строка цели: `✅ 2/3 port:www.site.test:2063 — последний ❌ 16 КБ, 22.12 18:40`.

- [ ] Тест `TestSummarize`: два оператора, три прогона; проверить Runs, LastVerdict, счётчики OK/Fail и что туннель с профилем `DE-WL` стал `tunnel: DE-WL`.
- [ ] Тест `TestFormatSummary`: пусто → `["Замеров нет."]`; 300 целей у одного оператора → сообщение не длиннее 4000 знаков.
- [ ] Красный → код → зелёный. Коммит.

### Task 5: Обработчики и маршруты

**Files:** Create `api/handlers/probe.go`, `api/handlers/probe_test.go`, `service/probe/page.go`, `service/probe/page/index.html`, `service/probe/page/sw.js` (в этой задаче — заглушки с заголовком страницы). Modify `api/router/router.go`.

**Interfaces — Consumes:** всё из задач 1–4. **Produces:** `probe.Page`, `probe.SW []byte` (`go:embed`), `probe.Blob() []byte` (262 144 несжимаемых байта, один раз на процесс); `handlers.RegisterProbe(r *gin.Engine)`; `handlers.GetProbes() gin.HandlerFunc`.

Маршруты: `GET /check/blob.bin` (без ключа, `Cache-Control: no-store`); `GET /check/:key/` страница; `GET /check/:key/sw.js`; `GET /check/:key/targets` → `{"targets":[…],"profiles":[…],"min_bytes":200000,"pause_ms":2000}`; `POST /check/:key/report` (тело до 16 КБ) → `{"saved":n}`, 400 при `ErrInvalid`, 429 при `ErrRateLimited`; `GET /api/probes?days=7` под JWT (1..90, иначе 7).

- [ ] Тест `TestProbe_DisabledWithoutHost`: `PROBE_HOST=""` → страница, targets, report, blob — 404.
- [ ] Тест `TestProbe_KeyAndUser`: верный ключ активного → 200 и `text/html`; чужой mac, пользователь `banned`, несуществующий id → 404.
- [ ] Тест `TestProbe_ReportStoresAndIsIdempotent`: POST отчёта → 200 `saved:2`; повтор → 200 `saved:0`; в базе 2 строки с `user_id` из ключа; тело 20 КБ → 400.
- [ ] Тест `TestProbe_Blob`: 200, длина 262 144, `Access-Control-Allow-Origin: *` (ставит общий CORS).
- [ ] Тест `TestProbe_Targets`: JSON содержит `entry:<host>:443` и `min_bytes: 200000`.
- [ ] Красный → код → зелёный. `go vet ./...`. Коммит.

### Task 6: Страница и service worker

**Files:** Modify `service/probe/page/index.html`, `service/probe/page/sw.js`. Create `service/probe/page_test.go`.

Поведение — по разделам «Что видит человек» и «Что и как меряется» описания. Числа: пауза между целями 2 с; выкачка — обрыв при 10 с без новых байт и при 30 с всего; `reach` и `knock` — тайм-аут 8 с (`knock`: любой исход до тайм-аута = порт ответил); очередь в `localStorage`, отправка при открытии, по событию `online` и раз в 60 с; ответ 400 — отчёт выбросить, иное — оставить. Service worker: сеть с тайм-аутом 4 с, затем кэш; только для самой страницы.

- [ ] Тест `TestPage_Embedded`: `probe.Page` содержит `Проверка связи`, `serviceWorker`, все четыре имени режимов; `probe.SW` содержит `caches`.
- [ ] Ручная проверка в браузере на локальном стенде (`go test`-сервер из задачи 5 или временный `main` в scratchpad): прогон доходит до конца, отчёт появляется в базе, повторная загрузка без сети открывает страницу.
- [ ] Коммит.

### Task 7: Команды бота

**Files:** Create `bot/probe.go`, `bot/probe_test.go`. Modify `bot/bot.go` (вызов `registerProbeHandlers(b)` из `registerHandlers`).

- [ ] Тест `TestCheck_SendsPersonalLink`: `PROBE_HOST=www.site.test`, активный пользователь → одно сообщение с `https://www.site.test/check/<probe.Key>/`.
- [ ] Тест `TestCheck_DisabledOrStranger`: без `PROBE_HOST` → «пока не включена»; незнакомый отправитель → без ссылки.
- [ ] Тест `TestProbes_AdminOnly`: не админ → ни одного сообщения; админ без замеров → `Замеров нет.`.
- [ ] Красный → код → зелёный. `go test -race ./bot/`. Коммит.

### Task 8: Выкладка и документы

**Files:** Create `deploy/ruvds/probe/check.conf` (два location), `docs/probe-runbook.md`. Modify `.github/workflows/deploy.yml`, `.env.example` (четыре переменные), `CLAUDE.md` (API и окружение), описание (маршрут выкачки без ключа, режим `knock`).

`docs/probe-runbook.md`: шаги на RuVDS (каждый после «да» владельца), проверка, откат, текст инструкции для тестера, формат файла своих целей для VPN-5.

- [ ] `go build ./... && go vet ./... && go test ./...` — всё проходит. Коммит.
