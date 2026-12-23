package dispatcher

import (
	"sync"
	"time"
)

// FailCap — общий на весь сервис предел неудач за окно. Предела «с адреса»
// здесь быть не может: запросы приходят через nginx сайта, адрес человека он
// не передаёт, и такой предел закрыл бы вход всем сразу.
type FailCap struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	start  time.Time // начало текущего окна
	fails  int
}

func NewFailCap(max int, window time.Duration) *FailCap {
	return &FailCap{max: max, window: window}
}

// Fail засчитывает неудачу. Первая неудача после конца окна открывает новое.
func (c *FailCap) Fail(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Sub(c.start) >= c.window {
		c.start, c.fails = now, 0
	}
	c.fails++
}

// Blocked — набран ли предел в текущем окне.
func (c *FailCap) Blocked(now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return now.Sub(c.start) < c.window && c.fails >= c.max
}
