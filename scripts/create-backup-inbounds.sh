#!/usr/bin/env bash
# Создаёт два подключения с запасными адресами входа (DE-MSK-XHTTP :2061 и
# DE-MSK-TCP :2062, SNI moskva.live) через API vpnbot на Hetzner.
#
# Запускает владелец: скрипт входит в API админом (пароль берётся из
# /opt/VpnBot/.env на сервере и никуда не выводится). Поля копируются с
# существующих DE-XHTTP и DE-TCP, меняются только тег, порт, SNI и адреса.
# Повторный запуск безопасен: уже существующий тег пропускается.
#
# Использование:
#   scripts/create-backup-inbounds.sh <ssh-цель Hetzner> "<адрес1,адрес2>" [ssh-ключ]
set -euo pipefail

TARGET="${1:?нужна ssh-цель Hetzner, например root@host}"
ADDRS="${2:?нужны запасные адреса через запятую}"
KEY="${3:-}"

ssh ${KEY:+-i "$KEY"} -o ConnectTimeout=10 "$TARGET" ENTRY_ADDRS="$ADDRS" python3 - <<'PY'
import json, os, sys, urllib.request, urllib.error

API = "http://127.0.0.1:8085/api"
addrs = [a.strip() for a in os.environ["ENTRY_ADDRS"].split(",") if a.strip()]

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
        with urllib.request.urlopen(req, timeout=120) as r:
            return r.status, json.loads(r.read() or b"null")
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b"null")

status, data = call("POST", "/login", {"password": env("ADMIN_PASSWORD")})
if status != 200:
    sys.exit(f"вход не удался: {status}")
token = data["token"]

status, inbounds = call("GET", "/inbounds", token=token)
if status != 200:
    sys.exit(f"не удалось прочитать подключения: {status}")
by_tag = {ib["tag"]: ib for ib in inbounds}

PLAN = [("DE-XHTTP", "DE-MSK-XHTTP", 2061), ("DE-TCP", "DE-MSK-TCP", 2062)]
for donor_tag, tag, port in PLAN:
    if tag in by_tag:
        print(f"{tag}: уже есть, пропускаю")
        continue
    ib = dict(by_tag[donor_tag])
    for k in ("id", "created_at", "updated_at", "is_builtin"):
        ib.pop(k, None)
    ib.update(tag=tag, display_name=tag, listen_port=port, sni="moskva.live",
              server_address=addrs[0], entry_addresses=",".join(addrs),
              sort_order=20 + port - 2061, enabled=True,
              auto_open_firewall=True, auto_add_forward=False)
    status, resp = call("POST", "/inbounds", ib, token)
    fw = (resp or {}).get("firewall_result") if isinstance(resp, dict) else None
    print(f"{tag}: HTTP {status}" + (f", firewall: {fw}" if fw else "")
          + ("" if status == 201 else f" — {resp}"))
PY
