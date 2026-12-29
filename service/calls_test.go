package service

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestCallsSubscription(t *testing.T) {
	old := CallsSubPath
	t.Cleanup(func() { CallsSubPath = old })
	CallsSubPath = filepath.Join(t.TempDir(), "calls-sub.txt")

	if got := CallsSubscription(); got != nil {
		t.Errorf("файла нет, а подписка выдана: %q", got)
	}

	// Файл без единой ссылки — тот же «канала нет»: пустую подписку не раздаём.
	os.WriteFile(CallsSubPath, []byte("#name: Звонки\n"), 0o600)
	if got := CallsSubscription(); got != nil {
		t.Errorf("ссылок нет, а подписка выдана: %q", got)
	}

	body := "#name: Звонки\n\nolcrtc://mtslink?vp8channel@https://room.test/j/1/2#00ff$stand\n##name: Первый\n"
	os.WriteFile(CallsSubPath, []byte(body), 0o600)
	if got := string(CallsSubscription()); got != body {
		t.Errorf("подписка изменена по дороге: %q", got)
	}
}

// CallsLinks — те же ссылки для своего приложения: только строки olcrtc://, по порядку файла.
func TestCallsLinks(t *testing.T) {
	old := CallsSubPath
	t.Cleanup(func() { CallsSubPath = old })
	CallsSubPath = filepath.Join(t.TempDir(), "calls-sub.txt")

	if got := CallsLinks(); len(got) != 0 {
		t.Errorf("файла нет, а ссылки выданы: %q", got)
	}

	const first, second = "olcrtc://mtslink?vp8channel@https://room.test/j/1/2#00ff$Первый стенд", "olcrtc://salutejazz?datachannel@code:pass#11ee"
	for name, tc := range map[string]struct {
		body string
		want []string
	}{
		"поля и пустые строки":   {"#name: Звонки\n\n" + second + "\n##name: Второй\n\n" + first + "\n##comment: был olcrtc://old\n", []string{second, first}},
		"переводы строк Windows": {"#name: Звонки\r\n\r\n" + first + "\r\n##name: Первый\r\n  " + second + " \r\n", []string{first, second}},
		"без перевода в конце":   {first, []string{first}},
		"только поля":            {"#name: Звонки\n##comment: был olcrtc://old\n", nil},
	} {
		if err := os.WriteFile(CallsSubPath, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := CallsLinks(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %q, ждали %q", name, got, tc.want)
		}
	}
}
