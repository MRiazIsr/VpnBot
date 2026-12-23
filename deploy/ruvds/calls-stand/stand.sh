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
# shortcut: перед отправкой имени в SOCKS сервер olcRTC сам спрашивает его у
# net.dns (проверка «не частный ли адрес») — имена сайтов уходят в DNS с RuVDS
# открытым текстом. Для стенда с одним проверяющим терпимо; перед раздачей людям
# дать ему резолвер, который не виден снаружи.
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
  dns: "${STAND_DNS:-77.88.8.8:53}"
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
  printf 'mode: gen\nauth:\n  provider: %s\nnet:\n  dns: "%s"\ngen:\n  amount: 1\n' "$PROVIDER" "${STAND_DNS:-77.88.8.8:53}" > "$cfg"
  chown "$RUN_USER" "$cfg"
  runuser -u "$RUN_USER" -- env HOME=/tmp "$BIN" "$cfg" 2>/dev/null | grep -E '^[^[:space:]]+:[^[:space:]]+$' | tail -n 1 || true
  rm -f "$cfg"
}

install_stand() {
  local room="${1:-}" src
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
  printf 'PROVIDER=%q\nTRANSPORT=%q\nROOM=%q\nKEY=%q\n' "$PROVIDER" "$TRANSPORT" "$ROOM" "$KEY" > "$DIR/params.env"
  yaml srv > "$DIR/server.yaml"
  chown root:"$RUN_USER" "$DIR/server.yaml"; chmod 0640 "$DIR/server.yaml"

  cat > "/etc/systemd/system/$UNIT" <<EOF
[Unit]
Description=olcRTC stand: call-service tunnel (deploy/ruvds/calls-stand/stand.sh)
After=network-online.target
Wants=network-online.target

[Service]
User=$RUN_USER
ExecStart=$BIN $DIR/server.yaml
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
  # shellcheck disable=SC2016
  printf 'olcrtc://%s?%s@%s#%s$MRVPN-stand\n' "$PROVIDER" "$TRANSPORT" "$ROOM" "$KEY"
}

remove_stand() {
  systemctl disable --now "$UNIT" 2>/dev/null || true
  rm -f "/etc/systemd/system/$UNIT"
  systemctl daemon-reload
  rm -rf "$DIR" "$STATE"
  # Программа и пользователь общие: уходят с последним экземпляром.
  if ! compgen -G "/etc/olcrtc-stand*" > /dev/null; then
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
