package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"vpnbot/database"
)

// Xray-core на RuVDS — сайдкар перед sing-box: снимает finalmask и отдаёт
// голый поток во внутренний VLESS-инбаунд на loopback. Пин версии — из
// спайка 2026-09-09 (docs/xray-finalmask-spike.md): sudoku/header-custom
// есть с 26.3.27, баг #6184 закрыт в 26.6.1, 26.9.9 проверен на стенде.
// 26.11.9 стоит на RuVDS с 22.12.2026: в нём экстренные исправления 26.10.21
// и 26.10.31.
//
// При смене версии сначала поставить бинарник на RuVDS вручную, потом
// выкладывать код: выпуски GitHub с RuVDS не скачиваются, и setup с новой
// константой упадёт на wget. Скачивать на Hetzner и передавать по SSH.
const (
	XrayVersion       = "26.11.9"
	XrayLinux64SHA256 = "b651f7e1d9966ee2c1b1ee1bf8b52c72771824d3065dce96bbc8bcc19ed95f82"
)

// finalmaskBlock — минимальная схема для валидации MaskJSON. Остальное
// содержимое не трактуем: в Xray уходит исходная строка как есть.
type finalmaskBlock struct {
	TCP []json.RawMessage `json:"tcp"`
}

// ValidateMaskJSON проверяет, что строка — JSON-объект с непустым массивом tcp.
func ValidateMaskJSON(s string) error {
	if s == "" {
		return fmt.Errorf("mask_json is empty")
	}
	var fm finalmaskBlock
	if err := json.Unmarshal([]byte(s), &fm); err != nil {
		return fmt.Errorf("mask_json is not a JSON object: %w", err)
	}
	if len(fm.TCP) == 0 {
		return fmt.Errorf("mask_json must contain a non-empty \"tcp\" array")
	}
	return nil
}

type xrayLog struct {
	Access   string `json:"access,omitempty"`
	Loglevel string `json:"loglevel"`
}

// xrayRuVDSLog — журнал Xray на российском узле. "access": "none" обязателен:
// без него Xray пишет в stdout (journald) каждое соединение — адрес клиента,
// сайт и имя пользователя. loglevel на это не влияет.
var xrayRuVDSLog = xrayLog{Access: "none", Loglevel: "warning"}

type xrayDokodemoSettings struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
	Network string `json:"network"`
}

type xrayStreamSettings struct {
	Network   string          `json:"network"`
	Finalmask json.RawMessage `json:"finalmask"`
}

type xrayInbound struct {
	Tag            string               `json:"tag"`
	Listen         string               `json:"listen"`
	Port           int                  `json:"port"`
	Protocol       string               `json:"protocol"`
	Settings       xrayDokodemoSettings `json:"settings"`
	StreamSettings xrayStreamSettings   `json:"streamSettings"`
}

type xrayOutbound struct {
	Protocol string `json:"protocol"`
	Tag      string `json:"tag"`
}

type xrayConfig struct {
	Log       xrayLog        `json:"log"`
	Inbounds  []xrayInbound  `json:"inbounds"`
	Outbounds []xrayOutbound `json:"outbounds"`
}

// findMaskInner ищет внутренний инбаунд для маски среди переданных (enabled).
func findMaskInner(mask database.InboundConfig, inbounds []database.InboundConfig) (database.InboundConfig, error) {
	for _, ib := range inbounds {
		if ib.Tag != mask.MaskInnerTag {
			continue
		}
		if ib.Protocol != "vless" || ib.Transport != "" {
			return database.InboundConfig{}, fmt.Errorf(
				"mask %q: inner inbound %q must be vless over plain TCP (got protocol=%q transport=%q)",
				mask.Tag, ib.Tag, ib.Protocol, ib.Transport)
		}
		return ib, nil
	}
	return database.InboundConfig{}, fmt.Errorf("mask %q: inner inbound %q not found among enabled inbounds", mask.Tag, mask.MaskInnerTag)
}

// buildXrayConfig — чистая функция: JSON Xray из mask-инбаундов.
// nil, nil — если mask-инбаундов нет (сервис на RuVDS надо остановить).
func buildXrayConfig(inbounds []database.InboundConfig) ([]byte, error) {
	cfg := xrayConfig{
		Log:       xrayRuVDSLog,
		Inbounds:  []xrayInbound{},
		Outbounds: []xrayOutbound{{Protocol: "freedom", Tag: "direct"}},
	}
	for _, mask := range inbounds {
		if mask.Protocol != "mask" {
			continue
		}
		if err := ValidateMaskJSON(mask.MaskJSON); err != nil {
			return nil, fmt.Errorf("mask %q: %w", mask.Tag, err)
		}
		inner, err := findMaskInner(mask, inbounds)
		if err != nil {
			return nil, err
		}
		cfg.Inbounds = append(cfg.Inbounds, xrayInbound{
			Tag:      mask.Tag,
			Listen:   "0.0.0.0",
			Port:     mask.ListenPort,
			Protocol: "dokodemo-door",
			Settings: xrayDokodemoSettings{Address: "127.0.0.1", Port: inner.ListenPort, Network: "tcp"},
			StreamSettings: xrayStreamSettings{
				Network:   "tcp",
				Finalmask: json.RawMessage(mask.MaskJSON),
			},
		})
	}
	if len(cfg.Inbounds) == 0 {
		return nil, nil
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// xrayNewConfigPath — временный файл для `xray run -test` рядом с боевым
// конфигом. Расширение обязано остаться .json: Xray 26.11.9 отвергает любое
// другое даже с -format json ("unsupported config file extension").
func xrayNewConfigPath(path string) string {
	return strings.TrimSuffix(path, ".json") + ".new.json"
}
