#!/usr/bin/env bash
# Стенд аварийного канала через сервис звонков: olcRTC (ghostlane-project/olcrtc).
#
#   телефон (Ghostlane) → комната сервиса звонков ← сервер olcRTC здесь → SOCKS relay → выход
#
# Зачем: узнать, держит ли туннель через комнату звонка (МТС Линк, DION,
# Контур Толк, VK Teams) и с какой скоростью, до раздачи людям.
#
# Что ставит (всё на RuVDS, входящих портов нет — сервер сам входит в комнату гостем):
#   /usr/local/bin/olcrtc        готовый файл; кладётся рядом со скриптом как ./olcrtc
#                                (сборка: GOOS=linux GOARCH=amd64 CGO_ENABLED=0
#                                 go build -trimpath -ldflags "-s -w" ./cmd/olcrtc, тег v0.19.0)
#   /etc/olcrtc-stand/           server.yaml и params.env (ключ создаётся один раз)
#   olcrtc-stand.service         служба под пользователем olcrtc, без прав и с потолком памяти
#
# Выход людей — SOCKS relay 127.0.0.1:11070 (тот же, что у входа на Xray): имена
# сайтов разрешает выход, правила sing-box на выходе действуют. Вход в сервис
# звонков и поток идут с адреса этого сервера напрямую.
#
# Имена сайтов людей в DNS с этого сервера не уходят. Сервер olcRTC перед отправкой
# имени в SOCKS спрашивает его у net.dns (проверка «не частный ли адрес»), а при
# отказе — у системного резолвера. Оба ведут в olcrtc-dns.service: dnsmasq на
# 127.0.5.3 отвечает только на домены самих сервисов звонков, на остальное —
# NXDOMAIN, и olcRTC отдаёт имя выходу как есть. Адреса-числа и локальные имена
# olcRTC режет сам, имена с частным адресом — правила sing-box на выходе.
#
# Комнату создаёт владелец аккаунта сервиса; olcRTC её не создаёт:
#   mtslink  постоянная встреча, https://my.mts-link.ru/j/<owner>/<event>
#   dion     встреча с гостевым доступом, https://dion.vc/event/<id>
#   ktalk    комната пространства, https://<имя>.ktalk.ru/<комната>
#   vkteams  ссылка входа, https://calls.myteam.mail.ru/join/<hash>
#   salutejazz  ссылка не нужна: комнату создаёт сам olcRTC анонимным запросом
#
# Запуск на RuVDS от root:
#   ./stand.sh install <ссылка комнаты>   поставить; STAND_PROVIDER=mtslink|dion|ktalk|vkteams|salutejazz
#   ./stand.sh check                      второй гость (клиент olcRTC) с этого же сервера: связь и скорость
#   ./stand.sh link                       ссылка olcrtc:// для приложения (в ней ключ — не пересылать)
#   ./stand.sh remove                     убрать всё, что поставил install
#
# Второй сервис рядом с первым — свой экземпляр: STAND_NAME=sj перед каждой командой
# (свои /etc/olcrtc-stand-sj, служба olcrtc-stand-sj и порт учёта 9465). Третьему
# экземпляру порт учёта задавать самому: STAND_STATS_PORT при каждом вызове.
set -euo pipefail

NAME="${STAND_NAME:-}"
DIR=/etc/olcrtc-stand${NAME:+-$NAME}
STATE=/var/lib/olcrtc-stand${NAME:+-$NAME}
UNIT=olcrtc-stand${NAME:+-$NAME}.service
BIN=/usr/local/bin/olcrtc
RUN_USER=olcrtc
RELAY_PORT="${STAND_RELAY_PORT:-11070}"
STATS_PORT="${STAND_STATS_PORT:-$([[ -n $NAME ]] && echo 9465 || echo 9464)}"
CHECK_PORT="${STAND_CHECK_PORT:-12091}"
PROVIDER="${STAND_PROVIDER:-mtslink}"
UPSTREAM="${STAND_DNS:-77.88.8.8:53}"       # кого фильтр спрашивает про домены сервисов звонков
DNS_ADDR="${STAND_DNS_ADDR:-127.0.5.3}"     # свой адрес петли: порт 53 на нём свободен
DNS_CONF=/etc/olcrtc-dns.conf
DNS_RESOLV=/etc/olcrtc-resolv.conf
DNS_UNIT=olcrtc-dns.service

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

[[ $EUID -eq 0 ]] || die "нужен root"
[[ "$NAME" =~ ^[a-z0-9]*$ ]] || die "STAND_NAME: только строчные буквы и цифры"

# Транспорт задаёт сам сервис: МТС Линк, DION и VK Teams несут только видеопоток,
# Контур Толк и SaluteJazz — только канал данных (docs/providers.ru.md проекта).
transport_for() {
  case "$1" in
    mtslink|dion|vkteams) echo vp8channel ;;
    ktalk|salutejazz) echo datachannel ;;
    *) die "неизвестный сервис: $1 (mtslink, dion, ktalk, vkteams, salutejazz)" ;;
  esac
}

# yaml <роль> — конфиг сервера (srv) или проверочного клиента (cnc).
yaml() {
  cat <<EOF
mode: $1
auth:
  provider: $PROVIDER
room:
  id: "$ROOM"
crypto:
  key: "$KEY"
net:
  transport: $TRANSPORT
  dns: "$DNS_ADDR:53"
liveness:
  interval: 10s
  timeout: 15s
  failures: 4
EOF
  if [[ $1 == srv ]]; then
    cat <<EOF
socks:
  proxy_addr: "127.0.0.1"
  proxy_port: $RELAY_PORT
stats:
  listen: "127.0.0.1:$STATS_PORT"
EOF
  else
    cat <<EOF
socks:
  host: "127.0.0.1"
  port: $CHECK_PORT
EOF
  fi
}

load_params() {
  [[ -f "$DIR/params.env" ]] || die "стенд не установлен: нет $DIR/params.env"
  # shellcheck disable=SC1091
  . "$DIR/params.env"
}

# gen_room — комната сервиса, который создаёт их через API (умеет только salutejazz).
# Печатает строку <код>:<пароль>; пусто — сервис отказал.
gen_room() {
  local cfg
  cfg="$(mktemp /run/olcrtc-gen.XXXXXX.yaml)"
  printf 'mode: gen\nauth:\n  provider: %s\nnet:\n  dns: "%s"\ngen:\n  amount: 1\n' "$PROVIDER" "$UPSTREAM" > "$cfg"
  chown "$RUN_USER" "$cfg"
  runuser -u "$RUN_USER" -- env HOME=/tmp "$BIN" "$cfg" 2>/dev/null | grep -E '^[^[:space:]]+:[^[:space:]]+$' | tail -n 1 || true
  rm -f "$cfg"
}

# setup_dns — общий для всех экземпляров фильтр DNS (см. шапку). Домены берёт из
# params.env каждого экземпляра; проверяет себя: чужое имя обязано получить отказ.
setup_dns() {
  command -v dnsmasq >/dev/null || die "нужен dnsmasq (пакет dnsmasq-base)"
  local f d
  {
    printf 'listen-address=%s\nbind-interfaces\nno-resolv\nno-hosts\ncache-size=1000\n' "$DNS_ADDR"
    for f in /etc/olcrtc-stand*/params.env; do
      # shellcheck disable=SC1090
      if [[ -f "$f" ]]; then (. "$f"; echo "${DNS_ALLOW:-}"); fi
    done | tr ' ' '\n' | sort -u | while read -r d; do
      if [[ -n "$d" ]]; then printf 'server=/%s/%s\n' "$d" "${UPSTREAM/:/#}"; fi
    done
    echo 'address=/#/'
  } > "$DNS_CONF"
  chown root:"$RUN_USER" "$DNS_CONF"; chmod 0640 "$DNS_CONF"
  echo "nameserver $DNS_ADDR" > "$DNS_RESOLV"; chmod 0644 "$DNS_RESOLV"
  cat > "/etc/systemd/system/$DNS_UNIT" <<EOF
[Unit]
Description=olcRTC stands: resolver that answers call-service names only (deploy/ruvds/calls-stand/stand.sh)
After=network-online.target
Wants=network-online.target

[Service]
User=$RUN_USER
ExecStart=$(command -v dnsmasq) --keep-in-foreground --pid-file= --conf-file=$DNS_CONF
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
Restart=on-failure
RestartSec=5
NoNewPrivileges=true
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
MemoryMax=50M

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable "$DNS_UNIT" >/dev/null 2>&1
  systemctl restart "$DNS_UNIT"
  sleep 1
  systemctl is-active --quiet "$DNS_UNIT" || { journalctl -u "$DNS_UNIT" -n 10 --no-pager >&2; die "фильтр DNS не поднялся"; }
  if command -v dig >/dev/null; then
    dig +tries=1 +time=3 "@$DNS_ADDR" example.org A | grep -q 'status: NXDOMAIN' || die "фильтр DNS ответил на чужое имя"
  fi
}

install_stand() {
  local room="${1:-}" src host
  [[ -n "$room" || "$PROVIDER" == salutejazz ]] || die "нужна ссылка комнаты: $0 install <ссылка>"
  # Ссылка попадает в yaml в кавычках: кавычка, пробел или перевод строки ломают файл.
  [[ "$room" != *[[:space:]\"\\]* ]] || die "в ссылке комнаты пробел, кавычка или обратная черта"
  TRANSPORT="$(transport_for "$PROVIDER")"
  ss -ltn | grep -q "127.0.0.1:$RELAY_PORT " || die "SOCKS relay 127.0.0.1:$RELAY_PORT не слушает — выхода нет"

  src="$(dirname "$(readlink -f "$0")")/olcrtc"
  if [[ -f "$src" ]]; then
    install -m 0755 "$src" "$BIN"
  fi
  [[ -x "$BIN" ]] || die "нет $BIN: положите собранный файл рядом со скриптом как ./olcrtc"

  id "$RUN_USER" &>/dev/null || useradd --system --no-create-home --shell /usr/sbin/nologin "$RUN_USER"
  umask 077
  mkdir -p "$DIR"
  chown root:"$RUN_USER" "$DIR"; chmod 0750 "$DIR"

  # Ключ создаётся один раз: повторный install его сохраняет, меняются сервис и комната.
  KEY=""
  # shellcheck disable=SC1091
  [[ -f "$DIR/params.env" ]] && KEY="$(. "$DIR/params.env"; echo "${KEY:-}")"
  [[ -n "$KEY" ]] || KEY="$(openssl rand -hex 32)"
  # Без ссылки (salutejazz): прежняя комната остаётся — ссылка у людей не меняется;
  # новой нет — её создаёт сам olcRTC.
  if [[ -z "$room" ]]; then
    if [[ -f "$DIR/params.env" ]]; then
      # shellcheck disable=SC1091
      room="$(. "$DIR/params.env"; if [[ "${PROVIDER:-}" == salutejazz ]]; then echo "${ROOM:-}"; fi)"
    fi
    [[ -n "$room" ]] || room="$(gen_room)"
    [[ -n "$room" ]] || die "сервис $PROVIDER не создал комнату"
  fi
  ROOM="$room"
  # Домены, которые стенд разрешает сам: домен из ссылки комнаты, свой домен у
  # сервиса без ссылки и STAND_DNS_ALLOW (через пробел). Остальному фильтр откажет.
  DNS_ALLOW="${STAND_DNS_ALLOW:-}"
  host="$(sed -nE 's#^[a-z]+://([^/:?]+).*#\1#p' <<<"$ROOM")"
  if [[ -n "$host" ]]; then DNS_ALLOW+=" $(awk -F. '{print $(NF-1)"."$NF}' <<<"$host")"; fi
  if [[ "$PROVIDER" == salutejazz ]]; then DNS_ALLOW+=" salutejazz.ru"; fi
  [[ "$DNS_ALLOW" =~ ^[a-z0-9.\ -]+$ ]] || die "не понял домены сервиса «$DNS_ALLOW»: задайте STAND_DNS_ALLOW"
  printf 'PROVIDER=%q\nTRANSPORT=%q\nROOM=%q\nKEY=%q\nDNS_ALLOW=%q\n' "$PROVIDER" "$TRANSPORT" "$ROOM" "$KEY" "$DNS_ALLOW" > "$DIR/params.env"
  setup_dns
  yaml srv > "$DIR/server.yaml"
  chown root:"$RUN_USER" "$DIR/server.yaml"; chmod 0640 "$DIR/server.yaml"

  cat > "/etc/systemd/system/$UNIT" <<EOF
[Unit]
Description=olcRTC stand: call-service tunnel (deploy/ruvds/calls-stand/stand.sh)
After=network-online.target $DNS_UNIT
Wants=network-online.target $DNS_UNIT

[Service]
User=$RUN_USER
ExecStart=$BIN $DIR/server.yaml
# Системный резолвер службы — тот же фильтр: olcRTC идёт к нему, когда net.dns отказал.
BindReadOnlyPaths=$DNS_RESOLV:/etc/resolv.conf
StateDirectory=olcrtc-stand${NAME:+-$NAME}
WorkingDirectory=$STATE
Environment=HOME=$STATE
Restart=on-failure
RestartSec=10
# Чужой код на входном сервере: без прав, без записи в систему, с потолком
# памяти и процессора — боевые службы он вытеснить не должен.
NoNewPrivileges=true
CapabilityBoundingSet=
ProtectSystem=strict
ProtectHome=true
PrivateTmp=true
PrivateDevices=true
ProtectKernelTunables=true
ProtectKernelModules=true
ProtectControlGroups=true
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK
MemoryMax=700M
CPUQuota=100%

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable "$UNIT" >/dev/null 2>&1
  systemctl restart "$UNIT"
  sleep 15
  systemctl is-active --quiet "$UNIT" || { journalctl -u "$UNIT" -n 20 --no-pager >&2; die "служба не поднялась"; }
  log "служба работает: сервис $PROVIDER, транспорт $TRANSPORT"
  journalctl -u "$UNIT" -n 8 --no-pager -o cat || true
  log "дальше: $0 check"
}

check_stand() {
  load_params
  systemctl is-active --quiet "$UNIT" || die "служба $UNIT не работает"
  local cfg out pid code i
  cfg="$(mktemp /run/olcrtc-check.XXXXXX.yaml)"
  out="$(mktemp /run/olcrtc-check.XXXXXX.log)"
  yaml cnc > "$cfg"
  chown "$RUN_USER" "$cfg" "$out"
  runuser -u "$RUN_USER" -- env HOME=/tmp "$BIN" "$cfg" > "$out" 2>&1 &
  pid=$!
  # shellcheck disable=SC2064
  trap "kill $pid 2>/dev/null; rm -f '$cfg' '$out'" EXIT

  local p="--socks5-hostname 127.0.0.1:$CHECK_PORT"
  log "жду туннель (до 2 минут)"
  code=000
  for i in $(seq 1 12); do
    # shellcheck disable=SC2086
    code="$(curl -s -o /dev/null -w '%{http_code}' $p --max-time 10 https://www.gstatic.com/generate_204 || true)"
    [[ "$code" == 204 ]] && break
    kill -0 "$pid" 2>/dev/null || break
    sleep 2
  done
  if [[ "$code" != 204 ]]; then
    tail -n 15 "$out" >&2
    die "туннель не поднялся (ответ $code)"
  fi
  log "туннель поднялся с попытки $i"
  # shellcheck disable=SC2086
  {
    echo "адрес выхода : $(curl -s $p --max-time 20 https://api.ipify.org || echo нет)"
    echo "вниз 5 МБ    : $(curl -s -o /dev/null -w '%{size_download} байт, %{speed_download} байт/с' $p --max-time 60 'https://speed.cloudflare.com/__down?bytes=5000000' || echo ошибка)"
    echo "вверх 1 МБ   : $(head -c 1000000 /dev/urandom | curl -s -o /dev/null -w '%{size_upload} байт, %{speed_upload} байт/с' $p --max-time 60 --data-binary @- https://speed.cloudflare.com/__up || echo ошибка)"
  }
  echo "учёт сервера : $(curl -s --max-time 5 "http://127.0.0.1:$STATS_PORT/stats" | head -c 400 || echo нет)"
  log "проверка закончена"
}

link_stand() {
  load_params
  # Формат docs/uri.ru.md проекта: olcrtc://<сервис>?<транспорт>@<комната>#<ключ>$<подпись>
  # Подпись приложения показывают человеку как имя сервера: у каждого сервиса своя.
  local label="$PROVIDER"
  case "$PROVIDER" in mtslink) label=MTS-Link ;; salutejazz) label=SaluteJazz ;; esac
  # shellcheck disable=SC2016
  printf 'olcrtc://%s?%s@%s#%s$%s\n' "$PROVIDER" "$TRANSPORT" "$ROOM" "$KEY" "$label"
}

remove_stand() {
  systemctl disable --now "$UNIT" 2>/dev/null || true
  rm -f "/etc/systemd/system/$UNIT"
  systemctl daemon-reload
  rm -rf "$DIR" "$STATE"
  # Программа, пользователь и фильтр DNS общие: уходят с последним экземпляром.
  if compgen -G "/etc/olcrtc-stand*/params.env" > /dev/null; then
    setup_dns
  else
    systemctl disable --now "$DNS_UNIT" 2>/dev/null || true
    rm -f "/etc/systemd/system/$DNS_UNIT" "$DNS_CONF" "$DNS_RESOLV"
    systemctl daemon-reload
    rm -f "$BIN"
    id "$RUN_USER" &>/dev/null && userdel "$RUN_USER" || true
  fi
  log "стенд убран"
}

case "${1:-}" in
  install) install_stand "${2:-}" ;;
  check)   check_stand ;;
  link)    link_stand ;;
  remove)  remove_stand ;;
  *) echo "использование: $0 install <ссылка комнаты> | check | link | remove" >&2; exit 2 ;;
esac
