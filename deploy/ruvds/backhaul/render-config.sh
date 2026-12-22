#!/usr/bin/env bash
# Генерация /etc/vpnbot/backhaul.json и /etc/sing-box-relay/config.json.
#
# Один источник правды для install.sh и promote.sh: конфиг собирается ровно
# одним кодом.
#
#   ./render-config.sh params.env            # единственный режим
#
# Relay ВСЕГДА слушает смещённые порты (порт + STAGING_PORT_OFFSET). Режима
# «боевые порты» больше нет — см. отказ ниже.
set -euo pipefail

PARAMS="${1:-/etc/backhaul/params.env}"
[[ -r "$PARAMS" ]] || { echo "нет файла параметров: $PARAMS" >&2; exit 1; }
# shellcheck disable=SC1090
source "$PARAMS"

# Списки могут быть пустыми (RELAY_MTPROTO_PORTS сейчас пуст намеренно —
# 9443 в первую волну не входит). Нормализуем, чтобы set -u не ронял скрипт.
RELAY_VLESS_PORTS="${RELAY_VLESS_PORTS:-}"
RELAY_MTPROTO_PORTS="${RELAY_MTPROTO_PORTS:-}"
# Хвостовой слэш в каталоге сломал бы самоопознание relay ниже.
RELAY_DIR="${SINGBOX_RELAY_DIR:-/etc/sing-box-relay}"
RELAY_DIR="${RELAY_DIR%/}"

# MODE=production убран намеренно, а не забыт.
#
# Замысел был такой: relay обкатывается на смещённых портах, потом
# перегенерируется на боевые и занимает их. Проверка на машине 23.08.2026
# показала, что занять их нельзя: боевые 2053-2058 уже слушает основной
# sing-box RuVDS (pid 702, управляется vpnbot), и сейчас это скрыто только тем,
# что DNAT в prerouting перехватывает пакет раньше локального сокета.
# Освободить порты значило бы перенастраивать инстанс, который обслуживает
# профили с русским выходом.
#
# Поэтому смещённые порты стали ШТАТНЫМИ и постоянными, а боевой порт
# заводится на relay правилом `nft ... redirect to :<порт+30000>` (promote.sh).
# Собрать конфиг с боевыми портами сегодня означает получить sing-box, который
# не стартует целиком: один занятый listen-порт кладёт ВЕСЬ relay.
MODE="${MODE:-staging}"
if [[ "$MODE" != "staging" ]]; then
  echo "ОТКАЗ: MODE=${MODE} больше не поддерживается." >&2
  echo "  Relay постоянно живёт на смещённых портах (порт + ${STAGING_PORT_OFFSET:-30000})," >&2
  echo "  боевой порт заводится на него правилом nft redirect — это делает promote.sh." >&2
  echo "  Запускайте без MODE:  ./render-config.sh ${PARAMS}" >&2
  echo "  Схема целиком: docs/backhaul-triple.md, раздел «Как боевой порт попадает на relay»." >&2
  exit 1
fi
# Этот скрипт собирает backhaul.json с нуля из params.env — для первой
# установки. На работающем узле backhaul.json дополняют руками (порты с другим
# соответствием, SOCKS-вход Xray, плечи до второго выхода), и сборка с нуля всё
# это стёрла бы вместе с профилями людей. Пересборка relay на работающем узле —
# relay-rerender.sh.
if [[ -e /etc/vpnbot/backhaul.json && "${RENDER_FROM_PARAMS:-}" != "overwrite" ]]; then
  echo "ОТКАЗ: /etc/vpnbot/backhaul.json уже есть." >&2
  echo "  Пересобрать relay из него: ./relay-rerender.sh" >&2
  echo "  Собрать backhaul.json заново из params.env (сотрёт ручные правки):" >&2
  echo "    RENDER_FROM_PARAMS=overwrite ./render-config.sh ${PARAMS}" >&2
  exit 1
fi
mkdir -p /etc/vpnbot "${RELAY_DIR}" /var/lib/vpnbot

# ─────────────────────── защита прямых профилей ───────────────────────
# DE-VK (4443), DE-Yandex (8444), DE-Sber (8447) ходят напрямую в Hetzner мимо
# RuVDS. На 02.08.2026 это единственные работающие профили. Завести их на relay
# значит подчинить единственный живой путь состоянию RuVDS — то есть ровно
# то, чего делать нельзя. Проверка жёсткая: правка списка портов не должна
# уметь сломать это по невнимательности.
PROTECTED_DIRECT_PORTS="${PROTECTED_DIRECT_PORTS:-4443 8444 8447}"
for prot in $PROTECTED_DIRECT_PORTS; do
  for p in ${RELAY_VLESS_PORTS} ${RELAY_MTPROTO_PORTS}; do
    if [[ "$p" == "$prot" ]]; then
      echo "ОТКАЗ: порт $prot попал в список relay." >&2
      echo "  Это прямой профиль клиент→Hetzner в обход RuVDS, он должен остаться нетронутым." >&2
      echo "  Уберите $prot из RELAY_VLESS_PORTS/RELAY_MTPROTO_PORTS в params.env." >&2
      exit 1
    fi
  done
done

# ─────────────────── порты с русским выходом ───────────────────
# RU (2059), RU-TCP (2060), RU-STLS (8446) обслуживаются локальным sing-box на
# RuVDS и выходят в интернет с русского адреса — в этом весь их смысл. Relay
# отправляет всё на Hetzner, то есть превратил бы их в немецкие.
RU_DIRECT_EXIT_PORTS="${RU_DIRECT_EXIT_PORTS:-2059 2060 8446}"
for ru in $RU_DIRECT_EXIT_PORTS; do
  for p in ${RELAY_VLESS_PORTS} ${RELAY_MTPROTO_PORTS}; do
    if [[ "$p" == "$ru" ]]; then
      echo "ОТКАЗ: порт $ru попал в список relay." >&2
      echo "  Это профиль с выходом с РУССКОГО адреса; relay уведёт его в Hetzner." >&2
      echo "  Уберите $ru из RELAY_VLESS_PORTS/RELAY_MTPROTO_PORTS в params.env." >&2
      exit 1
    fi
  done
done

# ─────────────────── порты, занятые чужим процессом ───────────────────
# sing-box не поднимется, если хоть один listen-порт занят. Отказ одного порта
# кладёт ВЕСЬ relay, поэтому проверяем до генерации, а не после рестарта.
# Пример: 443 держит nginx (ssl_preread по SNI).
#
# «Свой» — это ИМЕННО relay, а не любой процесс с именем sing-box: на хосте
# одновременно живут другие инстансы sing-box (основной vpnbot-конфиг,
# MTProto-туннели) — у них то же имя в `ss`, но self они не являются, и если
# бы они держали порт из списка relay, это была бы ровно та коллизия, которую
# проверка обязана поймать. По имени процесса их не отличить, поэтому self
# определяем по pid → cmdline: относится ли команда, которой запущен процесс,
# к SINGBOX_RELAY_DIR (каталогу конфига relay). Если /proc/<pid>/cmdline
# нечитаем (процесс исчез между вызовом ss и проверкой) — считаем «не свой»
# и отказываем: закрываемся по умолчанию в сторону безопасности, а не молча
# пропускаем неизвестный процесс.
for p in ${RELAY_VLESS_PORTS} ${RELAY_MTPROTO_PORTS}; do
  # Relay всегда на смещённом порту: боевой занят основным sing-box.
  listen_port=$(( p + STAGING_PORT_OFFSET ))
  # ss может вернуть несколько строк-держателей на порт (IPv4/IPv6, SO_REUSEPORT) —
  # вытаскиваем ВСЕ pid= из всего вывода, а не только с одной строки/поля.
  holder_pids=$(ss -tlnp "sport = :${listen_port}" 2>/dev/null \
    | grep -oE 'pid=[0-9]+' | cut -d= -f2 | sort -u || true)
  for pid in $holder_pids; do
    cmdline=""
    [[ -r "/proc/${pid}/cmdline" ]] && cmdline=$(tr '\0' ' ' < "/proc/${pid}/cmdline" 2>/dev/null || true)
    # Границы пути обязательны: без них "/etc/sing-box-relay" совпал бы префиксом
    # и с "/etc/sing-box-relay2", и с "/etc/sing-box-relay-staging" — та же
    # ложноотрицательная дыра, что была с именем процесса, просто на уровне
    # каталога. install.sh поднимает relay юнитом
    # `ExecStart=${SB_BIN} run -c ${SINGBOX_RELAY_DIR}/config.json`, поэтому
    # ищем именно "-c <каталог>/" — привязка к реальному флагу запуска плюс
    # слэш сразу после каталога закрывают и префиксную, и произвольную коллизию.
    if [[ -n "$cmdline" && "$cmdline" == *"-c ${RELAY_DIR}/"* ]]; then
      continue  # это сам relay — не считается чужим занятием порта
    fi
    if [[ -z "$cmdline" ]]; then
      echo "ОТКАЗ: порт $listen_port занят процессом pid=$pid, но /proc/$pid/cmdline не прочитать (процесс исчез между ss и проверкой) — закрываемся по умолчанию в сторону отказа." >&2
    else
      echo "ОТКАЗ: порт $listen_port уже занят чужим процессом pid=$pid: $cmdline" >&2
    fi
    echo "  sing-box не забиндит его и не поднимется — упадут ВСЕ relay-порты." >&2
    echo "  Речь о СМЕЩЁННОМ порту ${listen_port} (боевой ${p} + ${STAGING_PORT_OFFSET})." >&2
    echo "  Боевой порт ${p} освобождать НЕ нужно и нельзя: relay на него не садится," >&2
    echo "  трафик приводит правило nft redirect (promote.sh)." >&2
    echo "  Освободите ${listen_port} либо уберите ${p} из RELAY_*_PORTS." >&2
    exit 1
  done
done

# Плечо существует ровно тогда, когда существует его физическая опора:
# primary — израильский узел, secondary — ВМ в Yandex Cloud. Выключенное
# плечо не попадает ни в конфиг sing-box, ни в опрос монитора.
[[ "${PRIMARY_ENABLED:-false}"   == "true" ]] && PRIMARY_DISABLED_JSON=false   || PRIMARY_DISABLED_JSON=true
[[ "${SECONDARY_ENABLED:-false}" == "true" ]] && SECONDARY_DISABLED_JSON=false || SECONDARY_DISABLED_JSON=true

if [[ "$PRIMARY_DISABLED_JSON" == "true" && "$SECONDARY_DISABLED_JSON" == "true" ]]; then
  echo "внимание: включён только emergency — резерва нет, это стартовая конфигурация" >&2
fi

PRIMARY_DISABLED_JSON="$PRIMARY_DISABLED_JSON" \
SECONDARY_DISABLED_JSON="$SECONDARY_DISABLED_JSON" \
STAGING_PORT_OFFSET="$STAGING_PORT_OFFSET" \
RELAY_VLESS_PORTS="$RELAY_VLESS_PORTS" RELAY_MTPROTO_PORTS="$RELAY_MTPROTO_PORTS" \
BACKEND_HOST="$BACKEND_HOST" \
FRP_SOCKS_VLESS_PORT="$FRP_SOCKS_VLESS_PORT" FRP_SOCKS_MTPROTO_PORT="$FRP_SOCKS_MTPROTO_PORT" \
SECONDARY_SOCKS_VLESS_PORT="$SECONDARY_SOCKS_VLESS_PORT" SECONDARY_SOCKS_MTPROTO_PORT="$SECONDARY_SOCKS_MTPROTO_PORT" \
EMERGENCY_SOCKS_VLESS_PORT="$EMERGENCY_SOCKS_VLESS_PORT" EMERGENCY_SOCKS_MTPROTO_PORT="$EMERGENCY_SOCKS_MTPROTO_PORT" \
CLASH_API_LISTEN="$CLASH_API_LISTEN" CLASH_API_SECRET="$CLASH_API_SECRET" \
PROBE_LISTEN="$PROBE_LISTEN" PROBE_DOWNLOAD_BYTES="$PROBE_DOWNLOAD_BYTES" \
PROBE_UPLOAD_BYTES="$PROBE_UPLOAD_BYTES" PROBE_TIMEOUT_SEC="$PROBE_TIMEOUT_SEC" \
PROBE_STALL_SEC="$PROBE_STALL_SEC" PROBE_MIN_BPS="$PROBE_MIN_BPS" \
PROBE_INTERVAL_SEC="$PROBE_INTERVAL_SEC" PROBE_FAIL_THRESHOLD="$PROBE_FAIL_THRESHOLD" \
PROBE_RECOVER_THRESHOLD="$PROBE_RECOVER_THRESHOLD" PROBE_HOLD_DOWN_SEC="$PROBE_HOLD_DOWN_SEC" \
PROBE_STABLE_BEFORE_RETURN_SEC="$PROBE_STABLE_BEFORE_RETURN_SEC" \
SINGBOX_RELAY_DIR="${RELAY_DIR}" \
python3 <<'PY'
import json, os

env = os.environ
offset = int(env["STAGING_PORT_OFFSET"])

def entries(ports, cls):
    out = []
    for p in (int(x) for x in ports.split()):
        # Смещение безусловно: боевой порт занят основным sing-box RuVDS,
        # relay живёт на порт+offset постоянно (см. отказ на MODE выше).
        listen = p + offset
        out.append({
            "tag": f"in-{cls}-{listen}",
            "class": cls,
            "listen_port": listen,
            # Backend — тот же номер порта на Hetzner. Основной sing-box и telemt
            # там уже слушают на всех адресах, значит и на адресе wg1. Дублировать
            # inbound'ы с теми же ключами Reality не нужно и рискованно.
            "target_port": p,
            "comment": f"relay {cls} {p} (боевой {p} → redirect → :{listen})",
        })
    return out

ports = entries(env["RELAY_VLESS_PORTS"], "vless") + \
        entries(env["RELAY_MTPROTO_PORTS"], "mtproto")

cfg = {
    "relay_listen": "0.0.0.0",
    "backend_host": env["BACKEND_HOST"],
    "tiers": [
        {"name": "primary", "rank": 1,
         "disabled": env["PRIMARY_DISABLED_JSON"] == "true",
         "socks_port": {"vless": int(env["FRP_SOCKS_VLESS_PORT"]),
                        "mtproto": int(env["FRP_SOCKS_MTPROTO_PORT"])},
         "extra": {"transport": "frp/TLS <- IL residential -> wg1 -> Hetzner"}},
        {"name": "secondary", "rank": 2,
         "disabled": env["SECONDARY_DISABLED_JSON"] == "true",
         "socks_port": {"vless": int(env["SECONDARY_SOCKS_VLESS_PORT"]),
                        "mtproto": int(env["SECONDARY_SOCKS_MTPROTO_PORT"])},
         "extra": {"transport": "vless+ws+tls -> Yandex Cloud -> Hetzner"}},
        {"name": "emergency", "rank": 3,
         "socks_port": {"vless": int(env["EMERGENCY_SOCKS_VLESS_PORT"]),
                        "mtproto": int(env["EMERGENCY_SOCKS_MTPROTO_PORT"])},
         "extra": {"transport": "ssh -D (инициирует RuVDS, выход на Hetzner)"}},
    ],
    "ports": ports,
    "clash_api": {"listen": env["CLASH_API_LISTEN"], "secret": env["CLASH_API_SECRET"]},
    "probe": {
        "base_url": "http://" + env["PROBE_LISTEN"],
        "download_bytes": int(env["PROBE_DOWNLOAD_BYTES"]),
        "upload_bytes": int(env["PROBE_UPLOAD_BYTES"]),
        "timeout_sec": int(env["PROBE_TIMEOUT_SEC"]),
        "stall_sec": int(env["PROBE_STALL_SEC"]),
        "min_bytes_per_sec": int(env["PROBE_MIN_BPS"]),
        "check_remote_dns": False,
        "dns_probe_host": "",
    },
    "monitor": {
        "interval_sec": int(env["PROBE_INTERVAL_SEC"]),
        "fail_threshold": int(env["PROBE_FAIL_THRESHOLD"]),
        "recover_threshold": int(env["PROBE_RECOVER_THRESHOLD"]),
        "hold_down_sec": int(env["PROBE_HOLD_DOWN_SEC"]),
        "stable_before_return_sec": int(env["PROBE_STABLE_BEFORE_RETURN_SEC"]),
    },
    "state_path": "/var/lib/vpnbot/backhaul-state.json",
    "log_path": "/var/log/backhaul-monitor.jsonl",
    "relay_config_path": env["SINGBOX_RELAY_DIR"] + "/config.json",
}

with open("/etc/vpnbot/backhaul.json", "w") as f:
    json.dump(cfg, f, indent=2, ensure_ascii=False)
    f.write("\n")
active = [t["name"] for t in cfg["tiers"] if not t.get("disabled")]
print(f"backhaul.json: портов={len(ports)} (relay слушает порт+{offset}), "
      f"активные плечи: {', '.join(active)}")
PY

chmod 600 /etc/vpnbot/backhaul.json

/usr/local/bin/backhaul-monitor -config /etc/vpnbot/backhaul.json -render-relay \
  > "${RELAY_DIR}/config.json"
chmod 600 "${RELAY_DIR}/config.json"

# Требование: после изменений обязательно sing-box check.
"${SINGBOX_RELAY_BIN:-/usr/local/bin/sing-box}" check \
  -c "${RELAY_DIR}/config.json"
echo "sing-box check: OK"
