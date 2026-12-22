package probe

import (
	"bytes"
	_ "embed"
	"math/rand"
	"sync"
)

// Page и SW — страница-зонд и её service worker. Вшиты в бинарь: страницу
// отдаёт vpnbot, отдельной выкладки на сайт у неё нет.
var (
	//go:embed page/index.html
	Page []byte
	//go:embed page/sw.js
	SW []byte
	// logicJS — логика без DOM. Лежит отдельным файлом, чтобы её проверял тест на
	// node, а человеку уходит одним файлом со страницей: service worker хранит
	// только её.
	//go:embed page/logic.js
	logicJS []byte
)

func init() {
	Page = bytes.Replace(Page, []byte("/*LOGIC_JS*/"), logicJS, 1)
}

var (
	blobOnce sync.Once
	blob     []byte
)

// Blob — файл выкачки. Содержимое случайное: сжимаемый файл прокси ужмёт, и по
// сети пройдёт меньше MinBytes. Зерно постоянное — секретов в файле нет.
func Blob() []byte {
	blobOnce.Do(func() {
		blob = make([]byte, BlobBytes)
		rand.New(rand.NewSource(1)).Read(blob)
	})
	return blob
}
