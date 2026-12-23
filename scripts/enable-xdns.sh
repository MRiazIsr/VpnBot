#!/usr/bin/env bash
# Включает канал XDNS на Hetzner: вход в базе + POST /api/xray/xdns/setup.
#
# Запускает владелец: скрипт входит в API админом (пароль берётся из
# /opt/VpnBot/.env на сервере и никуда не выводится).
#
# Что делает на сервере:
#   1. Копия базы: /opt/VpnBot/vpn.db.bak-xdns-<дата>.
#   2. Вход XDNS в базе: enabled=1, hidden=1 (людям в боте не виден), домен и
#      резолверы в формате Xray 26.10+.
#   3. setup: ставит Xray нужной версии, пишет /etc/xray-xdns/config.json,
#      запускает xray-xdns на UDP 53. Другие службы не перезапускаются.
#
# Нужен код с форматом Xray 26.10+ (service/xrayxdns.go) на сервере: со старым
# кодом setup соберёт конфиг, который новый Xray не примет.
#
# Использование:
#   scripts/enable-xdns.sh <ssh-цель Hetzner> [ssh-ключ] [резолверы]
# Показать вход людям в боте (после проверки):
#   ssh <цель> "sqlite3 /opt/VpnBot/vpn.db \"update inbound_configs set hidden=0 where protocol='xdns'\""
set -euo pipefail

TARGET="${1:?нужна ssh-цель Hetzner, например root@host}"
KEY="${2:-}"
# Только DoH Яндекса: Xray недоступный адрес не обходит, а канал нужен там, где
# UDP закрыт (замер 23.12.2026 — docs/xdns-runbook.md, «Резолверы»). DoH задан
# адресом, имя после "#" — только для TLS: клиенту не нужен DNS до старта туннеля.
RESOLVERS="${3:-https://77.88.8.8/dns-query#common.dot.dns.yandex.net}"

ssh ${KEY:+-i "$KEY"} -o ConnectTimeout=10 "$TARGET" XDNS_RESOLVERS="$RESOLVERS" python3 - <<'PY'
import json, os, sqlite3, sys, time, urllib.request, urllib.error

DB = "/opt/VpnBot/vpn.db"
API = "http://127.0.0.1:8085/api"
resolvers = os.environ["XDNS_RESOLVERS"]

def env(name):
    for line in open("/opt/VpnBot/.env"):
        if line.startswith(name + "="):
            return line.split("=", 1)[1].strip()
    sys.exit(f"{name} не найден в .env")

def call(method, path, body=None, token=None):
    req = urllib.request.Request(API + path, method=method,
        data=json.dumps(body).encode() if body is not None else None,
        headers={"Content-Type": "application/json",
                 **({"Authorization": "Bearer " + token} if token else {})})
    try:
        with urllib.request.urlopen(req, timeout=180) as r:
            return r.status, json.loads(r.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"null")

db = sqlite3.connect(DB)
row = db.execute("select id, x_dns_domain from inbound_configs where protocol='xdns' and deleted_at is null").fetchone()
if not row:
    sys.exit("входа XDNS в базе нет: создайте его по docs/xdns-runbook.md")
bak = f"{DB}.bak-xdns-{time.strftime('%Y%m%d-%H%M%S')}"
with sqlite3.connect(bak) as dst:
    db.backup(dst)
print("копия базы:", bak)

domain = row[1].split(":", 1)[0]   # ":txt" — вид прежних версий Xray
db.execute("update inbound_configs set enabled=1, hidden=1, x_dns_domain=?, x_dns_resolvers=? where id=?",
           (domain, resolvers, row[0]))
db.commit()
print(f"вход XDNS (id {row[0]}): включён, скрыт; домен {domain}")

status, data = call("POST", "/login", {"password": env("ADMIN_PASSWORD")})
if status != 200:
    sys.exit(f"вход в API не удался: {status}")
token = data["token"]

status, data = call("POST", "/xray/xdns/setup", token=token)
print("setup:", status, json.dumps(data, ensure_ascii=False))
if status != 200:
    sys.exit("setup не прошёл — вход в базе остался включённым и скрытым; откат: восстановить копию базы")

status, data = call("GET", "/xray/xdns/status", token=token)
print("состояние:", status, json.dumps(data, ensure_ascii=False))
PY
