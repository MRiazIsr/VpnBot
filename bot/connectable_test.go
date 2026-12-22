package bot

import (
	"testing"

	"vpnbot/database"
)

// Меню подключения показывает только включённые и не скрытые входы, в порядке
// sort_order. Скрытый вход продолжает работать у тех, кто уже подключён.
func TestConnectableInbounds_SkipsHiddenAndDisabled(t *testing.T) {
	newTestDB(t)
	database.DB.Create(&database.InboundConfig{Tag: "DE-XHTTP", DisplayName: "DE-XHTTP", Protocol: "vless", ListenPort: 2056, Enabled: true, SortOrder: 4})
	database.DB.Create(&database.InboundConfig{Tag: "DE-MSK-XHTTP", DisplayName: "DE-MSK-XHTTP", Protocol: "vless", ListenPort: 2061, Enabled: true, SortOrder: -2})
	database.DB.Create(&database.InboundConfig{Tag: "DE-H2", DisplayName: "DE-H2", Protocol: "vless", ListenPort: 2053, Enabled: true, SortOrder: 1, Hidden: true})
	off := database.InboundConfig{Tag: "XDNS", DisplayName: "XDNS", Protocol: "xdns", ListenPort: 53, SortOrder: 0}
	database.DB.Create(&off)
	database.DB.Model(&off).Update("enabled", false) // default:true игнорирует false при Create

	got := connectableInbounds()
	if len(got) != 2 || got[0].Tag != "DE-MSK-XHTTP" || got[1].Tag != "DE-XHTTP" {
		tags := []string{}
		for _, ib := range got {
			tags = append(tags, ib.Tag)
		}
		t.Fatalf("got %v, want [DE-MSK-XHTTP DE-XHTTP]", tags)
	}
}
