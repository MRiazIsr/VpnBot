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

// KeyCap — предел событий на один ключ (человека, отпечаток) за окно, в памяти.
// Стоит на всём, что пишет в базу по запросу приложения: SQLite пускает одного
// писателя, и частая запись задерживает остальных, в том числе учёт трафика.
type KeyCap struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	entries map[string]keyCapEntry
}

type keyCapEntry struct {
	start time.Time // первое событие окна
	n     int
}

func NewKeyCap(max int, window time.Duration) *KeyCap {
	return &KeyCap{max: max, window: window, entries: map[string]keyCapEntry{}}
}

// Allow засчитывает событие и говорит, уложилось ли оно в предел. Отказ не
// засчитывается: окно он не продлевает.
func (c *KeyCap) Allow(key string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Просроченное убираем на каждом вызове: память не растёт от разовых ключей.
	for k, e := range c.entries {
		if now.Sub(e.start) >= c.window {
			delete(c.entries, k)
		}
	}
	e, ok := c.entries[key]
	if !ok {
		e.start = now
	}
	if e.n >= c.max {
		return false
	}
	e.n++
	c.entries[key] = e
	return true
}
