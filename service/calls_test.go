package service

import (
	"os"
	"path/filepath"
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
