#!/usr/bin/env bash
# Пересборка конфига relay из /etc/vpnbot/backhaul.json — единственного
# источника правды о портах, плечах и входе Xray.
#
# Скрипт собирает новый конфиг рядом, проверяет его и сверяет с работающим:
# если из работающего что-то пропало (порт, SOCKS-вход, плечо), замена не
# делается. Так правка backhaul.json не может молча отключить профиль.
#
# Службы НЕ перезапускает: перезапуск relay рвёт соединения людей и делается
# отдельно, по слову владельца.
#
#   ./relay-rerender.sh                 # собрать, сверить, заменить файл
#   ./relay-rerender.sh --allow-remove  # то же, но пропажу считать намеренной
set -euo pipefail

ALLOW_REMOVE=0
[[ "${1:-}" == "--allow-remove" ]] && ALLOW_REMOVE=1

BH_JSON="${BACKHAUL_JSON:-/etc/vpnbot/backhaul.json}"
MONITOR="${BACKHAUL_MONITOR_BIN:-/usr/local/bin/backhaul-monitor}"
SB="${SINGBOX_RELAY_BIN:-/usr/local/bin/sing-box}"
[[ -r "$BH_JSON" ]] || { echo "нет $BH_JSON" >&2; exit 1; }

LIVE="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("relay_config_path") or "/etc/sing-box-relay/config.json")' "$BH_JSON")"
NEW="${LIVE}.new"

"$MONITOR" -config "$BH_JSON" -check
( umask 077; "$MONITOR" -config "$BH_JSON" -render-relay > "$NEW" )
"$SB" check -c "$NEW" || { rm -f "$NEW"; echo "ОТКАЗ: sing-box check отверг новый конфиг" >&2; exit 1; }

if [[ -r "$LIVE" ]]; then
  # Сверка по смыслу, а не по тексту: порядок ключей у руками правленного
  # файла другой.
  if ! python3 - "$LIVE" "$NEW" "$ALLOW_REMOVE" <<'PY'
import json, sys

live, new = (json.load(open(p)) for p in sys.argv[1:3])
allow_remove = sys.argv[3] == "1"

def inbounds(cfg):
    return {i["tag"]: (i.get("type"), i.get("listen_port"), i.get("override_address"), i.get("override_port"))
            for i in cfg.get("inbounds", [])}

def outbounds(cfg):
    return {o["tag"]: (o.get("type"), o.get("server_port"), tuple(o.get("outbounds", [])))
            for o in cfg.get("outbounds", [])}

def routed(cfg):
    return {tag: r.get("outbound") for r in cfg.get("route", {}).get("rules", []) for tag in r.get("inbound", [])}

lost, changed, added = [], [], []
for name, get in (("вход", inbounds), ("выход/плечо", outbounds), ("маршрут входа", routed)):
    a, b = get(live), get(new)
    lost += [f"{name} {t}" for t in a if t not in b]
    added += [f"{name} {t}" for t in b if t not in a]
    # У selector'а состав плеч меняется при добавлении плеча — это не поломка.
    changed += [f"{name} {t}: было {a[t]}, станет {b[t]}" for t in a
                if t in b and a[t] != b[t] and not (name == "выход/плечо" and a[t][0] == "selector")]

for line in added:
    print("  + " + line)
for line in changed:
    print("  ~ " + line)
for line in lost:
    print("  - " + line)

if (lost or changed) and not allow_remove:
    print("ОТКАЗ: новый конфиг теряет или меняет то, что работает сейчас.", file=sys.stderr)
    print("  Допишите недостающее в backhaul.json либо запустите с --allow-remove.", file=sys.stderr)
    sys.exit(1)
PY
  then
    rm -f "$NEW"
    exit 1
  fi
  cp -p "$LIVE" "${LIVE}.bak-$(date -u +%Y%m%d-%H%M%S)"
fi
mv -f "$NEW" "$LIVE"

cat <<NEXT
Конфиг relay заменён: $LIVE (прежний лежит рядом, .bak-<время>).
Работающий relay его ещё не читал. Применить — по слову владельца, подряд:
  systemctl restart sing-box-relay      # рвёт соединения людей на секунду
  systemctl restart backhaul-monitor    # возвращает selector на сохранённое плечо
NEXT
