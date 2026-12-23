package probe

import (
	"strings"
	"testing"
)

// Страница вшита в бинарь. Тест ловит пустой или чужой файл и расхождение
// названий способов замера между сервером и страницей.
func TestPage_Embedded(t *testing.T) {
	page := string(Page)
	// Российский профиль страница сама не распознаёт: о VPN спрашиваем человека.
	for _, want := range []string{`id="vpn-on"`, `id="vpn-off"`, "VPN в приложении"} {
		if !strings.Contains(page, want) {
			t.Errorf("в странице нет вопроса о VPN: %s", want)
		}
	}
	// Тип сети телефон браузеру обычно не сообщает (iPhone — никогда): первый же
	// замер из России пришёл с домашнего Wi-Fi под видом оператора. Спрашиваем человека.
	for _, want := range []string{`id="net-mobile"`, `id="net-wifi"`, `"cellular"`, `"wifi"`, "function ready"} {
		if !strings.Contains(page, want) {
			t.Errorf("в странице нет вопроса о сети: %s", want)
		}
	}
	if strings.Contains(page, "navigator.connection") {
		t.Error("страница определяет тип сети сама: navigator.connection есть не на всех телефонах")
	}
	for _, want := range []string{"Проверка связи", "serviceWorker", "localStorage", "no-referrer",
		`"` + ModeBytes + `"`, `"` + ModeReach + `"`, `"` + ModeKnock + `"`, `"` + ModeImg + `"`,
		`"` + KindTunnel + `"`, `"` + KindRU + `"`, `"` + KindWorld + `"`} {
		if !strings.Contains(page, want) {
			t.Errorf("в странице нет %s", want)
		}
	}
	// Отчёт уходит по относительному адресу: страница живёт под /check/<ключ>/.
	for _, want := range []string{`"targets"`, `"report"`, `"sw.js"`} {
		if !strings.Contains(page, want) {
			t.Errorf("страница не обращается к %s", want)
		}
	}
	// Логика без DOM лежит в отдельном файле и вшивается при старте.
	if strings.Contains(page, "LOGIC_JS") || !strings.Contains(page, "function createQueue") || !strings.Contains(page, "function runDirect") {
		t.Error("в страницу не вшита логика из page/logic.js")
	}
	if sw := string(SW); !strings.Contains(sw, "caches") || !strings.Contains(sw, "respondWith") {
		t.Error("service worker не кэширует страницу")
	}
}

func TestBlob_SizeAndStable(t *testing.T) {
	a, b := Blob(), Blob()
	if len(a) != BlobBytes || &a[0] != &b[0] {
		t.Errorf("Blob: %d байт, ждали %d, один и тот же срез при повторе", len(a), BlobBytes)
	}
}
