package service

import (
	_ "embed"
	"strings"
)

// trackerListRaw — список доменов трекеров в формате v2fly, см. шапку файла.
//
//go:embed torrent_trackers.txt
var trackerListRaw string

// parseTrackerList разбирает список в формате v2fly domain-list-community:
// "full:x" — точный домен, "domain:x" или строка без префикса — домен с
// поддоменами. regexp:, keyword:, include: и прочие префиксы пропускаются:
// для трекеров они не нужны, а ошибиться в них легко.
func parseTrackerList(data string) (exact, suffix []string) {
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		entry := strings.ToLower(strings.Fields(line)[0])
		kind, value, hasPrefix := strings.Cut(entry, ":")
		switch {
		case !hasPrefix:
			suffix = append(suffix, kind)
		case kind == "full":
			exact = append(exact, value)
		case kind == "domain":
			suffix = append(suffix, value)
		}
	}
	return exact, suffix
}

// Разбирается один раз: список встроен в бинарь и не меняется.
var trackerExact, trackerSuffix = parseTrackerList(trackerListRaw)

// torrentBlockRules — запрет BitTorrent. Ставится в начало route.rules обоих
// серверов: reject рвёт соединение раньше, чем per-inbound правило выпустит
// его в direct. Иначе абузы за раздачи прилетают на IP наших серверов.
//
// sniff распознаёт только открытое рукопожатие BitTorrent, uTP и UDP-трекер.
// Шифрованные соединения между участниками он не видит, поэтому закрываем
// поиск участников: трекеры по домену (sniff даёт HTTP Host и TLS SNI) и
// стандартные порты торрента. DHT отбрасывает nft-таблица (torrentguard.go).
//
// Порты закрыты только для TCP: UDP 51413 попадает в голосовые порты Discord
// (50000–65535), а UDP-торрент на этих портах — это uTP и UDP-трекер (их ловит
// sniff) или DHT (его ловит nft). Так голос и игры по UDP правило не задевает.
func torrentBlockRules() []RouteRule {
	return []RouteRule{
		{Action: "sniff"},
		{Protocol: []string{"bittorrent"}, Action: "reject"},
		{Domain: trackerExact, DomainSuffix: trackerSuffix, Action: "reject"},
		{Network: []string{"tcp"}, Port: []uint16{6969, 51413}, PortRange: []string{"6881:6889"}, Action: "reject"},
	}
}
