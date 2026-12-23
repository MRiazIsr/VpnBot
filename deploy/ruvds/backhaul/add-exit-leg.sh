#!/usr/bin/env bash
# Плечи до нового выхода: два адаптера SOCKS5 на RuVDS.
#
#   sing-box-bh-<имя>            SOCKS5 → VLESS + Reality → выход:LEG_PORT
#   backhaul-fssh-<имя>@vless    SOCKS5 → ssh -D → выход:22
#
# Для MTProto (класс mtproto в relay) — ещё по одному SOCKS на каждое плечо,
# если в параметрах заданы REALITY_SOCKS_PORT_MTPROTO и SSH_SOCKS_PORT_MTPROTO:
#   второй вход sk-mtproto в адаптере Reality-плеча (outbound общий, как у
#   адаптера основного плеча) и служба backhaul-fssh-<имя>@mtproto.
#
# Только добавляет новые службы на новых портах. Relay, монитор и работающие
# плечи не трогает и не перезапускает: плечи попадают в выбор после правки
# /etc/vpnbot/backhaul.json и relay-rerender.sh (docs/second-exit.md).
#
# Повторный запуск на работающем плече: адаптер Reality перезапускается,
# только если его конфиг изменился, и не перезапускается, пока монитор держит
# людей на плече этого выхода (обход: FORCE=1). Плечи в backhaul.json должны
# называться <имя>-reality и <имя>-ssh, иначе эта защита их не узнает.
#
# Запуск: на RuVDS, от root.
#   ./add-exit-leg.sh /etc/backhaul/exit-<имя>.env
set -euo pipefail

PARAMS="${1:?укажите файл параметров плеча, например /etc/backhaul/exit-x2.env}"
[[ -r "$PARAMS" ]] || { echo "нет файла параметров: $PARAMS" >&2; exit 1; }
# shellcheck disable=SC1090
source "$PARAMS"

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[!]\033[0m %s\n' "$*"; }
die()  { echo "ОТКАЗ: $*" >&2; exit 1; }

for v in EXIT_NAME EXIT_IP EXIT_HOST_KEY LEG_PORT LEG_SNI LEG_UUID LEG_PUBLIC_KEY LEG_SHORT_ID \
         REALITY_SOCKS_PORT SSH_SOCKS_PORT; do
  [[ -n "${!v:-}" ]] || die "параметр $v не задан в $PARAMS"
done
[[ "$EXIT_NAME" =~ ^[a-z0-9]+$ ]] || die "EXIT_NAME — только строчные латинские буквы и цифры"
MT_REALITY_PORT="${REALITY_SOCKS_PORT_MTPROTO:-}"
MT_SSH_PORT="${SSH_SOCKS_PORT_MTPROTO:-}"
if [[ -n "$MT_REALITY_PORT" || -n "$MT_SSH_PORT" ]]; then
  [[ -n "$MT_REALITY_PORT" && -n "$MT_SSH_PORT" ]] \
    || die "REALITY_SOCKS_PORT_MTPROTO и SSH_SOCKS_PORT_MTPROTO задаются вместе"
fi
[[ "$(id -u)" == "0" ]] || die "запускать от root"

SB="${SINGBOX_RELAY_BIN:-/usr/local/bin/sing-box}"
RELAY_DIR="${SINGBOX_RELAY_DIR:-/etc/sing-box-relay}"
SSH_USER="${SSH_USER:-backhaul}"
SSH_KEY="${SSH_KEY_PATH:-/etc/backhaul/bh_ed25519}"
KNOWN_HOSTS=/etc/backhaul/known_hosts
BACKEND_HOST="${BACKEND_HOST:-10.9.0.1}"
PROBE_PORT="${PROBE_PORT:-18080}"
[[ -x "$SB" ]] || die "нет $SB"
[[ -r "$SSH_KEY" ]] || die "нет ключа SSH-плеча $SSH_KEY"

REALITY_UNIT="sing-box-bh-${EXIT_NAME}.service"
FSSH_UNIT="backhaul-fssh-${EXIT_NAME}@vless.service"
FSSH_MT_UNIT="backhaul-fssh-${EXIT_NAME}@mtproto.service"

# Занятый порт: чужому процессу не мешаем, свою службу при повторном запуске узнаём.
port_free_or_ours() {
  local port="$1" unit="$2" pids pid
  pids=$(ss -tlnpH "sport = :${port}" 2>/dev/null | grep -oE 'pid=[0-9]+' | cut -d= -f2 | sort -u || true)
  for pid in $pids; do
    [[ "$(systemctl show -p MainPID --value "$unit" 2>/dev/null)" == "$pid" ]] && continue
    die "порт ${port} занят процессом pid=${pid}: выберите другой в $PARAMS"
  done
}
port_free_or_ours "$REALITY_SOCKS_PORT" "$REALITY_UNIT"
port_free_or_ours "$SSH_SOCKS_PORT" "$FSSH_UNIT"
if [[ -n "$MT_REALITY_PORT" ]]; then
  port_free_or_ours "$MT_REALITY_PORT" "$REALITY_UNIT"
  port_free_or_ours "$MT_SSH_PORT" "$FSSH_MT_UNIT"
fi

# ───────────────────── Reality-плечо ─────────────────────
LEG_CONF="${RELAY_DIR}/leg-${EXIT_NAME}.json"
log "адаптер Reality-плеча: 127.0.0.1:${REALITY_SOCKS_PORT} → ${EXIT_NAME}"
INBOUNDS="    { \"type\": \"socks\", \"tag\": \"sk-vless\", \"listen\": \"127.0.0.1\", \"listen_port\": ${REALITY_SOCKS_PORT} }"
if [[ -n "$MT_REALITY_PORT" ]]; then
  log "  и для MTProto: 127.0.0.1:${MT_REALITY_PORT}"
  INBOUNDS="${INBOUNDS},
    { \"type\": \"socks\", \"tag\": \"sk-mtproto\", \"listen\": \"127.0.0.1\", \"listen_port\": ${MT_REALITY_PORT} }"
fi
( umask 077
  cat > "${LEG_CONF}.new" <<JSON
{
  "log": { "level": "warn" },
  "inbounds": [
${INBOUNDS}
  ],
  "outbounds": [
    {
      "type": "vless",
      "tag": "to-${EXIT_NAME}-reality",
      "server": "${EXIT_IP}",
      "server_port": ${LEG_PORT},
      "uuid": "${LEG_UUID}",
      "tls": {
        "enabled": true,
        "server_name": "${LEG_SNI}",
        "utls": { "enabled": true, "fingerprint": "chrome" },
        "reality": { "enabled": true, "public_key": "${LEG_PUBLIC_KEY}", "short_id": "${LEG_SHORT_ID}" }
      },
      "multiplex": { "enabled": true, "max_streams": 8, "padding": true }
    }
  ]
}
JSON
)
"$SB" check -c "${LEG_CONF}.new" || { rm -f "${LEG_CONF}.new"; die "конфиг плеча не прошёл sing-box check"; }
LEG_CHANGED=1
cmp -s "${LEG_CONF}.new" "$LEG_CONF" 2>/dev/null && LEG_CHANGED=0
# Перезапуск адаптера рвёт соединения, которые сейчас идут через этот выход.
if [[ "$LEG_CHANGED" == "1" && -e "$LEG_CONF" && "${FORCE:-0}" != "1" ]] \
   && grep -qE "\"active\": *\"${EXIT_NAME}-" /var/lib/vpnbot/backhaul-state.json 2>/dev/null; then
  rm -f "${LEG_CONF}.new"
  die "монитор сейчас держит людей на плече выхода ${EXIT_NAME}: перезапуск адаптера их оборвёт. Дождитесь возврата на основной выход или запустите с FORCE=1"
fi
mv -f "${LEG_CONF}.new" "$LEG_CONF"
cat > "/etc/systemd/system/${REALITY_UNIT}" <<UNIT
[Unit]
Description=sing-box: адаптер Reality-плеча до выхода ${EXIT_NAME} (не управляется vpnbot)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=${SB} run -c ${LEG_CONF}
Restart=on-failure
RestartSec=5
LimitNOFILE=infinity

[Install]
WantedBy=multi-user.target
UNIT

# ───────────────────── SSH-плечо ─────────────────────
# Ключ хоста закрепляется: плечо несёт трафик людей, чужому серверу на этом
# адресе его отдавать нельзя.
log "адаптер SSH-плеча: 127.0.0.1:${SSH_SOCKS_PORT} → ${EXIT_NAME}"
touch "$KNOWN_HOSTS"; chmod 600 "$KNOWN_HOSTS"
if ! grep -qF "${EXIT_IP} ${EXIT_HOST_KEY}" "$KNOWN_HOSTS"; then
  printf '%s %s\n' "$EXIT_IP" "$EXIT_HOST_KEY" >> "$KNOWN_HOSTS"
fi
( umask 077; echo "SOCKS_PORT=${SSH_SOCKS_PORT}" > "/etc/backhaul/fssh-${EXIT_NAME}-vless.env" )
if [[ -n "$MT_SSH_PORT" ]]; then
  log "  и для MTProto: 127.0.0.1:${MT_SSH_PORT}"
  ( umask 077; echo "SOCKS_PORT=${MT_SSH_PORT}" > "/etc/backhaul/fssh-${EXIT_NAME}-mtproto.env" )
fi
cat > "/etc/systemd/system/backhaul-fssh-${EXIT_NAME}@.service" <<UNIT
[Unit]
Description=backhaul: SSH-плечо RuVDS → выход ${EXIT_NAME} для класса %i
After=network-online.target
Wants=network-online.target
StartLimitIntervalSec=0

[Service]
Type=simple
EnvironmentFile=/etc/backhaul/fssh-${EXIT_NAME}-%i.env
ExecStart=/usr/bin/ssh -NT \\
  -o ExitOnForwardFailure=yes \\
  -o ServerAliveInterval=15 \\
  -o ServerAliveCountMax=3 \\
  -o TCPKeepAlive=yes \\
  -o StrictHostKeyChecking=yes \\
  -o UserKnownHostsFile=${KNOWN_HOSTS} \\
  -o IdentitiesOnly=yes \\
  -o BatchMode=yes \\
  -o ConnectTimeout=10 \\
  -o ForwardAgent=no \\
  -o ForwardX11=no \\
  -o RequestTTY=no \\
  -o ControlMaster=no \\
  -o ControlPath=none \\
  -i ${SSH_KEY} \\
  -p ${EXIT_SSH_PORT:-22} \\
  -D 127.0.0.1:\${SOCKS_PORT} \\
  ${SSH_USER}@${EXIT_IP}
Restart=always
RestartSec=10
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
ReadOnlyPaths=/etc/backhaul
CapabilityBoundingSet=
AmbientCapabilities=

[Install]
WantedBy=multi-user.target
UNIT

systemctl daemon-reload
systemctl enable "$REALITY_UNIT" >/dev/null
if [[ "$LEG_CHANGED" == "1" ]] || ! systemctl is-active --quiet "$REALITY_UNIT"; then
  systemctl restart "$REALITY_UNIT"
fi
# Работающее SSH-плечо не перезапускается: enable --now только запускает новое.
systemctl enable --now "$FSSH_UNIT" >/dev/null
if [[ -n "$MT_SSH_PORT" ]]; then
  systemctl enable --now "$FSSH_MT_UNIT" >/dev/null
fi

# ───────────────────── проверка ─────────────────────
# Тот же путь, которым ходит монитор: через SOCKS плеча до пробника выхода.
sleep 3
FAIL=0
PAIRS=("Reality:${REALITY_SOCKS_PORT}" "SSH:${SSH_SOCKS_PORT}")
if [[ -n "$MT_REALITY_PORT" ]]; then
  PAIRS+=("Reality-MTProto:${MT_REALITY_PORT}" "SSH-MTProto:${MT_SSH_PORT}")
fi
for pair in "${PAIRS[@]}"; do
  name="${pair%%:*}"; port="${pair##*:}"
  if curl -fsS --max-time 10 --socks5 "127.0.0.1:${port}" \
       "http://${BACKEND_HOST}:${PROBE_PORT}/healthz" >/dev/null 2>&1; then
    log "ok: плечо ${name} доходит до пробника выхода ${EXIT_NAME}"
  else
    warn "НЕ ПРОШЛО: плечо ${name} (SOCKS 127.0.0.1:${port}) не доходит до пробника"
    FAIL=1
  fi
done
[[ "$FAIL" == "0" ]] || die "плечи не готовы — в /etc/vpnbot/backhaul.json их не добавлять"

cat <<NEXT

Плечи работают, но в выбор ещё не попали. Дальше (docs/second-exit.md):
  1. добавить в /etc/vpnbot/backhaul.json плечи с socks_port ${REALITY_SOCKS_PORT} и ${SSH_SOCKS_PORT}
     (для MTProto — socks_port.mtproto ${MT_REALITY_PORT:-не задан} и ${MT_SSH_PORT:-не задан});
  2. ./relay-rerender.sh — соберёт конфиг relay и сверит его с работающим;
  3. перезапуск relay и монитора — только по слову владельца: рвёт соединения на секунду.
NEXT
