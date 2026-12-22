package probe

import (
	"os/exec"
	"testing"
)

// Очередь отчётов, порядок прогона и service worker — самая хрупкая часть
// страницы. Проверяются на node, без браузера: сценарии лежат в testdata.
func TestPageJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node не установлен: логика страницы не проверена")
	}
	for _, script := range []string{"testdata/logic_test.js", "testdata/sw_test.js"} {
		if out, err := exec.Command(node, script).CombinedOutput(); err != nil {
			t.Errorf("%s: %v\n%s", script, err, out)
		}
	}
}
