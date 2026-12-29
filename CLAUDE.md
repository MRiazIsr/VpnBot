# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Build & Run Commands

```bash
# Backend (Go)
go build -o vpnbot .           # Build binary
go vet ./...                   # Lint/vet
go test ./service/ -v          # Unit tests (config generation, link generation)
go mod tidy                    # Sync dependencies

# Frontend (Next.js admin panel)
cd vpn-admin-panel
npm run dev                    # Dev server on :3000
npm run build                  # Production build
npm run lint                   # ESLint
```

CI runs `go vet` and `go build` on PRs (Go 1.21). Deploy to Hetzner triggers on push to main.

## Architecture

VPN management system: Go backend + Telegram bot + Next.js admin panel.

**Request flow:** `gin router` → `JWT middleware` → `handlers` → `database (GORM/SQLite)` + `service (sing-box config generation)`

### Packages

- **`database/`** — GORM models (`User`, `InboundConfig`, `ConnectionLog`, `WireGuardConfig`, `TelemetConfig`), SQLite init with auto-migration and seed data. A transaction must start with a write: SQLite waits for another writer only on entering a transaction, and one that has already read gets `database is locked` at once (`recordTraffic` in `service/traffic.go` reads users before its transaction for this reason; traffic it still fails to write is kept by the poller and added to the next poll)
- **`service/`** — sing-box JSON config generation (`GenerateAndReload()` for Hetzner + `GenerateAndReloadRuVDS()` for the RuVDS mirror over SSH), subscription link generation (`GenerateLinkForInbound()`), traffic tracking via gRPC V2Ray Stats API, Hetzner Cloud Firewall (`firewall.go`), RuVDS iptables port forwarding via SSH (`portforward.go` + `portforward_nft.go`), connectivity checks (`network.go`), WireGuard tunnel RuVDS↔Hetzner (`wireguard.go`), sing-box mirror on RuVDS via SSH (`singboxruvds.go`), telemt mirror on RuVDS via SSH (`telemtruvds.go`), Xray finalmask sidecar on RuVDS via SSH (`xray.go` — pure config builder, `xrayruvds.go` — SSH mirror), XDNS channel on Hetzner (`xrayxdns.go` — pure builder, `xrayhetzner.go` — local deploy of `xray-xdns.service` on :53), BitTorrent block (`torrentblock.go` — reject rules at the top of `route.rules` on both servers: sniffed protocol, tracker domains from the embedded `torrent_trackers.txt`, ports 6881-6889/6969/51413; `torrentguard.go` — nft table `inet vpnbot_torrent` that drops UDP DHT packets by payload prefix, persisted by `vpnbot-torrent-guard.service` (`PartOf=nftables.service`), installed idempotently on Hetzner and RuVDS by every `GenerateAndReload`; kill switch: `touch /etc/vpnbot/torrent-guard.disabled; nft delete table inet vpnbot_torrent`)
- **`service/probe/`** — probe page for measurements from a user's network (`docs/probe-runbook.md`): link key (`key.go`, HMAC of `JWT_SECRET`), target list built from enabled inbounds (`targets.go`), report validation and storage (`report.go`, table `probe_results`), run verdict (`verdict.go`), per-operator summary (`summary.go`), embedded page and service worker (`page/`). The page only measures and sends raw numbers; every conclusion is made on the server
- **`service/dispatcher/`** — dispatcher for the own Android app (`docs/app-dispatcher-runbook.md`), no HTTP inside: one-time login codes and device keys (`code.go`; both are stored only as HMAC of `JWT_SECRET`), devices and login (`device.go`, tables `app_devices`, `app_login_codes`), the settings answer (`config.go`), in-memory limits (`limit.go`: service-wide cap of failed logins, per-key hourly cap for everything that writes to the database). App logs are stored by the handler in `app_logs`. Handlers are in `api/handlers/app.go`, the bot command `/app` is in `bot/app.go`. The app itself is not written yet
- **`api/handlers/`** — REST handlers: auth, users, inbounds CRUD, stats, public subscription endpoints (`/sub/:token` for Hetzner, `/sub-ruvds/:token` for RuVDS)
- **`api/middleware/`** — CORS, JWT Bearer auth, numeric `:id` guard
- **`api/router/`** — Route registration under `/api` with auth group
- **`bot/`** — Telegram bot (telebot.v3) with dynamic connection buttons from DB, QR codes; if Telegram is unreachable the bot does not crash the process but reconnects with a growing pause; traffic accounting starts from `main.go`. The bot never sends alerts or logs to the admin (owner's decision, 2026-12-23): only join requests and answers to commands. Every handler that hands something out goes through `activeUser()`; any unknown text or stale button answers with the menu. Own app (`bot/app.go`, `bot/appfile.go`): the keyboard button «📲 Вход в приложение» and `/app` issue a one-time login code; the admin sends the APK to the bot as a document named `MRVPN_<version>_arm64-v8a.apk` (`ADMIN_ID` only — anyone else could replace the app for everybody), the bot stores its `file_id` (table `app_releases`; Telegram keeps the file, the server does not) and re-sends the latest one to active users from the «⬇️ Скачать приложение (Android)» button under the code

### Key data flow

1. `InboundConfig` records in DB define VPN inbounds (vless/hysteria2/shadowtls, ports, TLS, transport, Reality keys, ShadowTLS secrets)
2. `buildSingBoxConfig()` (pure function) builds sing-box JSON from `[]InboundConfig` + `[]User` + optional extra outbound + `route.final` tag. `GenerateAndReload()` is the I/O wrapper — reads DB + env, calls builder, writes `/etc/sing-box/config.json`, calls `ReloadService()`.
3. `buildInboundGroup()` returns `[]any` per DB inbound: 1 element for vless/hysteria2, 2 elements for shadowtls (paired outer `shadowtls` + inner `shadowsocks` on loopback).
4. Subscription endpoint (`/sub/:token`) calls `GenerateLinkForInbound()` for each enabled inbound → returns base64-encoded links. Format: `vless://...#tag` for VLESS, `sing-box://<base64 JSON bundle>` for ShadowTLS.
5. Bot dynamically generates connection buttons from enabled InboundConfig records in DB.

### InboundConfig model

Drives both sing-box config generation and subscription links. Key fields:

- `Protocol`: `"vless"` | `"hysteria2"` | `"shadowtls"` | `"mask"` | `"xdns"`
- `MaskInnerTag`, `MaskJSON`: mask-only (Protocol="mask"). Xray on RuVDS listens on `ListenPort` as `dokodemo-door` with `streamSettings.finalmask = MaskJSON` and forwards raw bytes to `127.0.0.1:<inner.ListenPort>` where `inner.Tag == MaskInnerTag` (must be enabled vless over plain TCP). Mask inbounds are skipped by both sing-box generators and by `/sub/:token`; `/sub-ruvds/:token` and the bot emit the inner link with the mask port and `fm=<url-encoded MaskJSON>` — Xray-based clients only (v2rayNG, v2rayN, Happ, Streisand).
- `XDNSDomain`, `XDNSResolvers`, `XDNSDecryption`, `XDNSEncryption`: xdns-only (Protocol="xdns"). A second local Xray instance on Hetzner (`xray-xdns.service`, `/etc/xray-xdns/config.json`) listens VLESS+mKCP on `ListenPort` (53) with finalmask xdns, tunnelling data inside DNS queries. Configs use the Xray 26.10+ mask format (domains and resolvers are objects; resolvers may be `udp://`, `tcp://` or `https://` DoH; no client MTU), so server and clients must be 26.10.21 or newer. Traffic leaves through the sing-box hop inbound `xray-exit` on Hetzner, so `routeRules()` apply; the inbound is skipped by TCP port checks (`portCheckable`). VLESS encryption pair generated by `xray vlessenc` at setup. Not emitted into `/sub` or `/sub-ruvds`; distributed only via the bot `XDNS (Happ)` button. Xray-based clients only.
- `Tag`, `DisplayName`: user-facing labels (visible as connection name in VPN clients)
- `ListenPort`, `SNI`, `ServerAddress`: connection endpoint (`ServerAddress` empty = fall back to `SERVER_IP`)
- `TLSType`: `"reality"` (uses per-inbound Reality keys) | `"certificate"` (uses cert_path/key_path) — applies to VLESS
- `Transport`: `""` (TCP) | `"http"` | `"grpc"` | `"httpupgrade"` | `"xhttp"` | `"ws"`
- `UserType`: `"legacy"` (with flow) | `"new"` (no flow) | `"hy2"` (password=UUID)
- `Multiplex`, `MuxPadding`, `MuxMaxStreams`: sing-box multiplex block (note: `max_streams` is emitted but sing-box rejects it on VLESS inbound — leave `MuxMaxStreams=0`)
- `ExitOutbound`: `""` (=route.final default) | `"direct"` | `"wg-out"` — emits per-inbound `route.rules` entry directing this inbound to a specific outbound
- `RealityPrivateKey`, `RealityPublicKey`, `RealityShortIDs`, `Fingerprint`: per-inbound Reality keys + uTLS fingerprint (`"chrome"` for DPI-resistant handshake)
- `ShadowTLSPassword`, `ShadowTLSVersion`, `CoverDomain`, `InnerMethod`, `InnerPassword`: ShadowTLS-only fields (Protocol="shadowtls")
- `IsBuiltin`: `true` for original seed configs — cannot be deleted via API, only disabled
- `Engine`: `""` (sing-box on both servers) | `"xray"` (Xray on RuVDS terminates Reality — see "Xray entry on RuVDS" below). Only `vless` + `reality` over TCP or `xhttp`
- `Hidden`: the inbound keeps running on the servers but is not offered to people — excluded from `/sub`, `/sub-ruvds` and the bot's connect menu. Used to retire a profile without cutting off its current users; disable (`Enabled=false`) later
- `Fingerprint` default is `database.DefaultFingerprint` (`"firefox"`); `"random"` and empty values are migrated to it at start, an explicit value is left alone

### Xray entry on RuVDS (`Engine="xray"`, `service/xrayentry.go`)

```
client → Xray on RuVDS ─┬─ geosite:category-ru, geoip:ru → sing-box on RuVDS (127.0.0.1:2072) → internet
                        └─ everything else → relay selector (SOCKS 127.0.0.1:11070) → leg → sing-box on Hetzner (127.0.0.1:2070) → internet
```

- Xray terminates VLESS + Reality (target = the local site `127.0.0.1:8443`, so the inbound's SNI must be a name that site serves), authenticates users by UUID and counts traffic (StatsService on `127.0.0.1:10085`, polled over SSH like the sing-box mirror).
- Xray never sends user traffic to the network itself. It only splits it between two internal VLESS inbounds of sing-box (`xray-ru`, `xray-exit`, loopback, no TLS, one service UUID derived from `JWT_SECRET` by `hopUUID()`). Those sing-box instances apply `routeRules()`. Reasons: a domain that resolves to `127.0.0.1` bypasses an address-based block unless the name is resolved first, and resolving on the Russian node would show its DNS every site a user visits (`domainStrategy` is `AsIs`); SOCKS would not carry UDP over the TCP leg.
- Such inbounds are skipped by both sing-box generators (`servedBySingBox()`), exist only on RuVDS (`PortCheck.RuVDSOnly`: port checks do not compare them with Hetzner) and their ports are opened by `POST /api/xray/ruvds/setup`.
- Server prerequisites outside vpnbot: a SOCKS inbound `127.0.0.1:11070` → `sel-vless` in `/etc/sing-box-relay/config.json` on RuVDS; `127.0.0.1:2070` in `PermitOpen` of `/etc/ssh/sshd_config.d/60-backhaul.conf` on Hetzner (emergency SSH leg).
- A new user is added through the Xray API (`xray api adu`, `xrayAddedUsers()`), without a restart. Any other change, a removed or blocked user included, restarts Xray (it has no hot reload): sessions of people on these inbounds drop for a second. Removal is not done through the API on purpose: `rmu` leaves the removed user's open connections alive.
- Xray on RuVDS runs with `"access": "none"` (`xrayRuVDSLog`). Without it Xray writes every connection (client address, site, username) to journald; `loglevel` does not control that.

### Second exit (`service/exit.go`, `docs/second-exit.md`)

An exit is a property of a backhaul leg. Every exit runs the same sing-box config (same inbounds, Reality keys, users, rules), has the internal address `10.9.0.1` and the Xray hop `127.0.0.1:2070`, and owns its legs. All legs sit in one relay selector (`sel-vless`), ranked: both legs of exit 1, then the legs of exit 2. So the relay ports, the Xray config and client profiles do not change when an exit is added.

- vpnbot writes the config locally for exit 1 and delivers a copy to each remote exit. A remote exit keeps the connection log at `warn`. An exit that missed a delivery is retried once a minute; healthy exits are not touched (a delivery reloads sing-box and drops connections).
- The relay config is generated from `/etc/vpnbot/backhaul.json` only (`backhaul.BuildRelayConfig`): `ports`, `local_socks` (the SOCKS inbound of the Xray entry), `tiers`. On RuVDS rebuild it with `deploy/ruvds/backhaul/relay-rerender.sh`, which refuses to replace the file if a working inbound or leg would disappear. `render-config.sh` builds `backhaul.json` from scratch and refuses to run when the file exists.
- `probe.backend_ports` in `backhaul.json`: the monitor also opens TCP to these sing-box ports through the leg; one open port is enough. Keep ports of enabled inbounds there.
- MTProto through the relay (`docs/second-exit.md`, section «MTProto через relay»): relay class `mtproto`, selector `sel-mtproto`, same legs. A relay port may carry `target_host` (default = `backend_host`); the MTProto ports lead to `127.0.0.1:9443` (telemt) and `127.0.0.1:19443` (telemt-alt) of the chosen exit. `probe.backend_targets.<class>` replaces `backend_ports` for that class, so a leg with a dead telemt is unhealthy for MTProto only. vpnbot delivers both telemt configs to every remote exit (`service/exittelemt.go`: loopback only, no API; telemt there restarts only when its config changed). The code is ready; MTProto moves onto the relay only after the server steps of that section. Until then it runs through two hand-made tunnels to exit 1.
- Server side: `deploy/exit/install.sh` (exit role: dummy address, sing-box unit, probe, Reality leg terminator that routes only to its own sing-box, SSH leg user, nft table `inet vpnbot_exit` closing inbound ports from outside); `deploy/ruvds/backhaul/add-exit-leg.sh` (leg adapters on RuVDS).

## Environment Variables

No server addresses, keys or IDs are hard-coded anywhere in the repository: everything comes from the environment (`.env`, written by the deploy workflow from GitHub Secrets) or is generated on first run (Reality keypair, short_id, user UUIDs).

Required: `BOT_TOKEN`, `ADMIN_PASSWORD`, `JWT_SECRET`, `SERVER_IP` (no default — the process exits if unset), `ADMIN_ID` (Telegram ID).

### Config generation (etap 1 rework)

- `EXTRA_OUTBOUND_JSON_PATH` — optional path to a JSON file containing a single outbound object. If set and readable, its contents are prepended to `outbounds[]` at config generation time. **On RuVDS:** `/etc/vpnbot/extra-outbound.json` contains the `wg-out` block. On Hetzner: unset.
- `ROUTE_FINAL` — overrides `route.final` tag (default `"direct"`). **On RuVDS:** `wg-out`. On Hetzner: unset.

Note: these are relevant only if `vpnbot` binary runs on that host. Currently `vpnbot` runs only on Hetzner (see topology below).

### Second exit (optional)

- `EXIT2_IP`, `EXIT2_HOST_KEY`, `EXIT2_SSH_USER`, `EXIT2_SSH_PORT`, `EXIT2_SSH_KEY_PATH` — a remote exit server. `GenerateAndReload()` pushes a copy of the local sing-box config to it over SSH with a pinned host key (`service/exit.go`); traffic is polled every 60 s and stored under server `exit2`. Empty `EXIT2_IP` = feature off. A third exit is the same block `EXIT3_*`; blocks are read in order until the first empty `EXIT<n>_IP`.

### Network Management (optional)

- `HETZNER_API_TOKEN` — Hetzner Cloud API token for firewall management (`service/firewall.go`)
- `HETZNER_SERVER_IP` — Hetzner server IP (default: falls back to `SERVER_IP`)
- `RUVDS_IP` — RuVDS public IP
- `RUVDS_SSH_USER` — SSH user (default: root)
- `RUVDS_SSH_KEY_PATH` — Path to SSH private key (default: ~/.ssh/id_rsa)
- `RUVDS_SSH_PORT` — SSH port (default: 22)
- `RUVDS_HOST_KEY` — pinned RuVDS host key, `ssh-ed25519 AAAA…`; required for any SSH to RuVDS (no insecure fallback)

### Subscription address (optional)

- `SUBSCRIPTION_HOST` — site host on RuVDS that proxies `/subscription/<token>` to `/sub/<token>` (`docs/subscription-runbook.md`). Empty = the bot gives `https://<SERVER_DOMAIN>/sub/<token>`, which does not open from Russia without a VPN. Set it only after nginx on RuVDS serves the path

### Bot mini app (optional)

- `MINIAPP_HOST` — site host on RuVDS that proxies `/app/<key>/` (`docs/miniapp-runbook.md`). Empty = the routes answer 404, the bot shows no button and resets the Telegram menu button to the command list at start. The "add to Happ" step also needs `SUBSCRIPTION_HOST`

### Probe page (optional)

- `PROBE_HOST` — site host that serves `/check/<key>/`. Empty = the whole feature answers 404 and the bot says it is off
- `PROBE_ENTRY_HOSTS` — comma-separated names of entry addresses, one name per address (default: `PROBE_HOST` only)
- `PROBE_TUNNEL_URL` — API base URL that is blocked from Russia; downloading from it proves a working VPN
- `PROBE_TARGETS_PATH` — optional JSON file with extra targets, read on every request

### Own app dispatcher (optional)

- `APP_HOSTS` — comma-separated dispatcher addresses for the app, with `https://` (a bare name gets `https://`, a non-https address is dropped). Empty = every `/app/v1/` route answers 404 and the bot answers `/app` with "not available yet". Set it only after nginx on RuVDS serves the paths (`deploy/ruvds/app/app.conf`)
- `SUPPORT_URL` — support address the app shows; optional

## Production topology (2026-07-11)

Two servers, complementary roles:

- **RuVDS** (RU): Frontend — clients connect here. Runs sing-box; config is written by Hetzner's `vpnbot` via SSH (`service/singboxruvds.go` → `GenerateAndReloadRuVDS()`). Terminates VLESS Reality + ShadowTLS handshakes.
- **Hetzner** (DE): Backend — runs `vpnbot`, admin API (Caddy TLS on `<API_DOMAIN>:8443` → `:8085`), Telegram bot. Also runs sing-box as fallback / WireGuard exit for the tunnel from RuVDS. Kernel WG via `wg-quick@wg0` + iptables MASQUERADE.

### Traffic paths

```
[DE-*]  Client ─VLESS Reality─▶ RuVDS ─wg0 (UDP :51820)─▶ Hetzner ─direct─▶ Internet
                               │
[RU]    Client ─VLESS Reality─▶ RuVDS ─direct (via routing_mark=100)─▶ Internet
                               │  ↑
                               │  └─ nftables NFQUEUE 100 ─▶ nfqws --dpi-desync=split (etap 3)
                               │
[RU-STLS] Client ─ShadowTLS v3─▶ RuVDS:8446 ─inner shadowsocks (loopback)─▶ Internet
```

- `[DE-*]` inbounds have `ExitOutbound=""` (default) — traffic terminates on RuVDS then egresses via WireGuard wg-tunnel to Hetzner (`route.final=wg-out`).
- `[RU]`/`[RU-TCP]` inbounds have `ExitOutbound="direct"` — traffic egresses from RuVDS `eth0` with Russian IP. `direct` outbound has `routing_mark=100`; nftables `table inet zapret` matches marked TCP :80/443/8080/8443 and feeds it to `nfqws` for DPI desynchronization.
- `[RU-STLS]` is ShadowTLS v3 wrapping inner shadowsocks — resistant to Reality-detection heuristics.

**Two subscription endpoints** coexist for backward compatibility:
- `/sub/:token` — Hetzner-facing (legacy links continue to work; `serverAddr` = `SERVER_IP` = Hetzner IP by default)
- `/sub-ruvds/:token` — RuVDS-facing (new links; `serverAddr` = RuVDS IP, used when `WireGuardConfig.Enabled=true`)

The bot gives people `https://<SUBSCRIPTION_HOST>/subscription/<token>`: nginx of the decoy site on RuVDS (`deploy/ruvds/subscription/`) rewrites it to `/sub/<token>` on Hetzner. There is no `/subscription` route in vpnbot. Personal links must not reach the site log: `log-no-token.conf` filters both the path and the `Referer`.

Legacy iptables DNAT/MASQUERADE in `service/portforward.go` / `portforward_nft.go` remains for external services; the actual VPN traffic path uses sing-box + WireGuard.

## Testing

Unit tests in `service/vpn_test.go` cover config generation (routing, multiplex, shadowtls-group) and subscription link generation. Run all with `go test ./... -v`.

`bot/` and `logredact/` have their own tests (`go test -race ./bot/ ./logredact/`): a fake Telegram API (`bot/fakeapi_test.go`), an in-memory DB per test, and a `TestMain` that makes the real config-apply functions unreachable. Bot tests must never reach a `service` function that talks to sing-box, telemt or systemd.

Manual verification remains critical for changes affecting sing-box behavior — after `POST /api/reload`, `journalctl -u sing-box -n 20` and `sing-box check -c /etc/sing-box/config.json` should be inspected. Generated sing-box configs (Hetzner and RuVDS) are written to `config.json.new` and validated with `sing-box check` before replacing the live file; a rejected config leaves the running one untouched and `POST /api/reload` returns 500 with the checker output. Runtime errors after a valid reload (SIGHUP is async) are still only visible in journalctl. Protocols served by Xray, not sing-box (`mask`, `xdns`), must be excluded via `servedBySingBox()`.

Route rule order is fixed by `routeRules()` (`service/localblock.go`) for both servers: torrent block, then `resolve` + reject of loopback/private destinations, then per-inbound rules. A per-inbound rule ends rule evaluation, so nothing that must apply to every client may come after it. Without `resolve` the private-address reject is bypassed by a name (`localhost`). Public addresses of the servers stay reachable on purpose: clients refresh the subscription through the VPN.

## API Structure

- Public: `GET /sub/:token` (Hetzner-направленная, backward compat) — `GET /sub-ruvds/:token` (RuVDS-направленная)
- Public: `GET /sub/:token?wl=1` — отдельная ссылка «белый список»: JSON-массив готовых конфигов Xray (сейчас канал XDNS) для Happ. В чате бота не показывается, мини-апп даёт её в разделе «Белый список», скрытые (`Hidden`) входы xdns в неё попадают; через сайт: `/subscription/<токен>?wl=1`
- Public: `GET /sub/:token?wl=calls` — та же ссылка для приложений olcRTC (канал через сервис звонков, Happ его не умеет): файл `/etc/vpnbot/calls-sub.txt` на Hetzner отдаётся как есть (`service/calls.go`, формат — `docs/sub.ru.md` проекта olcRTC), файла нет — 404. Серверы комнат — стенд `deploy/ruvds/calls-stand/stand.sh`. Ключ комнаты общий на всех
- Public probe page: `GET /check/:key/`, `/check/:key/sw.js`, `/check/:key/targets`, `POST /check/:key/report`, `GET /check/blob.bin` (256 KB download target). A wrong key, a non-active user or an empty `PROBE_HOST` gives 404. A channel counts as alive only after 200 KB (`probe.MinBytes`)
- Bot mini app (`bot/miniapp.go`, page `bot/miniapp/index.html`), opened by the per-chat Telegram menu button (`setMenuButton()`) and from the status reply: `GET /app/:key/`, `POST /app/:key/data`, `POST /app/:key/admin` (`bot/miniadmin.go`: broadcast with a mandatory preview, access and limits; `ADMIN_ID` only, checked on every action). The key (same as the probe key) only hides the section; data needs Telegram `initData` in the body, signed with `BOT_TOKEN`, not older than an hour and belonging to the owner of the key. The page loads nothing from outside, `telegram-web-app.js` included: telegram.org may be closed from Russia. Opened in a browser with `#add=<subscription token>`, the same page launches Happ
- Own app dispatcher (`api/handlers/app.go`, logic in `service/dispatcher`): `POST /app/v1/login` (code + device fingerprint → device key; without a code — restore by fingerprint), then with `Authorization: Bearer <device key>`: `GET /app/v1/config`, `POST /app/v1/report` (a `probe.Report`, stored with `source = "app"`), `POST /app/v1/code`, `POST /app/v1/logout`, `POST /app/v1/log`. Errors are `{"error":"<code>"}`: 400 `bad_request`, 401 `bad_code` / `no_device`, 403 `inactive` (+ `status`), 429 `try_later`. Empty `APP_HOSTS` or a `JWT_SECRET` shorter than 32 bytes gives 404. More than 20 failed logins a minute for the whole service close the login until the minute ends (no per-address limit: nginx does not pass the client address). Writes are capped at 5 an hour: logs and codes per user, restores per fingerprint, `/app` codes in the bot per user — a new endpoint that writes to the database on request needs such a cap too: SQLite lets one writer in at a time, and frequent writes hold up the others, the traffic accounting included. `links` are the `/sub` links of `vless` inbounds only (the app feeds them to the Xray link parser); `calls` are the `olcrtc://` lines of `/etc/vpnbot/calls-sub.txt` (`service.CallsLinks()`), `[]` without the file; `update.version` is the version of the latest APK the admin sent to the bot (`dispatcher.LatestRelease()`, table `app_releases`), empty without one; `probe.check_budget_bytes` is the app's daily budget for checking its own paths. The static prefix `/app/v1/` lives next to the mini app's `/app/:key/`
- Auth: `POST /api/login` → JWT
- Protected: `/api/users/*`, `/api/inbounds/*`, `/api/inbounds/validate-sni`, `/api/stats`, `POST /api/reload`
- Probes: `GET /api/probes?days=7` — per-operator summary; the same summary in the bot: `/probes` (admin only). Users get their link with `/check`. Runs from the own app land in the same table (`source = "app"`, target kind `path` = a path checked by a real core connection and a download)
- Network: `/api/network/status`, `/api/network/firewall/*`, `/api/network/forwards/*`, `/api/network/ping`, `/api/network/check-all`
- WireGuard: `/api/wireguard/{config,setup,restart,stop,status}` — управление wg-quick@wg0 на Hetzner
- Sing-box RuVDS: `/api/singbox/ruvds/{setup,reload,start,stop,status,config}` — управление зеркалом sing-box на RuVDS через SSH
- Telemt RuVDS: `/api/telemt/ruvds/{setup,reload,start,stop,status}` — управление зеркалом MTProto на RuVDS через SSH
- Xray RuVDS: `/api/xray/ruvds/{setup,reload,start,stop,status,config,logs}` — Xray finalmask sidecar on RuVDS (pinned `service.XrayVersion`). `reload` = the same as singbox reload (sing-box first, then Xray; Xray has no hot reload, the service is restarted). Adding a new mask inbound after the initial setup requires calling `POST /api/xray/ruvds/setup` again (idempotent) to open its port in ufw.
- Xray XDNS (Hetzner): `/api/xray/xdns/{setup,reload,start,stop,status,config,logs}` — local Xray on :53. `setup` requires port 53 free (stop slipstream first — see docs/xdns-runbook.md).

Server listens on `127.0.0.1:8085` only (proxied via Caddy on `<API_DOMAIN>:8443`); `/api/login` locks an address out for 15 minutes after 5 failures; a non-numeric `:id` is rejected with 400 before any handler.

## Language

Code comments and user-facing bot messages are in Russian. API responses and technical identifiers are in English.
