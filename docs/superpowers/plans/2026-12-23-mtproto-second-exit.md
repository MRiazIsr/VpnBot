# MTProto через relay и второй выход — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Код и скрипты, после которых MTProto можно перевести с двух рукописных туннелей на relay (класс `mtproto`) и на оба выхода.

**Architecture:** Relay учится слать порт на свой адрес цели (`127.0.0.1` выхода), монитор — проверять цели своего класса. vpnbot собирает конфиги telemt для удалённого выхода (только loopback, без API) и доставляет их по SSH тем же `exitSyncer`, что конфиг sing-box. Скрипты выхода и плеч получают необязательные параметры MTProto.

**Tech Stack:** Go (`service`, `service/backhaul`), bash + systemd + sing-box на серверах, telemt 3.4.x.

**Spec:** `docs/superpowers/specs/2026-12-23-mtproto-second-exit-design.md`

## Global Constraints

- Этот план — только репозиторий. На серверы исполнитель не ходит и ничего там не меняет. Шаги на серверах описаны в задаче 7 как инструкция; их делает сессия VPN-3, каждый с «да» владельца.
- Push в `main` запрещён без «да» владельца: он запускает боевой деплой.
- Репозиторий публичный: адресов серверов, ключей, UUID и секретов в нём нет. В примерах — `<адрес выхода>`.
- Без новых параметров поведение не меняется: `backhaul.json` без `target_host` и `backend_targets` даёт прежний конфиг relay; скрипты без `TELEMT_PORTS` и `*_SOCKS_PORT_MTPROTO` делают то же, что раньше.
- Новая логика пишется через тест: сначала падающий тест, потом код.
- Проверка перед каждым коммитом: `go vet ./... && go test -race ./...`; для скриптов `bash -n <файл> && shellcheck -S warning <файл>`.
- Комментарии в коде на русском, одна строка «почему». Сообщения коммитов — как в `git log` (`feat(scope): …` по-русски), в конце строка `Co-Authored-By: Claude Mythos 5.2 <noreply@anthropic.com>`.
- Тесты `bot/` не должны доходить до функций `service`, которые говорят с telemt, sing-box или systemd.

## Review Focus

Случаи, которые описание подразумевает и которые чаще всего ударят по людям. Каждому соответствует тест в своей задаче.

1. Выход недоступен в момент доставки: старт vpnbot и добавление пользователя не падают, выход помечается отставшим, остальные выходы конфиг получают. Задача 4, `TestDeployExitsTelemt_FailedExitIsStaleOthersDelivered`.
2. Повторная доставка того же конфига (каждый перезапуск vpnbot): telemt на выходе не перезапускается. Задача 4, `TestTelemtDeliverScript_RestartsOnlyOnChange`.
3. `AltTLSDomain` пуст: второй telemt не собирается и не трогается. Задача 3, `TestBuildExitTelemtBundle_NoAltWithoutDomain`.
4. Сегодняшний `backhaul.json` (без новых полей): конфиг relay тот же, проба VPN та же. Задача 1, `TestBuildRelayConfigKeepsBackendHostByDefault`; задача 2, существующие тесты `probe_backend_test.go` остаются зелёными без правок.
5. telemt на выходе упал, sing-box жив: класс `mtproto` у этого плеча нездоров, класс `vless` здоров. Задача 2, `TestProbeUsesBackendTargetsOfItsClass`.

---

### Task 1: Relay — адрес цели у порта

**Files:**
- Modify: `service/backhaul/config.go` (`PortMap`, `Validate`)
- Modify: `service/backhaul/singbox.go` (`BuildRelayConfig`)
- Test: `service/backhaul/targethost_test.go` (новый)

**Interfaces:**
- Produces: поле `PortMap.TargetHost string` с тегом `json:"target_host,omitempty"`. Пусто — `override_address` равен `Config.BackendHost`, как сейчас.

- [ ] **Step 1: Падающие тесты**

```go
// Порт с target_host уходит на свой адрес, остальные — на backend_host.
func TestBuildRelayConfigUsesPortTargetHost(t *testing.T) {
	c := testConfig()
	c.Ports = append(c.Ports, PortMap{Tag: "in-mt-main", Class: ClassMTProto, ListenPort: 29443, TargetHost: "127.0.0.1", TargetPort: 9443})
	// у каждого включённого плеча testConfig() должен быть socks_port для mtproto; если нет — добавить в тесте
	inbounds := relayInbounds(t, c) // map[tag]map[string]any из RenderRelayConfig
	if got := inbounds["in-mt-main"]["override_address"]; got != "127.0.0.1" {
		t.Fatalf("override_address = %v, ожидался 127.0.0.1", got)
	}
	if got := inbounds["in-mt-main"]["override_port"]; got != float64(9443) {
		t.Fatalf("override_port = %v", got)
	}
}

// Без target_host ничего не меняется: сегодняшний backhaul.json даёт прежний relay.
func TestBuildRelayConfigKeepsBackendHostByDefault(t *testing.T) {
	c := testConfig()
	for tag, in := range relayInbounds(t, c) {
		if in["type"] == "direct" && in["override_address"] != c.BackendHost {
			t.Fatalf("%s: override_address = %v, ожидался %s", tag, in["override_address"], c.BackendHost)
		}
	}
}

func TestValidateRejectsBadTargetHost(t *testing.T) {
	for _, host := range []string{"telemt.local", "127.0.0.1:9443", "300.1.1.1"} {
		c := testConfig()
		c.Ports[0].TargetHost = host
		if err := c.Validate(); err == nil {
			t.Errorf("target_host %q принят", host)
		}
	}
}
```

Помощник `relayInbounds(t, c)` — в этом же файле: `RenderRelayConfig`, разбор JSON, карта по `tag`.

- [ ] **Step 2: Убедиться, что падают**

Run: `go test ./service/backhaul/ -run 'TargetHost|KeepsBackendHost' -v`
Expected: не компилируется (`unknown field TargetHost`).

- [ ] **Step 3: Код**

`PortMap.TargetHost`; в `BuildRelayConfig` `override_address` = `p.TargetHost`, если не пуст, иначе `c.BackendHost`; в `Validate` непустой `TargetHost` обязан разбираться `net.ParseIP`.

- [ ] **Step 4: Зелёные**

Run: `go test -race ./service/backhaul/`
Expected: PASS, включая старые тесты.

- [ ] **Step 5: Commit** — `feat(backhaul): адрес цели у порта relay`

---

### Task 2: Монитор — цели пробы по классам

**Files:**
- Modify: `service/backhaul/config.go` (`ProbeConfig`, `Validate`)
- Modify: `service/backhaul/probe.go` (`Probe`, `probeBackend`)
- Test: `service/backhaul/probe_backend_test.go` (дописать)

**Interfaces:**
- Produces: `ProbeConfig.BackendTargets map[ServiceClass][]string` с тегом `json:"backend_targets,omitempty"`, значения — `"IPv4:порт"`.
- Правило: для класса `cls` проба открывает TCP на `BackendTargets[cls]`, если список не пуст; иначе на `BackendPorts` по адресу пробника, как сейчас. Хватает одной открытой цели. Нет ни того, ни другого — фаза `backend` пропускается.
- `probeBackend(ctx context.Context, socksAddr string, targets []string) string` — пустая строка означает «открыта хотя бы одна».

- [ ] **Step 1: Падающие тесты**

```go
// telemt на выходе упал, sing-box жив: mtproto нездоров, vless здоров.
func TestProbeUsesBackendTargetsOfItsClass(t *testing.T) {
	closed, _ := net.Listen("tcp", "127.0.0.1:0")
	closedAddr := closed.Addr().String()
	closed.Close()
	open, _ := net.Listen("tcp", "127.0.0.1:0")
	defer open.Close()

	endpoint, socks := fakeProbeEndpoint(t), fakeSocks5(t)
	cfg := ProbeConfig{
		BaseURL: endpoint.URL, DownloadBytes: 64 << 10, UploadBytes: 64 << 10, TimeoutSec: 5, StallSec: 2,
		BackendPorts:   []int{portOf(t, open.Addr().String())},
		BackendTargets: map[ServiceClass][]string{ClassMTProto: {closedAddr}},
	}
	p := portOf(t, socks)
	tier := Tier{Name: "x2", SocksPort: map[ServiceClass]int{ClassVLESS: p, ClassMTProto: p}}

	if res := Probe(context.Background(), cfg, tier, ClassMTProto); res.OK || res.Phase != "backend" {
		t.Fatalf("mtproto: OK=%v phase=%q, ожидался провал в фазе backend", res.OK, res.Phase)
	}
	if res := Probe(context.Background(), cfg, tier, ClassVLESS); !res.OK {
		t.Fatalf("vless: %s: %s", res.Phase, res.Reason)
	}
}

// Один из двух telemt жив — плечо здорово (ограничение из описания).
func TestProbePassesWhenAnyBackendTargetIsOpen(t *testing.T) { /* цели: {closedAddr, open.Addr().String()} для ClassMTProto → res.OK */ }

func TestValidateRejectsBadBackendTarget(t *testing.T) {
	cases := []map[ServiceClass][]string{
		{ClassMTProto: {"telemt:9443"}},  // имя вместо адреса
		{ClassMTProto: {"127.0.0.1"}},    // нет порта
		{ClassMTProto: {"127.0.0.1:0"}},  // порт вне диапазона
		{"smtp": {"127.0.0.1:9443"}},     // неизвестный класс
	}
	for _, targets := range cases {
		c := testConfig()
		c.Probe.BackendTargets = targets
		if err := c.Validate(); err == nil {
			t.Errorf("backend_targets %v принят", targets)
		}
	}
}
```

- [ ] **Step 2: Убедиться, что падают**

Run: `go test ./service/backhaul/ -run 'BackendTarget' -v`
Expected: не компилируется (`unknown field BackendTargets`).

- [ ] **Step 3: Код**

Поле и проверка в `Validate` (класс из `AllClasses`, `net.SplitHostPort`, адрес через `net.ParseIP`, порт 1–65535). В `Probe` список целей выбирается по `cls`; `probeBackend` принимает готовые цели. Срок 3 с на цель остаётся.

- [ ] **Step 4: Зелёные**

Run: `go test -race ./service/backhaul/ && go build ./cmd/backhaul-monitor/`
Expected: PASS; три старых теста `TestProbe*Backend*` зелёные без правок их тел.

- [ ] **Step 5: Commit** — `feat(backhaul): проба проверяет цели своего класса`

---

### Task 3: vpnbot — конфиг telemt для удалённого выхода

**Files:**
- Modify: `service/telemt.go`
- Test: `service/telemt_test.go` (дописать)

**Interfaces:**
- Consumes: `mainVariant`, `altVariant`, `buildTelemtConfigTOMLFor` (есть).
- Produces:
  - `func exitVariant(v telemtVariant) telemtVariant` — тот же вариант с `ListenIP: "127.0.0.1"` и `APIEnabled: false`.
  - `type telemtBundle struct { Main []byte `json:"main"`; Alt []byte `json:"alt,omitempty"` }`
  - `func buildExitTelemtBundle(cfg database.TelemetConfig) ([]byte, error)` — JSON от `telemtBundle`. `Alt` собирается, только если `cfg.AltTLSDomain != ""`.

- [ ] **Step 1: Падающие тесты**

```go
// На чужой площадке telemt не должен слушать наружу и не должен поднимать API.
func TestExitVariantСлушаетТолькоLoopback(t *testing.T) {
	cfg := database.TelemetConfig{Port: 9443, TLSDomain: "lk.rt.ru", ClassicEnabled: true, SecureEnabled: true, AltTLSDomain: "cdn.moskva.live"}
	for _, v := range []telemtVariant{mainVariant(cfg), altVariant(cfg)} {
		e := exitVariant(v)
		if e.ListenIP != "127.0.0.1" || e.APIEnabled {
			t.Errorf("порт %d: ListenIP=%s APIEnabled=%v", v.Port, e.ListenIP, e.APIEnabled)
		}
		if e.Port != v.Port || e.TLSDomain != v.TLSDomain || e.ClassicOK != v.ClassicOK || e.SecureOK != v.SecureOK {
			t.Errorf("порт %d: изменилось лишнее: %+v", v.Port, e)
		}
	}
}

func TestBuildExitTelemtBundle(t *testing.T) {
	// база как в service/injection_test.go: TelemetConfig{AltTLSDomain: "cdn.moskva.live"}, активный alice с секретом
	// raw, err := buildExitTelemtBundle(cfg); json.Unmarshal → b
	// string(b.Main) содержит: `ip = "127.0.0.1"`, `tls_domain = "lk.rt.ru"`, строку alice, блок `[server.api]` + `enabled = false`
	// string(b.Alt) содержит: `tls_domain = "cdn.moskva.live"`, `port = 19443`, строку alice
}

func TestBuildExitTelemtBundle_NoAltWithoutDomain(t *testing.T) {
	// cfg.AltTLSDomain = "" → b.Alt == nil, ошибки нет
}
```

- [ ] **Step 2: Убедиться, что падают**

Run: `go test ./service/ -run 'ExitVariant|ExitTelemtBundle' -v`
Expected: не компилируется (`undefined: exitVariant`).

- [ ] **Step 3: Код** — три объявления из Interfaces.

- [ ] **Step 4: Зелёные**

Run: `go test -race ./service/`
Expected: PASS.

- [ ] **Step 5: Commit** — `feat(telemt): конфиг telemt для удалённого выхода`

---

### Task 4: vpnbot — доставка telemt на выходы

**Files:**
- Create: `service/exittelemt.go`
- Test: `service/exittelemt_test.go`
- Modify: `service/telemt.go` (`SetupTelemet`, `GenerateAndReloadTelemet`), `service/exit.go` (`pollExits`)

**Interfaces:**
- Consumes: `buildExitTelemtBundle`, `telemtBundle` (задача 3); `RemoteExit`, `remoteExits`, `exitSyncer`, `sshDial`, `runSSH`, `secretFileCmd` (есть).
- Produces:
  - `func telemtDeliverScript(path, unit string, toml []byte) string` — скрипт для `sh`: `set -e`; записать `<path>.new` (`secretFileCmd`); `chgrp telemt` и `chmod 640` (telemt работает под своим пользователем); если `cmp -s <path>.new <path>` — удалить `.new`; иначе `mv -f` и `systemctl restart <unit>`.
  - `func pushExitTelemt(ex RemoteExit, bundle []byte) error` — `Main` в `TelemetConfigPath` с юнитом `telemt`; `Alt`, если не nil, в `TelemetAltConfigPath` с `TelemetAltService`.
  - `var telemtExitSync = &exitSyncer{push: pushExitTelemt}`
  - `func deployExitsTelemt(cfg database.TelemetConfig) error` — без выходов `nil`; ошибка одного выхода не мешает остальным (`errors.Join`).
- Вызовы:
  - `SetupTelemet` и `GenerateAndReloadTelemet`: после локальной части, только при `cfg.Enabled`; ошибка пишется в журнал и наружу не возвращается (недоступный выход не должен ронять старт vpnbot).
  - `pollExits`: `telemtExitSync.retryStale(exits, …)` с пересборкой набора из базы.

- [ ] **Step 1: Падающие тесты**

```go
// Настоящее поведение скрипта: sh в временном каталоге, systemctl и chgrp — заглушки в PATH.
func TestTelemtDeliverScript_RestartsOnlyOnChange(t *testing.T) {
	dir := t.TempDir()
	// stubs/systemctl: дописывает "$*" в dir/calls.log; stubs/chgrp: exit 0
	path := filepath.Join(dir, "etc", "telemt.toml")
	run := func(body string) { /* exec sh -c telemtDeliverScript(path, "telemt", []byte(body)) с PATH=stubs:… ; t.Fatal при ошибке */ }

	run("a = 1")           // первая доставка: файла не было
	run("a = 1")           // тот же конфиг
	run("a = 2")           // изменился

	// файл path содержит "a = 2"; path+".new" не существует
	// calls.log: ровно две строки "restart telemt"
}

func TestDeployExitsTelemt_NoExitsIsNoop(t *testing.T) {
	t.Setenv("EXIT2_IP", "")
	// push подменён на t.Fatal; deployExitsTelemt(cfg) == nil
}

func TestDeployExitsTelemt_FailedExitIsStaleOthersDelivered(t *testing.T) {
	// setExitEnv(t, "2", …), setExitEnv(t, "3", …), EXIT4_IP=""; база с TelemetConfig
	// telemtExitSync подменён: push возвращает ошибку для exit2, для exit3 запоминает набор
	// deployExitsTelemt(cfg): ошибка упоминает exit2; exit3 получил набор; isStale("exit2") && !isStale("exit3")
}
```

Глобальный `telemtExitSync` в тесте подменяется и возвращается через `t.Cleanup`.

- [ ] **Step 2: Убедиться, что падают**

Run: `go test ./service/ -run 'TelemtDeliver|DeployExitsTelemt' -v`
Expected: не компилируется (`undefined: telemtDeliverScript`).

- [ ] **Step 3: Код** — файл `service/exittelemt.go` и три вызова.

- [ ] **Step 4: Зелёные**

Run: `go vet ./... && go test -race ./...`
Expected: PASS во всех пакетах, включая `bot/`.

- [ ] **Step 5: Commit** — `feat(exit): vpnbot доставляет конфиги telemt на выходы`

---

### Task 5: Скрипт выхода — telemt и порты плеч

**Files:**
- Modify: `deploy/exit/install.sh`
- Modify: `deploy/exit/params.env.example`

**Interfaces:**
- Produces: необязательный параметр `TELEMT_PORTS` (пример: `"9443 19443"`). Пусто — скрипт делает ровно то же, что сейчас.

При непустом `TELEMT_PORTS`:

- Нет исполняемого `/bin/telemt` — отказ с подсказкой: скопировать бинарник с основного выхода и сверить `sha256sum`.
- Пользователь `telemt` (системный, `nologin`); каталоги `/etc/telemt`, `/etc/telemt-alt` (`root:telemt`, 750), `/opt/telemt`, `/opt/telemt-alt` (`telemt:telemt`).
- Юниты `telemt.service` и `telemt-alt.service`: `User=telemt`, `Group=telemt`, `WorkingDirectory=/opt/telemt` и `/opt/telemt-alt`, `ExecStart=/bin/telemt <конфиг>`, `Restart=on-failure`, `LimitNOFILE=65536`, `NoNewPrivileges=true`, `ConditionPathExists=<конфиг>`. Оба `enable`, не `start`: конфиг пришлёт vpnbot и сам запустит юнит.
- Правило плеча: `{ "ip_cidr": ["127.0.0.1/32"], "port": [XRAY_HOP_PORT, …TELEMT_PORTS] }`. Список портов собирается тем же приёмом, что `PORTSET` в шаге nft.
- `PermitOpen`: добавить `127.0.0.1:<порт>` для каждого порта.
- Проверка в конце: если конфиг telemt уже есть — порты слушают только `127.0.0.1`; если нет — строка «telemt ждёт конфиг от vpnbot».

- [ ] **Step 1:** правка `install.sh` и `params.env.example` (параметр с пустым значением и комментарием).
- [ ] **Step 2:** Run: `bash -n deploy/exit/install.sh && shellcheck -S warning deploy/exit/install.sh` — Expected: без вывода.
- [ ] **Step 3:** Run: `git diff deploy/exit/install.sh` — убедиться глазами, что при пустом `TELEMT_PORTS` шаблон правила плеча и строка `PermitOpen` дают прежний текст.
- [ ] **Step 4: Commit** — `feat(exit): установка выхода ставит telemt`

---

### Task 6: Скрипт плеч — адаптеры класса mtproto

**Files:**
- Modify: `deploy/ruvds/backhaul/add-exit-leg.sh`

**Interfaces:**
- Produces: необязательные параметры `REALITY_SOCKS_PORT_MTPROTO` и `SSH_SOCKS_PORT_MTPROTO` в `/etc/backhaul/exit-<имя>.env`. Задан один без другого — отказ. Не заданы — прежнее поведение.

При заданных параметрах:

- В конфиге адаптера второй вход: `{ "type": "socks", "tag": "sk-mtproto", "listen": "127.0.0.1", "listen_port": <порт> }`. Outbound один (так устроен адаптер основного плеча).
- `/etc/backhaul/fssh-<имя>-mtproto.env` с `SOCKS_PORT`, служба `backhaul-fssh-<имя>@mtproto`.
- Занятость обоих новых портов проверяет `port_free_or_ours`.
- Проверка пробника идёт и через два новых SOCKS.

Повторный запуск на работающем плече (сейчас скрипт перезапускает обе службы всегда):

- Reality-адаптер перезапускается, только если его конфиг изменился (`cmp -s`, как `LEG_CHANGED` в `deploy/exit/install.sh`).
- Если конфиг изменился, а в `/var/lib/vpnbot/backhaul-state.json` у какого-либо класса `active` начинается с `<имя>-`, скрипт отказывает: перезапуск оборвёт людей. Обход — `FORCE=1`.
- Службы `backhaul-fssh-<имя>@*` включаются через `enable --now`; уже работающая не перезапускается.

- [ ] **Step 1:** правка скрипта, шапка-комментарий и текст «Дальше» дополнены классом `mtproto`.
- [ ] **Step 2:** Run: `bash -n deploy/ruvds/backhaul/add-exit-leg.sh && shellcheck -S warning deploy/ruvds/backhaul/add-exit-leg.sh` — Expected: без вывода.
- [ ] **Step 3: Commit** — `feat(backhaul): адаптеры плеч второго выхода для MTProto`

---

### Task 7: Описание и порядок работ на серверах

**Files:**
- Modify: `docs/second-exit.md` (новый раздел «MTProto»)
- Modify: `CLAUDE.md` (раздел «Second exit»: абзац про MTProto, новые поля `backhaul.json`)

Раздел «MTProto» в `docs/second-exit.md` — инструкция для того, кто делает шаги 2–9 из описания. По каждому шагу: команды, что обрывается, проверка, откат. Обязательное содержание:

- Поля `backhaul.json`: два порта класса `mtproto` (`29443 → 127.0.0.1:9443`, `29445 → 127.0.0.1:19443`), `socks_port.mtproto` у плеч второго выхода, `probe.backend_targets.mtproto`.
- Монитор на RuVDS собирается статически (`CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath`) и заменяется до `relay-rerender.sh`: старый бинарник новых полей не знает.
- Шаг 2, второй выход: скопировать `/bin/telemt` с основного выхода и сверить `sha256sum`; задать `TELEMT_PORTS` в `/etc/backhaul-exit/params.env`; повторить `install.sh`; дождаться доставки конфигов от vpnbot (или перезапустить vpnbot — только с «да»); оба telemt слушают `127.0.0.1`.
- Шаг 5, RuVDS: дописать `REALITY_SOCKS_PORT_MTPROTO` и `SSH_SOCKS_PORT_MTPROTO` в `/etc/backhaul/exit-x2.env`, повторить `add-exit-leg.sh`; перезапустить `backhaul-fssh@mtproto` (старая сессия ssh держит старый `PermitOpen`).
- Шаг 4, основной выход, ручная правка: в `/etc/sing-box-bh/reality.json` и `/etc/sing-box-bhws/config.json` в правило `127.0.0.1/32` дописать порты telemt; в `PermitOpen` дописать `127.0.0.1:9443 127.0.0.1:19443`; `sing-box check`, `sshd -t`; перезапуск плеч. Предупреждение: `deploy/hetzner/backhaul/install.sh` при повторном запуске сотрёт ручные порты `PermitOpen`.
- Шаг 3: адрес второго выхода в `geo $from_hetzner` (`/etc/nginx/stream-sni.conf` на RuVDS), `nginx -t`, reload.
- Шаг 6, проверка до перевода: TLS с именем `lk.rt.ru` через SOCKS класса `mtproto` каждого плеча на `127.0.0.1:9443` отдаёт сертификат `*.rt.ru`; то же для второго telemt; сравнение времени 10 рукопожатий старым и новым путём, порог 50 мс.
- Шаг 7, жёсткий порядок: остановить `sing-box-tunnel9443` и `sing-box-tunnel-alt`, затем перезапустить relay и монитор. Откат: прежний конфиг relay, перезапуск, запуск двух туннелей.
- Шаг 8: `backhaul-monitor -config /etc/vpnbot/backhaul.json -force mtproto=x2-reality`, возврат `-force mtproto=primary` и `-force mtproto=`.
- Шаг 9: через неделю удалить два туннеля на RuVDS и `sing-box-tun-htz` на основном выходе.
- Ограничения из описания.

- [ ] **Step 1:** написать раздел и абзац в `CLAUDE.md`.
- [ ] **Step 2:** Run: `grep -nE '[0-9]{1,3}(\.[0-9]{1,3}){3}' docs/second-exit.md | grep -vE '127\.0\.0\.1|10\.9\.0\.1'` — Expected: новых строк с адресами серверов нет.
- [ ] **Step 3:** Run: `go vet ./... && go test -race ./...` — Expected: PASS.
- [ ] **Step 4: Commit** — `docs(exit): MTProto через relay и второй выход`
