#!/usr/bin/env bash
# Установка роли «выход» на новый сервер (второй, третий… выход).
#
# Выход — копия того, что делает Hetzner для людей: sing-box с конфигом от
# vpnbot, приём плеч с RuVDS и пробник для монитора. Внутренний адрес тот же,
# что на Hetzner (BACKEND_HOST), поэтому relay на RuVDS и вход на Xray не
# меняются: какой выход ответит, решает выбранное плечо.
#
# Что делает (идемпотентно, чужого не трогает):
#   0. BBR для исходящего TCP;
#   1. адрес BACKEND_HOST на dummy-интерфейсе;
#   2. sing-box.service с пустым конфигом — настоящий пришлёт vpnbot;
#   3. backhaul-probe на BACKEND_HOST:PROBE_PORT;
#   4. sing-box-bh-reality — приём Reality-плеча, выпускает только на свой sing-box;
#   5. пользователь SSH-плеча с PermitOpen строго на свой sing-box;
#   6. ключ vpnbot для root, только с адресов управляющего сервера;
#   7. nft: порты sing-box закрыты снаружи;
#   8. telemt и telemt-alt для MTProto — только если задан TELEMT_PORTS.
#
# До запуска положить на сервер два бинарника с Hetzner (сборка sing-box там
# без метки версии, качать «такой же» неоткуда):
#   scp root@<hetzner>:/usr/bin/sing-box            root@<выход>:/usr/local/bin/sing-box
#   scp root@<hetzner>:/usr/local/bin/backhaul-probe root@<выход>:/usr/local/bin/backhaul-probe
# Для MTProto (TELEMT_PORTS) — ещё telemt той же версии; после копирования
# сверить sha256sum на обоих серверах:
#   scp root@<hetzner>:/bin/telemt                   root@<выход>:/bin/telemt
#
# Запуск: на выходе, от root.
#   ./install.sh /etc/backhaul-exit/params.env
set -euo pipefail

PARAMS="${1:-/etc/backhaul-exit/params.env}"
[[ -r "$PARAMS" ]] || { echo "нет файла параметров: $PARAMS" >&2; exit 1; }
# shellcheck disable=SC1090
source "$PARAMS"

log()  { printf '\033[1;34m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[!]\033[0m %s\n' "$*"; }
die()  { echo "ОТКАЗ: $*" >&2; exit 1; }

require() {
  local v="$1"
  [[ -n "${!v:-}" ]] || die "параметр $v не задан в $PARAMS"
}
for v in BACKEND_HOST PROBE_PORT LEG_PORT LEG_SNI BACKEND_PORTS XRAY_HOP_PORT \
         SSH_USER RUVDS_TUNNEL_PUBKEY VPNBOT_PUBKEY VPNBOT_FROM; do
  require "$v"
done

[[ "$(id -u)" == "0" ]] || die "запускать от root"
SB=/usr/local/bin/sing-box
PROBE=/usr/local/bin/backhaul-probe
[[ -x "$SB" ]]    || die "нет $SB — скопируйте бинарник с Hetzner (см. начало скрипта)"
[[ -x "$PROBE" ]] || die "нет $PROBE — скопируйте бинарник с Hetzner (см. начало скрипта)"
command -v nft >/dev/null || { log "ставим nftables"; apt-get update -qq && apt-get install -y -qq nftables; }

STATE=/etc/backhaul-exit
install -d -m 0700 "$STATE"

# MTProto: порты telemt на loopback выхода. Пусто — выход MTProto не обслуживает,
# и скрипт делает то же, что делал до появления этого параметра.
TELEMT=/bin/telemt
TELEMT_PORTS="$(tr -s ' ' <<<"${TELEMT_PORTS:-}" | sed 's/^ //; s/ $//')"
for p in ${TELEMT_PORTS}; do
  [[ "$p" =~ ^[0-9]+$ ]] || die "TELEMT_PORTS: «$p» — не номер порта"
done
if [[ -n "$TELEMT_PORTS" ]]; then
  [[ -x "$TELEMT" ]] || die "нет $TELEMT — скопируйте бинарник с основного выхода и сверьте sha256sum (см. начало скрипта)"
fi
# Что плечам можно открывать на loopback: вход Xray и telemt.
LOOP_PORTSET="$(tr -s ' ' <<<"${XRAY_HOP_PORT} ${TELEMT_PORTS}" | sed 's/^ //; s/ $//; s/ /, /g')"

# ───────────────────── 0. BBR ─────────────────────
# Выход отдаёт людям трафик через границу, где есть потери. На cubic тот же
# сервер давал 8 МБ/с против 45–60 МБ/с у выхода с BBR (замер 22.12.2026).
# Действует на новые соединения, работающие не рвёт.
log "BBR для исходящего трафика"
cat > /etc/sysctl.d/99-vpnbot-bbr.conf <<'EOF'
# Откат: удалить файл и выполнить sysctl -w net.ipv4.tcp_congestion_control=cubic
net.core.default_qdisc=fq
net.ipv4.tcp_congestion_control=bbr
EOF
sysctl -q -p /etc/sysctl.d/99-vpnbot-bbr.conf || warn "BBR не включился — проверьте ядро (modprobe tcp_bbr)"

# ───────────────────── 1. внутренний адрес ─────────────────────
# Отдельный юнит, а не netplan/ifupdown: у разных хостеров сеть настроена
# по-разному, а `ip` есть везде.
log "адрес ${BACKEND_HOST} на bh0"
cat > /etc/systemd/system/backhaul-addr.service <<EOF
[Unit]
Description=backhaul: внутренний адрес выхода ${BACKEND_HOST}
Before=sing-box.service backhaul-probe.service sing-box-bh-reality.service
After=network-pre.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/sh -c 'ip link show bh0 >/dev/null 2>&1 || ip link add bh0 type dummy; ip addr replace ${BACKEND_HOST}/32 dev bh0; ip link set bh0 up'
ExecStop=/bin/sh -c 'ip link del bh0 2>/dev/null || true'

[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
if ip -o addr show | grep -v ' bh0 ' | grep -q " ${BACKEND_HOST}/"; then
  warn "${BACKEND_HOST} уже есть на другом интерфейсе — bh0 не поднимаем"
else
  systemctl enable --now backhaul-addr.service >/dev/null
fi

# ───────────────────── 2. sing-box для людей ─────────────────────
# Тот же юнит и те же пути, что vpnbot ждёт на RuVDS (service/singboxruvds.go):
# конфиг он кладёт в /etc/sing-box/config.json и делает systemctl reload.
log "sing-box.service (конфиг пришлёт vpnbot)"
install -d -m 0700 /etc/sing-box
if [[ ! -s /etc/sing-box/config.json ]]; then
  ( umask 077
    echo '{"log":{"level":"warn"},"outbounds":[{"type":"direct","tag":"direct"}]}' > /etc/sing-box/config.json )
fi
cat > /etc/systemd/system/sing-box.service <<EOF
[Unit]
Description=sing-box service (managed by vpnbot)
After=network-online.target nss-lookup.target backhaul-addr.service
Wants=network-online.target

[Service]
Type=simple
ExecStart=${SB} run -c /etc/sing-box/config.json
ExecReload=/bin/kill -HUP \$MAINPID
Restart=on-failure
RestartSec=5
LimitNOFILE=65536
AmbientCapabilities=CAP_NET_ADMIN CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
EOF

# ───────────────────── 3. пробник ─────────────────────
log "backhaul-probe → ${BACKEND_HOST}:${PROBE_PORT}"
cat > /etc/systemd/system/backhaul-probe.service <<EOF
[Unit]
Description=backhaul probe endpoint (измерение плеч с RuVDS)
After=network-online.target backhaul-addr.service
Wants=network-online.target

[Service]
Type=simple
ExecStart=${PROBE} -listen ${BACKEND_HOST}:${PROBE_PORT}
Restart=always
RestartSec=3
DynamicUser=yes
NoNewPrivileges=yes
PrivateTmp=yes
ProtectSystem=strict
ProtectHome=yes
RestrictAddressFamilies=AF_INET AF_INET6
CapabilityBoundingSet=
AmbientCapabilities=

[Install]
WantedBy=multi-user.target
EOF

# ───────────────────── 4. приём Reality-плеча ─────────────────────
# Ключи плеча создаются один раз и переживают повторный запуск: иначе адаптер
# на RuVDS остался бы со старыми.
if [[ ! -s "$STATE/leg.env" ]]; then
  log "генерируем ключи Reality-плеча"
  KP="$("$SB" generate reality-keypair)"
  ( umask 077
    {
      echo "LEG_UUID=$("$SB" generate uuid)"
      echo "LEG_PRIVATE_KEY=$(awk '/PrivateKey/{print $2}' <<<"$KP")"
      echo "LEG_PUBLIC_KEY=$(awk '/PublicKey/{print $2}' <<<"$KP")"
      echo "LEG_SHORT_ID=$("$SB" generate rand --hex 8)"
    } > "$STATE/leg.env" )
fi
# shellcheck disable=SC1091
source "$STATE/leg.env"
for v in LEG_UUID LEG_PRIVATE_KEY LEG_PUBLIC_KEY LEG_SHORT_ID; do
  [[ -n "${!v:-}" ]] || die "$STATE/leg.env повреждён: пусто $v. Удалите файл и запустите снова (ключи плеча сменятся)."
done

# То, что нужно адаптеру плеча на RuVDS. Секреты: на экран не печатаем.
( umask 077
  cat > "$STATE/leg-client.env" <<EOF
LEG_PORT=${LEG_PORT}
LEG_SNI=${LEG_SNI}
LEG_UUID=${LEG_UUID}
LEG_PUBLIC_KEY=${LEG_PUBLIC_KEY}
LEG_SHORT_ID=${LEG_SHORT_ID}
EOF
)

log "sing-box-bh-reality → :${LEG_PORT}"
install -d -m 0700 /etc/sing-box-bh
( umask 077; : > /etc/sing-box-bh/reality.json.new )
# Правила обязательны. Без них владелец ключа плеча получает открытый прокси
# в интернет с адреса выхода, мимо запретов основного sing-box.
cat > /etc/sing-box-bh/reality.json.new <<EOF
{
  "log": { "level": "warn" },
  "inbounds": [
    {
      "type": "vless",
      "tag": "bh-reality-in",
      "listen": "0.0.0.0",
      "listen_port": ${LEG_PORT},
      "users": [ { "name": "bh", "uuid": "${LEG_UUID}" } ],
      "tls": {
        "enabled": true,
        "server_name": "${LEG_SNI}",
        "reality": {
          "enabled": true,
          "handshake": { "server": "${LEG_SNI}", "server_port": 443 },
          "private_key": "${LEG_PRIVATE_KEY}",
          "short_id": [ "${LEG_SHORT_ID}" ]
        }
      },
      "multiplex": { "enabled": true, "padding": true }
    }
  ],
  "outbounds": [ { "type": "direct", "tag": "direct" } ],
  "route": {
    "rules": [
      { "ip_cidr": [ "${BACKEND_HOST}/32" ], "outbound": "direct" },
      { "ip_cidr": [ "127.0.0.1/32" ], "port": [ ${LOOP_PORTSET} ], "outbound": "direct" },
      { "action": "reject" }
    ]
  }
}
EOF
"$SB" check -c /etc/sing-box-bh/reality.json.new || { rm -f /etc/sing-box-bh/reality.json.new; die "конфиг плеча не прошёл sing-box check"; }
LEG_CHANGED=1
cmp -s /etc/sing-box-bh/reality.json.new /etc/sing-box-bh/reality.json 2>/dev/null && LEG_CHANGED=0
mv -f /etc/sing-box-bh/reality.json.new /etc/sing-box-bh/reality.json
cat > /etc/systemd/system/sing-box-bh-reality.service <<EOF
[Unit]
Description=sing-box: приём Reality-плеча с RuVDS (не управляется vpnbot)
After=network-online.target backhaul-addr.service
Wants=network-online.target

[Service]
Type=simple
ExecStart=${SB} run -c /etc/sing-box-bh/reality.json
Restart=on-failure
RestartSec=5
LimitNOFILE=infinity

[Install]
WantedBy=multi-user.target
EOF

# ───────────────────── 5. SSH-плечо ─────────────────────
log "пользователь ${SSH_USER} для SSH-плеча"
if ! id -u "${SSH_USER}" >/dev/null 2>&1; then
  useradd --system --create-home --home-dir "/var/lib/${SSH_USER}" \
          --shell /usr/sbin/nologin "${SSH_USER}"
fi
install -d -m 0700 -o "${SSH_USER}" -g "${SSH_USER}" "/var/lib/${SSH_USER}/.ssh"
printf '%s\n' "${RUVDS_TUNNEL_PUBKEY}" > "/var/lib/${SSH_USER}/.ssh/authorized_keys"
chown "${SSH_USER}:${SSH_USER}" "/var/lib/${SSH_USER}/.ssh/authorized_keys"
chmod 600 "/var/lib/${SSH_USER}/.ssh/authorized_keys"

PERMIT="${BACKEND_HOST}:${PROBE_PORT} 127.0.0.1:${XRAY_HOP_PORT}"
for p in ${BACKEND_PORTS}; do
  PERMIT="${PERMIT} ${BACKEND_HOST}:${p}"
done
for p in ${TELEMT_PORTS}; do
  PERMIT="${PERMIT} 127.0.0.1:${p}"
done
install -d /etc/ssh/sshd_config.d
SSHD_DROPIN=/etc/ssh/sshd_config.d/60-backhaul.conf
[[ -e "$SSHD_DROPIN" ]] && cp -p "$SSHD_DROPIN" "$STATE/60-backhaul.conf.prev"
cat > "$SSHD_DROPIN" <<EOF
# Приём SSH-плеча с RuVDS. Ограничения только для ${SSH_USER};
# вход root по ключу этим файлом не затрагивается.
Match User ${SSH_USER}
    PubkeyAuthentication yes
    PasswordAuthentication no
    KbdInteractiveAuthentication no
    PermitTTY no
    X11Forwarding no
    AllowAgentForwarding no
    PermitTunnel no
    AllowTcpForwarding local
    GatewayPorts no
    PermitOpen ${PERMIT}
    ForceCommand /usr/sbin/nologin
    ClientAliveInterval 15
    ClientAliveCountMax 3
# Закрываем блок: файлы sshd_config.d, идущие по алфавиту после этого, должны
# остаться общими настройками, а не настройками ${SSH_USER}.
Match all
EOF
if ! sshd -t; then
  if [[ -e "$STATE/60-backhaul.conf.prev" ]]; then cp -p "$STATE/60-backhaul.conf.prev" "$SSHD_DROPIN"; else rm -f "$SSHD_DROPIN"; fi
  die "sshd -t отверг конфиг — правка отменена"
fi
systemctl reload ssh 2>/dev/null || systemctl reload sshd

# ───────────────────── 6. ключ vpnbot ─────────────────────
# from= привязывает ключ к адресам управляющего сервера: украденный ключ с
# другого адреса не сработает.
log "ключ vpnbot для root (только с ${VPNBOT_FROM})"
install -d -m 0700 /root/.ssh
touch /root/.ssh/authorized_keys
chmod 600 /root/.ssh/authorized_keys
VPNBOT_KEY_BODY="$(awk '{print $2}' <<<"${VPNBOT_PUBKEY}")"
[[ -n "$VPNBOT_KEY_BODY" ]] || die "VPNBOT_PUBKEY не похож на открытый ключ"
if ! grep -qF "$VPNBOT_KEY_BODY" /root/.ssh/authorized_keys; then
  printf 'from="%s" %s\n' "${VPNBOT_FROM}" "${VPNBOT_PUBKEY}" >> /root/.ssh/authorized_keys
fi

# ───────────────────── 7. порты sing-box закрыты снаружи ─────────────────────
# sing-box слушает на всех адресах, а люди приходят только через плечо, то есть
# с loopback. Открытый снаружи порт с SNI своего сайта связал бы адрес выхода с
# российским узлом для любого, кто сканирует сеть хостера. Своя таблица nft:
# от ufw и от того, включён ли он, не зависит.
log "nft: порты sing-box доступны только локально"
PORTSET="$(tr -s ' ' <<<"${BACKEND_PORTS}" | sed 's/^ //; s/ $//; s/ /, /g')"
cat > "$STATE/exit-guard.nft" <<EOF
table inet vpnbot_exit
delete table inet vpnbot_exit
table inet vpnbot_exit {
	chain input {
		type filter hook input priority -10; policy accept;
		iifname != "lo" tcp dport { ${PORTSET} } drop
		iifname != "lo" udp dport { ${PORTSET} } drop
	}
}
EOF
nft -c -f "$STATE/exit-guard.nft" || die "nft отверг правила"
cat > /etc/systemd/system/vpnbot-exit-guard.service <<EOF
[Unit]
Description=vpnbot: порты sing-box выхода закрыты снаружи
After=nftables.service
PartOf=nftables.service

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/usr/sbin/nft -f ${STATE}/exit-guard.nft
ExecStop=/usr/sbin/nft delete table inet vpnbot_exit

[Install]
WantedBy=multi-user.target nftables.service
EOF

if command -v ufw >/dev/null && ufw status | grep -q '^Status: active'; then
  ufw allow "${LEG_PORT}/tcp" comment 'backhaul: Reality-плечо с RuVDS' >/dev/null
  ufw allow 22/tcp >/dev/null
else
  warn "ufw не активен: вход на ${LEG_PORT}/tcp и 22/tcp зависит от фаервола хостера"
fi

# ───────────────────── 8. telemt (MTProto) ─────────────────────
# MTProto идёт через relay по тем же плечам, что VPN. На выходе его ждут два
# telemt: основной и второй (другое имя FakeTLS). Конфиги кладёт vpnbot и сам
# запускает юниты; без конфига юнит не стартует. Слушают только loopback.
if [[ -n "$TELEMT_PORTS" ]]; then
  log "telemt и telemt-alt (конфиги пришлёт vpnbot)"
  id -u telemt >/dev/null 2>&1 || useradd --system --no-create-home --shell /usr/sbin/nologin telemt
  for name in telemt telemt-alt; do
    install -d -m 0750 -o root -g telemt "/etc/${name}"
    install -d -m 0755 -o telemt -g telemt "/opt/${name}"
    cat > "/etc/systemd/system/${name}.service" <<EOF
[Unit]
Description=Telemt MTProto на выходе (${name}; конфиг от vpnbot)
After=network-online.target
Wants=network-online.target
ConditionPathExists=/etc/${name}/telemt.toml

[Service]
Type=simple
User=telemt
Group=telemt
WorkingDirectory=/opt/${name}
ExecStart=${TELEMT} /etc/${name}/telemt.toml
Restart=on-failure
LimitNOFILE=65536
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
EOF
  done
fi

# ───────────────────── запуск ─────────────────────
systemctl daemon-reload
if [[ -n "$TELEMT_PORTS" ]]; then
  systemctl enable telemt.service telemt-alt.service >/dev/null
fi
systemctl enable --now vpnbot-exit-guard.service >/dev/null
systemctl restart vpnbot-exit-guard.service
systemctl enable --now sing-box.service backhaul-probe.service >/dev/null
systemctl enable sing-box-bh-reality.service >/dev/null
if [[ "$LEG_CHANGED" == "1" ]] || ! systemctl is-active --quiet sing-box-bh-reality.service; then
  systemctl restart sing-box-bh-reality.service
fi

# ───────────────────── проверка ─────────────────────
sleep 1
FAIL=0
check() { if "$@" >/dev/null 2>&1; then log "ok: $DESC"; else warn "НЕ ПРОШЛО: $DESC"; FAIL=1; fi; }
DESC="пробник отвечает на ${BACKEND_HOST}:${PROBE_PORT}"
check curl -fsS --max-time 5 "http://${BACKEND_HOST}:${PROBE_PORT}/healthz"
DESC="sing-box работает"
check systemctl is-active --quiet sing-box.service
DESC="плечо слушает :${LEG_PORT}"
check bash -c "ss -tlnH 'sport = :${LEG_PORT}' | grep -q ."
DESC="страж портов загружен"
check nft list table inet vpnbot_exit
if [[ -n "${RUVDS_IP:-}" ]]; then
  # Reality на своём домене берёт сертификат с российского узла при каждом входе.
  DESC="до RuVDS ${RUVDS_IP}:443 есть связь (нужна профилям с SNI своего сайта)"
  check timeout 6 bash -c "</dev/tcp/${RUVDS_IP}/443"
fi

if [[ -n "$TELEMT_PORTS" ]]; then
  if [[ -e /etc/telemt/telemt.toml ]]; then
    DESC="telemt работает"
    check systemctl is-active --quiet telemt.service
    DESC="порты telemt (${TELEMT_PORTS}) слушают только loopback"
    check bash -c "! ss -tlnH | awk '{print \$4}' | grep -E ':(${TELEMT_PORTS// /|})\$' | grep -qv '^127\.0\.0\.1:'"
  else
    log "telemt ждёт конфиг: vpnbot пришлёт его при пересборке или при своём старте"
  fi
fi

log "ключ хоста для EXIT<n>_HOST_KEY и для SSH-плеча:"
awk '{print "    " $1 " " $2}' /etc/ssh/ssh_host_ed25519_key.pub
log "параметры адаптера плеча (секреты): ${STATE}/leg-client.env — перенести на RuVDS через scp"
[[ "$FAIL" == "0" ]] || die "часть проверок не прошла — выход не готов"
log "готово"
