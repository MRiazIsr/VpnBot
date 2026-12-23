# Второй выход

Сейчас все плечи с RuVDS ведут на один адрес одного сервера. Бан этого адреса
отключает всех, и монитору переключаться некуда. Второй выход — ещё один сервер,
который выпускает трафик людей в интернет. Монитор уходит на него сам.

## Устройство

```
                         ┌─ плечо primary (Reality) ──┐
люди → RuVDS → relay ────┼─ плечо emergency (SSH) ────┴→ выход 1: sing-box (vpnbot работает здесь)
        sel-vless        ├─ плечо x2-reality ─────────┐
                         └─ плечо x2-ssh ─────────────┴→ выход 2: sing-box (конфиг от vpnbot по SSH)
```

- **Выход — свойство плеча.** У каждого выхода свои плечи. Все плечи стоят в
  одном selector'е `sel-vless`. Монитор выбирает самое приоритетное живое плечо,
  как и раньше. Новой логики выбора нет.
- **Выходы одинаковы.** vpnbot собирает один конфиг sing-box: те же входы,
  ключи Reality, пользователи и правила. Локальному выходу он пишет файл,
  удалённому кладёт копию по SSH (`service/exit.go`). Профиль, который работает
  через один выход, работает через любой.
- **Внутренний адрес один.** На каждом выходе есть адрес `10.9.0.1` и вход
  `127.0.0.1:2070`. Relay шлёт людей на `10.9.0.1:<порт>`, Xray — на
  `127.0.0.1:2070`. Кто ответит, решает плечо. Поэтому конфиг relay, конфиг Xray
  и профили людей при добавлении выхода не меняются.
- **Порядок плеч.** Сначала оба плеча первого выхода, потом плечи второго. Пока
  жив хоть один путь до первого выхода, страна выхода у людей не меняется.

## Что видят люди при бане адреса выхода

1. Оба плеча первого выхода перестают проходить проверку. Через три проверки
   (около минуты) монитор переводит `sel-vless` на плечо второго выхода.
2. Новые соединения идут через второй выход. Приложения переподключаются сами.
3. Меняется адрес и, возможно, страна выхода. Часть сайтов попросит войти заново.
4. Когда первый выход снова доступен и здоров 5 минут, монитор возвращает людей.

MTProto защищён так же, когда выполнен перевод из раздела «MTProto через relay».
До перевода telemt работает только на первом выходе, через два отдельных туннеля.

## Что проверяет монитор

Через SOCKS каждого плеча он качает 128 КБ в обе стороны до пробника на
`10.9.0.1:18080`. Если задан `probe.backend_ports`, он ещё открывает TCP на эти
порты sing-box выхода. Проверка проходит, если открыт хотя бы один: пробник
отвечает и при упавшем sing-box, а выключенный в базе вход закрывает только
свой порт. В списке держите порты включённых входов.

## Переменные vpnbot

| Переменная | Значение |
|---|---|
| `EXIT2_IP` | Адрес выхода. Пусто — второго выхода нет, vpnbot работает как раньше |
| `EXIT2_HOST_KEY` | Ключ хоста, строка `ssh-ed25519 AAAA…`. Без него vpnbot на выход не ходит |
| `EXIT2_SSH_USER`, `EXIT2_SSH_PORT`, `EXIT2_SSH_KEY_PATH` | По умолчанию `root`, `22`, `~/.ssh/id_rsa` |

Третий выход — такой же блок `EXIT3_*`. Блоки читаются по порядку до первого
пустого `EXIT<n>_IP`. Трафик выхода пишется в учёт под именем `exit2`, `exit3`.

Конфиг уходит на выход при каждой пересборке. Если выход был недоступен, vpnbot
повторяет доставку раз в минуту только ему. Исправные выходы он при этом не
трогает: доставка перечитывает sing-box и рвёт соединения.

## Установка

Шаги 1–4 людей не задевают. Шаг 5 рвёт соединения на секунду и делается по
слову владельца.

**1. Выход.** От root на новом сервере:

```bash
scp root@<выход 1>:/usr/bin/sing-box             /usr/local/bin/sing-box
scp root@<выход 1>:/usr/local/bin/backhaul-probe /usr/local/bin/backhaul-probe
install -d -m 700 /etc/backhaul-exit
cp deploy/exit/params.env.example /etc/backhaul-exit/params.env   # заполнить
deploy/exit/install.sh /etc/backhaul-exit/params.env
```

Скрипт печатает ключ хоста и кладёт параметры плеча в
`/etc/backhaul-exit/leg-client.env`. Сборка sing-box на первом выходе без метки
версии, поэтому бинарник копируется, а не скачивается.

**2. vpnbot.** Задать секреты GitHub `EXIT2_IP` и `EXIT2_HOST_KEY`, выложить
`main`. После старта vpnbot кладёт конфиг на выход. Проверка на выходе:

```bash
ss -tln | grep -c ':20[56][0-9] '      # порты входов слушают
journalctl -u sing-box -n 20
```

**3. Монитор на RuVDS.** Новый `backhaul.json` старый монитор не прочитает
(неизвестные поля), поэтому сначала бинарник. Сборка только статическая: деплой
на первом выходе собирает бинарник под свою glibc, на RuVDS (Ubuntu 20.04) он не
запустится.

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o backhaul-monitor ./cmd/backhaul-monitor
scp backhaul-monitor root@<RuVDS>:/usr/local/bin/backhaul-monitor.new
# на RuVDS:
/usr/local/bin/backhaul-monitor.new -config /etc/vpnbot/backhaul.json -check
mv /usr/local/bin/backhaul-monitor.new /usr/local/bin/backhaul-monitor
systemctl restart backhaul-monitor      # соединения не рвёт
```

**4. Плечи на RuVDS.** Скопировать `add-exit-leg.sh`, `relay-rerender.sh`,
`adopt-live-relay.py` из `deploy/ruvds/backhaul/`. Собрать файл
`/etc/backhaul/exit-x2.env` (права 600):

```bash
EXIT_NAME=x2
EXIT_IP=<адрес выхода>
EXIT_HOST_KEY="ssh-ed25519 AAAA…"
REALITY_SOCKS_PORT=11084
SSH_SOCKS_PORT=11085
# и пять строк LEG_* из leg-client.env выхода
```

```bash
./add-exit-leg.sh /etc/backhaul/exit-x2.env
```

Скрипт поднимает два адаптера и проверяет каждый до пробника выхода. Relay и
работающие плечи он не трогает.

**5. Плечи в relay.** Конфиг relay правили руками, сначала вернуть
`backhaul.json` роль источника правды:

```bash
./adopt-live-relay.py                      # пишет /etc/vpnbot/backhaul.json.new
```

В `.new` дописать два плеча в массив `tiers`:

```json
{"name": "x2-reality", "rank": 5, "socks_port": {"vless": 11084}, "extra": {"exit": "exit2"}},
{"name": "x2-ssh",     "rank": 6, "socks_port": {"vless": 11085}, "extra": {"exit": "exit2"}}
```

В объект `probe` добавить поле, затем заменить файл:

```json
"backend_ports": [2061, 2062, 2056]
```

```bash
mv /etc/vpnbot/backhaul.json.new /etc/vpnbot/backhaul.json
./relay-rerender.sh
```

`relay-rerender.sh` собирает конфиг, прогоняет `sing-box check` и сверяет его с
работающим. Если из работающего что-то пропало, файл не заменяется. Службы он
не перезапускает. Применить:

```bash
systemctl restart sing-box-relay      # обрыв на секунду
systemctl restart backhaul-monitor    # возвращает selector на сохранённое плечо
```

Монитор перезапускать обязательно: после рестарта relay selector встаёт на
`default`, а возвращает его только старт монитора.

## Учебное переключение

```bash
backhaul-monitor -config /etc/vpnbot/backhaul.json -status
backhaul-monitor -config /etc/vpnbot/backhaul.json -force vless=x2-reality   # все новые соединения — через выход 2
backhaul-monitor -config /etc/vpnbot/backhaul.json -force vless=             # вернуть автоматику
```

Проверить с телефона: сайт «мой IP» показывает адрес второго выхода, профили на
Xray работают, в `/traffic` появился сервер `exit2`.

## Откат

- Убрать выход из выбора: удалить два плеча из `backhaul.json`,
  `./relay-rerender.sh --allow-remove`, перезапустить relay и монитор.
- Отключить доставку конфига: очистить `EXIT2_IP` и перезапустить vpnbot.
- Плечи на RuVDS: `systemctl disable --now sing-box-bh-x2 backhaul-fssh-x2@vless`.

## MTProto через relay

Устройство и причины: `docs/superpowers/specs/2026-12-23-mtproto-second-exit-design.md`.

Коротко. Порты 29443 и 29445 на RuVDS принимает relay (класс `mtproto`). Свой
selector `sel-mtproto` ведёт по тем же плечам на `127.0.0.1:9443` (telemt) и
`127.0.0.1:19443` (telemt-alt) выбранного выхода. nginx, nft и ссылки людей не
меняются. vpnbot кладёт конфиги обоих telemt на каждый удалённый выход
(`service/exittelemt.go`): только loopback, без API, перезапуск только при
изменившемся конфиге, повтор отставшему выходу раз в минуту.

### Поля `backhaul.json`

```json
"ports": [
  { "tag": "in-mt-main", "class": "mtproto", "listen_port": 29443, "target_host": "127.0.0.1", "target_port": 9443 },
  { "tag": "in-mt-alt",  "class": "mtproto", "listen_port": 29445, "target_host": "127.0.0.1", "target_port": 19443 }
],
"tiers": [
  { "name": "x2-reality", "rank": 5, "socks_port": { "vless": 11084, "mtproto": 11094 } },
  { "name": "x2-ssh",     "rank": 6, "socks_port": { "vless": 11085, "mtproto": 11095 } }
],
"probe": { "backend_targets": { "mtproto": ["127.0.0.1:9443", "127.0.0.1:19443"] } }
```

- `target_host` — адрес цели порта. Пусто — `backend_host`, как у портов VPN.
- Когда у класса есть порты, `socks_port` этого класса нужен каждому включённому плечу.
- `backend_targets` — что проба класса открывает через плечо вместо `backend_ports`.
  Хватает одной открытой цели.

### Порядок

Каждый шаг на сервере — отдельное «да» владельца. Шаги 4 и 7 делаются ночью.
Шаги 1–6 работающий MTProto не трогают.

**1. Код в `main`.** Деплой перезапускает vpnbot. telemt на основном выходе не перезапускается.

**2. Второй выход: telemt.** Порядок с шагом 1 любой: без telemt на выходе vpnbot
пишет в журнал ошибку доставки раз в минуту и сам доставит конфиг, когда telemt появится.

```bash
# с основного выхода; суммы на обоих серверах должны совпасть
scp /bin/telemt root@<адрес выхода>:/bin/telemt
sha256sum /bin/telemt
# на втором выходе
echo 'TELEMT_PORTS="9443 19443"' >> /etc/backhaul-exit/params.env
./install.sh /etc/backhaul-exit/params.env
```

Скрипт меняет правило Reality-плеча и перезапускает его: делать, пока монитор
не держит людей на втором выходе. Проверка через минуту после доставки:
`systemctl is-active telemt telemt-alt`; `ss -ltn` показывает 9443 и 19443 только на `127.0.0.1`.

**3. RuVDS: адрес второго выхода в nginx.** В `/etc/nginx/stream-sni.conf`, блок
`geo $from_hetzner`, добавить строку `<адрес выхода>/32 1;`. Затем
`nginx -t && systemctl reload nginx`. Без этого маскировка telemt-alt со второго
выхода пойдёт на `cdn.moskva.live`, то есть на RuVDS, и вернётся в relay по кругу.

**4. Основной выход: порты telemt для плеч (ручная правка).** Сначала копии трёх файлов.

- `/etc/sing-box-bh/reality.json` и `/etc/sing-box-bhws/config.json`: в правиле с
  `"ip_cidr": ["127.0.0.1/32"]` список портов `[2070]` заменить на `[2070, 9443, 19443]`.
  Проверить `sing-box check -c <файл>`.
- `/etc/ssh/sshd_config.d/60-backhaul.conf`: в `PermitOpen` дописать
  `127.0.0.1:9443 127.0.0.1:19443`. Проверить `sshd -t`, затем `systemctl reload ssh`.
- `systemctl restart sing-box-bh-reality sing-box-bhws`. Это обрывает VPN на основном плече на секунду.

Основной выход из репозитория не собирается. Повторный запуск
`deploy/hetzner/backhaul/install.sh` соберёт `PermitOpen` из `params.env` и сотрёт
дописанное руками: порты входов, вход Xray и telemt.

**5. RuVDS: адаптеры класса `mtproto`.**

```bash
cat >> /etc/backhaul/exit-x2.env <<'EOF'
REALITY_SOCKS_PORT_MTPROTO=11094
SSH_SOCKS_PORT_MTPROTO=11095
EOF
./add-exit-leg.sh /etc/backhaul/exit-x2.env
systemctl restart backhaul-fssh@mtproto    # старая сессия ssh держит старый PermitOpen
```

Скрипт перезапускает адаптер Reality-плеча второго выхода и откажет, если
монитор сейчас держит на нём людей.

**6. Проверка до перевода.** На RuVDS, через SOCKS класса `mtproto` каждого плеча:

```bash
for p in 11090 11092 11094 11095; do
  for t in "lk.rt.ru 9443" "cdn.moskva.live 19443"; do set -- $t
    curl -s -o /dev/null -w "socks $p $1: verify=%{ssl_verify_result} tls=%{time_appconnect}" \
      --socks5 127.0.0.1:$p --resolve "$1:$2:127.0.0.1" --max-time 10 "https://$1:$2/"
    echo " curl=$?"
  done
done
```

Смотреть на `curl=`, а не на `verify=`: при отказе плеча TLS не начинается, и
curl печатает `verify=0 tls=0.000000`. Живое плечо — это `curl=0` и `tls` больше нуля.

- `lk.rt.ru` через все четыре плеча: `curl=0`, `verify=0` (сертификат `*.rt.ru`).
- `cdn.moskva.live`: строка совпадает со старым путём, включая `curl=`. Старый путь:
  та же команда с `--resolve cdn.moskva.live:29445:127.0.0.1 https://cdn.moskva.live:29445/` без `--socks5`.
- Время: 10 рукопожатий старым путём (`--resolve lk.rt.ru:29443:127.0.0.1`, без
  `--socks5`) и 10 новым (SOCKS 11090). Медиана `tls` нового пути хуже больше чем
  на 50 мс — перевод не делать, искать причину.

**7. Перевод.** Порядок жёсткий: сначала остановить туннели, потом запускать relay.
Если порт занят, relay не поднимется целиком, вместе с VPN.

```bash
# на ноутбуке, из main: старый монитор новых полей не знает
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o backhaul-monitor ./cmd/backhaul-monitor
# на RuVDS
cp -p /usr/local/bin/backhaul-monitor /usr/local/bin/backhaul-monitor.bak-$(date +%Y%m%d)
install -m 0755 backhaul-monitor /usr/local/bin/backhaul-monitor
cp -p /etc/vpnbot/backhaul.json /etc/vpnbot/backhaul.json.bak-$(date +%Y%m%d)-mt
# правка backhaul.json: поля из начала раздела
./relay-rerender.sh        # в отличиях только новое: два inbound, sel-mtproto, bh-*-mtproto
systemctl stop sing-box-tunnel9443 sing-box-tunnel-alt
systemctl restart sing-box-relay && systemctl restart backhaul-monitor
systemctl disable sing-box-tunnel9443 sing-box-tunnel-alt
```

`disable` обязателен: после перезагрузки RuVDS старый туннель занял бы порт
раньше relay, и relay не поднялся бы.

Проверка: `backhaul-monitor -config /etc/vpnbot/backhaul.json -status` показывает
класс `mtproto` и четыре здоровых плеча; порты 29443 и 29445 слушает relay; число
сессий telemt на основном выходе возвращается к прежнему; Telegram через прокси работает.

Откат: вернуть `/etc/vpnbot/backhaul.json` и `/etc/sing-box-relay/config.json` из
копий, `systemctl restart sing-box-relay && systemctl restart backhaul-monitor`,
`systemctl enable --now sing-box-tunnel9443 sing-box-tunnel-alt`. Новый бинарник
монитора со старым `backhaul.json` работает, возвращать его не нужно.

**8. Учебное переключение.**

```bash
backhaul-monitor -config /etc/vpnbot/backhaul.json -force mtproto=x2-reality
# переподключить Telegram; на втором выходе у telemt появляются соединения
backhaul-monitor -config /etc/vpnbot/backhaul.json -force mtproto=primary
backhaul-monitor -config /etc/vpnbot/backhaul.json -force mtproto=
```

**9. Через неделю.** Удалить на RuVDS службы и конфиги `sing-box-tunnel9443` и
`sing-box-tunnel-alt`; на основном выходе остановить `sing-box-tun-htz` и закрыть
порт 8765. До этого они лежат остановленными как откат.

### Ограничения MTProto

- Пробе хватает одной открытой цели: падение одного из двух telemt она не заметит.
- Выход, пропустивший доставку, держит старый список людей до повтора.
- Выключение MTProto в базе не останавливает telemt на выходах: остановить руками.
- Если убрать из базы второе имя FakeTLS, `telemt-alt` остаётся работать со старым
  списком людей на всех выходах: остановить руками.
- Рядом с конфигом на выходе лежит пустой файл `telemt.toml.ok`: метка удачного
  перезапуска. Без неё vpnbot перезапустит telemt при следующей доставке.
- MTProto и VPN идут на один адрес выхода. Бан адреса переключает оба класса,
  каждый своим решением.
- Блокировку RuVDS это не лечит.

## Ограничения

- `render-config.sh` на работающем RuVDS откажется запускаться: он собирает
  `backhaul.json` с нуля и стёр бы ручные правки.
- SSH-плечо медленнее Reality-плеча. Это запасной путь.
- Порты входов на выходе закрыты снаружи таблицей nft `inet vpnbot_exit`. Люди
  приходят только через плечо. Таблица закрывает порты из `BACKEND_PORTS`.
  Остальные порты конфига (входы с российским выходом) закрывает фаервол
  сервера: на выходе должен быть включён ufw с запретом входящих по умолчанию.
- Выход у того же хостера защищает от бана одного адреса и отказа одного
  сервера. От блокировки сетей хостера и блокировки аккаунта он не защищает.
