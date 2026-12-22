#!/usr/bin/env python3
"""Привести /etc/vpnbot/backhaul.json к работающему конфигу relay.

Конфиг relay на RuVDS правили руками: в нём есть порты и SOCKS-вход Xray,
которых нет в backhaul.json. Пока они расходятся, пересобирать relay нельзя.
Скрипт переносит входы из работающего конфига в backhaul.json: `direct` — в
ports, `socks` — в local_socks. Плечи и остальное не трогает.

Пишет <backhaul.json>.new и ничего не заменяет:
    ./adopt-live-relay.py [backhaul.json] [config.json relay]
"""
import json
import sys

bh_path = sys.argv[1] if len(sys.argv) > 1 else "/etc/vpnbot/backhaul.json"
bh = json.load(open(bh_path))
live_path = sys.argv[2] if len(sys.argv) > 2 else bh.get("relay_config_path", "/etc/sing-box-relay/config.json")
live = json.load(open(live_path))

# Класс входа — по selector'у, в который его отправляет правило: sel-<класс>.
# Без str.removeprefix: на RuVDS Python 3.8.
cls_of = {tag: rule["outbound"][len("sel-"):]
          for rule in live["route"]["rules"] for tag in rule.get("inbound", [])
          if rule.get("outbound", "").startswith("sel-")}

ports, socks = [], []
for ib in live["inbounds"]:
    tag = ib["tag"]
    if tag not in cls_of:
        sys.exit(f"вход {tag} не направлен ни в один selector — разберитесь руками")
    if ib["type"] == "direct":
        if ib["override_address"] != bh["backend_host"]:
            sys.exit(f"вход {tag} ведёт на {ib['override_address']}, а backend_host = {bh['backend_host']}")
        ports.append({"tag": tag, "class": cls_of[tag],
                      "listen_port": ib["listen_port"], "target_port": ib["override_port"]})
    elif ib["type"] == "socks":
        socks.append({"tag": tag, "class": cls_of[tag], "listen_port": ib["listen_port"]})
    else:
        sys.exit(f"вход {tag} типа {ib['type']} генератор не умеет")

known = {p["tag"] for p in bh.get("ports", [])}
for p in ports:
    print(("  = " if p["tag"] in known else "  + ") + f"порт {p['listen_port']} → {p['target_port']} ({p['tag']})")
for s in socks:
    print(f"  + SOCKS-вход 127.0.0.1:{s['listen_port']} ({s['tag']})")

bh["ports"] = ports
if socks:
    bh["local_socks"] = socks
with open(bh_path + ".new", "w") as f:
    json.dump(bh, f, indent=2, ensure_ascii=False)
    f.write("\n")
print(f"записано: {bh_path}.new — сверить, дописать плечи, заменить файл и запустить relay-rerender.sh")
