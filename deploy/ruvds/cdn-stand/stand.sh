#!/usr/bin/env bash
# Стенд пути под белые списки: клиент → (CDN) → nginx сайта → Xray → цепочка выхода.
#
# Зачем: узнать, проходит ли XHTTP с отдачей методом GET (данные в заголовках)
# и VLESS Encryption через наш origin и через российский CDN, и с какой скоростью.
#
# Что ставит (всё на RuVDS, наружу новых портов нет):
#   /etc/xray-cdnstand/            отдельный Xray на 127.0.0.1, один тестовый пользователь
#   xray-cdnstand.service          его служба; боевой xray.service не трогается
#   /etc/nginx/snippets/cdn-stand.conf   location со случайным путём + лимиты заголовков
#   одна строка include в блоке сайта moskva.conf
#
# Выход — тот же, что у боевого входа на Xray: outbounds и правила маршрута
# копируются из /etc/xray/config.json, наружу трафик выпускают sing-box.
#
# Запуск на RuVDS от root:
#   ./stand.sh install            поставить (повторный запуск ничего не ломает);
#                                 STAND_UP_BYTES=16384 — размер отдачи на запрос
#   ./stand.sh check [адрес]      прогнать клиент через туннель; адрес — домен CDN,
#                                 по умолчанию сам сайт (без CDN);
#                                 STAND_POST_INTERVAL_MS=10 — пауза между запросами отдачи
#   ./stand.sh remove             убрать всё, что поставил install
set -euo pipefail

DIR=/etc/xray-cdnstand
UNIT=xray-cdnstand.service
SNIPPET=/etc/nginx/snippets/cdn-stand.conf
SITE="${STAND_SITE_CONF:-/etc/nginx/sites-available/moskva.conf}"
XRAY=/usr/local/bin/xray
PROD=/etc/xray/config.json
PORT="${STAND_PORT:-12080}"
CHECK_PORT="${STAND_CHECK_PORT:-12081}"
DOMAIN="${STAND_DOMAIN:-moskva.live}"
# Сколько байт отдачи клиент кладёт в один GET. Делится на заголовки по 4096.
UP_BYTES="${STAND_UP_BYTES:-4096}"

log() { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
die() { printf '\033[1;31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

[[ $EUID -eq 0 ]] || die "нужен root"

backup_dir() {
  local d
  d="/root/backhaul-backups/$(date -u +%Y%m%d-%H%M%S)/cdn-stand"
  mkdir -p "$d"; echo "$d"
}

install_stand() {
  for f in "$XRAY" "$PROD" "$SITE"; do [[ -e "$f" ]] || die "нет файла $f"; done
  local bak; bak="$(backup_dir)"
  umask 077
  mkdir -p "$DIR"

  # Ключи, пользователь и путь создаются один раз: повторный install их сохраняет.
  if [[ ! -f "$DIR/params.env" ]]; then
    local keys dec enc
    keys="$("$XRAY" vlessenc)"
    # Берём пару X25519 (первую секцию), как EnsureXDNSKeys в service/xrayhetzner.go.
    dec="$(awk -F'"' '/Authentication: X25519/{f=1} f&&/"decryption"/{print $4; exit}' <<<"$keys")"
    enc="$(awk -F'"' '/Authentication: X25519/{f=1} f&&/"encryption"/{print $4; exit}' <<<"$keys")"
    [[ -n "$dec" && -n "$enc" ]] || die "не разобрал вывод xray vlessenc"
    {
      printf "STAND_UUID='%s'\n" "$("$XRAY" uuid)"
      printf "STAND_PATH='/%s'\n" "$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')"
      printf "STAND_DEC='%s'\n" "$dec"
      printf "STAND_ENC='%s'\n" "$enc"
    } > "$DIR/params.env"
    log "созданы ключи, пользователь и путь стенда"
  fi
  # shellcheck disable=SC1091
  source "$DIR/params.env"

  log "конфиги Xray: сервер и клиент"
  [[ -f "$DIR/config.json" ]] && cp -p "$DIR/config.json" "$bak/"
  STAND_PORT="$PORT" STAND_DOMAIN="$DOMAIN" STAND_DIR="$DIR" STAND_PROD="$PROD" STAND_UP_BYTES="$UP_BYTES" \
  STAND_UUID="$STAND_UUID" STAND_PATH="$STAND_PATH" STAND_DEC="$STAND_DEC" STAND_ENC="$STAND_ENC" \
  python3 - <<'PY'
import json, os, urllib.parse
e = os.environ
d, domain = e["STAND_DIR"], e["STAND_DOMAIN"]
prod = json.load(open(e["STAND_PROD"]))

# Отдача с клиента — GET с данными в заголовках: узлы CDN отвечают 413 на тело.
# mode обязан быть задан явно на обеих сторонах (Xray-core PR 5414).
xh = {"path": e["STAND_PATH"], "mode": "packet-up", "uplinkHTTPMethod": "GET",
      "uplinkDataPlacement": "header", "scMaxEachPostBytes": int(e["STAND_UP_BYTES"])}

# Правила с inboundTag относятся к входам боевого конфига, здесь их нет.
routing = dict(prod.get("routing", {}))
routing["rules"] = [r for r in routing.get("rules", []) if "inboundTag" not in r]

server = {
    # access none: на российском узле не пишем, кто куда ходил.
    "log": {"access": "none", "loglevel": "warning"},
    "inbounds": [{
        "tag": "cdn-stand", "listen": "127.0.0.1", "port": int(e["STAND_PORT"]), "protocol": "vless",
        "settings": {"clients": [{"id": e["STAND_UUID"], "email": "cdn-stand"}], "decryption": e["STAND_DEC"]},
        "streamSettings": {"network": "xhttp", "xhttpSettings": xh},
    }],
    "outbounds": prod["outbounds"],
    "routing": routing,
}
client = {
    "remarks": "MRVPN-CDN-stand",
    "log": {"loglevel": "warning"},
    "inbounds": [{"tag": "socks", "listen": "127.0.0.1", "port": 10808, "protocol": "socks", "settings": {"udp": True}}],
    "outbounds": [{
        "tag": "proxy", "protocol": "vless",
        "settings": {"vnext": [{"address": domain, "port": 443,
                                "users": [{"id": e["STAND_UUID"], "encryption": e["STAND_ENC"]}]}]},
        "streamSettings": {
            "network": "xhttp", "security": "tls",
            "tlsSettings": {"serverName": domain, "alpn": ["h2", "http/1.1"], "fingerprint": "firefox"},
            "xhttpSettings": dict(xh, host=domain),
        },
    }],
}
extra = {k: v for k, v in xh.items() if k not in ("path", "mode")}
q = urllib.parse.urlencode({
    "type": "xhttp", "security": "tls", "sni": domain, "fp": "firefox", "alpn": "h2,http/1.1",
    "host": domain, "path": xh["path"], "mode": xh["mode"], "encryption": e["STAND_ENC"],
    "extra": json.dumps(extra, separators=(",", ":")),
}, quote_via=urllib.parse.quote)
link = "vless://%s@%s:443?%s#MRVPN-CDN-stand" % (e["STAND_UUID"], domain, q)

for name, body in (("config.json", json.dumps(server, indent=2)),
                   ("client.json", json.dumps(client, indent=2)),
                   ("client.link", link + "\n")):
    with open(os.path.join(d, name), "w") as f:
        f.write(body)
print("outbounds:", [o.get("tag") for o in server["outbounds"]], "rules:", len(routing["rules"]))
PY
  chmod 600 "$DIR"/*
  XRAY_LOCATION_ASSET=/usr/local/share/xray "$XRAY" run -test -c "$DIR/config.json" >/dev/null \
    || die "Xray не принял конфиг стенда"
  log "xray -test: OK"

  cat > "/etc/systemd/system/$UNIT" <<EOF
[Unit]
Description=Xray: стенд пути через CDN (VPN-5), только loopback
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
Environment=XRAY_LOCATION_ASSET=/usr/local/share/xray
ExecStart=$XRAY run -c $DIR/config.json
Restart=on-failure
RestartSec=5
LimitNOFILE=65536
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
CapabilityBoundingSet=
AmbientCapabilities=

[Install]
WantedBy=multi-user.target
EOF
  chmod 644 "/etc/systemd/system/$UNIT"
  systemctl daemon-reload
  systemctl enable "$UNIT" >/dev/null 2>&1
  systemctl restart "$UNIT"   # это служба стенда, людей на ней нет
  sleep 1
  systemctl is-active --quiet "$UNIT" || die "служба стенда не поднялась: journalctl -u $UNIT"
  log "служба $UNIT работает на 127.0.0.1:$PORT"

  log "nginx: location стенда"
  cp -p "$SITE" "$bak/"
  [[ -f "$SNIPPET" ]] && cp -p "$SNIPPET" "$bak/"
  # Лимиты заголовков — на уровне блока сайта: nginx 1.18 по HTTP/2 принимает
  # поле до 4 КБ, а кусок отдачи в base64 длиннее. Другие сайты не затронуты.
  cat > "$SNIPPET" <<EOF
# Стенд VPN-5: XHTTP за CDN. Ставит и убирает deploy/ruvds/cdn-stand/stand.sh.
large_client_header_buffers 8 32k;
http2_max_field_size 32k;
http2_max_header_size 128k;

location $STAND_PATH {
    proxy_pass http://127.0.0.1:$PORT;
    proxy_http_version 1.1;
    proxy_set_header Host \$host;
    proxy_buffering off;
    proxy_request_buffering off;
    proxy_read_timeout 300s;
    proxy_send_timeout 300s;
    access_log off;   # в пути лежат идентификаторы сессий
}
EOF
  chmod 644 "$SNIPPET"
  if ! grep -qF "$SNIPPET" "$SITE"; then
    # Строка встаёт после server_name первого (именованного) блока сайта.
    sed -i "0,/server_name[^;]*;/s||&\n    include $SNIPPET;|" "$SITE"
    grep -qF "$SNIPPET" "$SITE" || die "не нашёл server_name в $SITE"
  fi
  if ! nginx -t 2>/dev/null; then
    cp -p "$bak/$(basename "$SITE")" "$SITE"
    rm -f "$SNIPPET"
    die "nginx -t не прошёл — конфиг сайта возвращён, nginx не перечитан"
  fi
  systemctl reload nginx   # перечитывание: открытые соединения не рвутся
  log "готово. Копии прежних файлов: $bak"
  log "клиент: $DIR/client.json и $DIR/client.link (не печатать: в них ключи)"
}

# Проверка: клиент Xray идёт через 443 → nginx → стенд → выход.
check_stand() {
  local addr="${1:-$DOMAIN}" tmp pid rc=0
  [[ -f "$DIR/client.json" ]] || die "стенд не установлен"
  tmp="$(mktemp /run/cdnstand-check.XXXXXX.json)"
  CHECK_ADDR="$addr" CHECK_PORT="$CHECK_PORT" CHECK_INTERVAL_MS="${STAND_POST_INTERVAL_MS:-}" \
  python3 - "$DIR/client.json" > "$tmp" <<'PY'
import json, os, sys
c = json.load(open(sys.argv[1]))
a = os.environ["CHECK_ADDR"]
c["inbounds"][0]["port"] = int(os.environ["CHECK_PORT"])
o = c["outbounds"][0]
o["settings"]["vnext"][0]["address"] = a
o["streamSettings"]["tlsSettings"]["serverName"] = a
o["streamSettings"]["xhttpSettings"]["host"] = a
if os.environ["CHECK_INTERVAL_MS"]:  # пауза между запросами отдачи, настройка клиента
    o["streamSettings"]["xhttpSettings"]["scMinPostsIntervalMs"] = int(os.environ["CHECK_INTERVAL_MS"])
json.dump(c, sys.stdout)
PY
  "$XRAY" run -c "$tmp" >/dev/null 2>&1 &
  pid=$!
  # Клиента гасим по номеру процесса: pkill -f по строке убивает и свою ssh-оболочку.
  # EXIT, а не RETURN: die выходит из скрипта, минуя возврат из функции.
  # Значения подставляются сразу: к выходу локальных переменных уже нет.
  # shellcheck disable=SC2064
  trap "kill $pid 2>/dev/null || true; rm -f '$tmp'" EXIT
  sleep 2
  kill -0 "$pid" 2>/dev/null || die "клиент Xray не запустился"

  local px="socks5h://127.0.0.1:$CHECK_PORT"
  q() { curl -sS -x "$px" --max-time "${T:-25}" "$@" 2>&1 || true; }
  log "проверка через $addr"
  echo "зарубежный сайт : $(q -o /dev/null -w '%{http_code} за %{time_total} с' https://www.google.com/generate_204)"
  echo "российский сайт : $(q -o /dev/null -w '%{http_code} за %{time_total} с' https://ya.ru/)"
  echo "адрес выхода    : $(q https://api.ipify.org)"
  echo "локальный адрес : $(q -o /dev/null -w '%{http_code}' http://127.0.0.1:8085/ | tail -c 60)  (ждём отказ)"
  local down up
  # Здесь ошибка curl — это провал проверки: байты могут уйти в клиент и не дойти.
  down="$(curl -sS -x "$px" --max-time 90 -o /dev/null -w '%{size_download} %{speed_download}' \
    'https://speed.cloudflare.com/__down?bytes=10000000' 2>/dev/null)" || rc=1
  echo "вниз 10 МБ      : $(awk '{printf "%d байт, %.0f КБ/с", $1, $2/1024}' <<<"$down")"
  up="$(head -c 1000000 /dev/urandom | curl -sS -x "$px" --max-time 120 -o /dev/null \
    -w '%{size_upload} %{speed_upload}' -X POST --data-binary @- https://speed.cloudflare.com/__up 2>/dev/null)" || rc=1
  echo "вверх 1 МБ      : $(awk '{printf "%d байт, %.0f КБ/с", $1, $2/1024}' <<<"$up")$([[ $rc -eq 0 ]] || echo '  — с ошибкой')"
  [[ "${down%% *}" == 10000000 && "${up%% *}" == 1000000 ]] || rc=1
  [[ $rc -eq 0 ]] && log "туннель работает" || die "туннель не прошёл проверку"
}

remove_stand() {
  local bak; bak="$(backup_dir)"
  cp -p "$SITE" "$bak/" 2>/dev/null || true
  [[ -d "$DIR" ]] && cp -rp "$DIR" "$bak/"
  systemctl disable --now "$UNIT" >/dev/null 2>&1 || true
  rm -f "/etc/systemd/system/$UNIT"
  systemctl daemon-reload
  sed -i "\|include $SNIPPET;|d" "$SITE"
  rm -f "$SNIPPET"
  nginx -t 2>/dev/null || die "nginx -t не прошёл после удаления — смотри $bak"
  systemctl reload nginx
  rm -rf "$DIR"
  log "стенд убран. Копии: $bak"
}

case "${1:-}" in
  install) install_stand ;;
  check)   check_stand "${2:-}" ;;
  remove)  remove_stand ;;
  *) echo "использование: $0 install | check [адрес] | remove" >&2; exit 2 ;;
esac
