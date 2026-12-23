package bot

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
	"vpnbot/database"

	tele "gopkg.in/telebot.v3"
)

const (
	// broadcastPause — пауза после каждого получателя (~20 сообщений в секунду).
	broadcastPause = 50 * time.Millisecond
	// broadcastAttempts — сколько раз пробуем отправить одному получателю при 429.
	broadcastAttempts = 3
)

// post — сообщение рассылки: текст и картинки, уже загруженные в Telegram (file_id).
type post struct {
	text   string
	photos []string
}

func (p post) send(b *tele.Bot, to tele.Recipient) error {
	photos := make([]*tele.Photo, len(p.photos)) // новые на каждую отправку: telebot их меняет
	for i, id := range p.photos {
		photos[i] = &tele.Photo{File: tele.File{FileID: id}}
	}
	return sendPost(b, to, p.text, photos)
}

// sendPost отправляет текст, картинку с подписью или альбом. После отправки в
// photos лежат file_id: по ним те же картинки уходят остальным без загрузки.
func sendPost(b *tele.Bot, to tele.Recipient, text string, photos []*tele.Photo) error {
	if len(photos) == 0 {
		_, err := b.Send(to, text)
		return err
	}
	photos[0].Caption = text
	if len(photos) == 1 {
		_, err := b.Send(to, photos[0])
		return err
	}
	album := make(tele.Album, len(photos))
	for i, p := range photos {
		album[i] = p
	}
	_, err := b.SendAlbum(to, album)
	return err
}

// broadcastRecipients — telegram_id действующих пользователей по возрастанию id.
func broadcastRecipients() []int64 {
	var ids []int64
	database.DB.Model(&database.User{}).
		Where("status = ? AND telegram_id <> 0", "active").
		Order("id ASC").Pluck("telegram_id", &ids)
	return ids
}

// sendToAll шлёт p каждому из ids с паузой после каждого получателя.
// На 429 ждёт сколько просит Telegram и повторяет (всего не больше
// broadcastAttempts попыток); любая другая ошибка — получатель в failed.
func sendToAll(b *tele.Bot, ids []int64, p post, sleep func(time.Duration)) (sent, failed int) {
	for _, id := range ids {
		ok := false
		var lastErr error
		for attempt := 1; attempt <= broadcastAttempts; attempt++ {
			err := p.send(b, &tele.User{ID: id})
			if err == nil {
				ok = true
				break
			}
			lastErr = err
			var flood tele.FloodError
			if !errors.As(err, &flood) || attempt == broadcastAttempts {
				break
			}
			sleep(time.Duration(flood.RetryAfter) * time.Second)
		}
		if ok {
			sent++
		} else {
			failed++
			log.Printf("bot: broadcast to %d failed: %v", id, lastErr)
		}
		sleep(broadcastPause)
	}
	return sent, failed
}

// broadcaster не даёт запустить две рассылки одновременно.
// Нулевое значение готово к работе.
type broadcaster struct {
	mu      sync.Mutex
	running bool
}

// start запускает run в новой горутине; false — если рассылка уже идёт.
// Паника в run пишется в лог, признак «идёт» снимается в любом случае.
func (br *broadcaster) start(run func()) bool {
	br.mu.Lock()
	if br.running {
		br.mu.Unlock()
		return false
	}
	br.running = true
	br.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("bot: broadcast panic: %v", r)
			}
			br.mu.Lock()
			br.running = false
			br.mu.Unlock()
		}()
		run()
	}()
	return true
}

// launch запускает рассылку всем действующим, итог присылает админу в чат.
// started == false — предыдущая ещё идёт.
func (br *broadcaster) launch(b *tele.Bot, p post) (recipients int, started bool) {
	ids, admin := broadcastRecipients(), &tele.User{ID: AdminID}
	return len(ids), br.start(func() {
		sent, failed := sendToAll(b, ids, p, time.Sleep)
		if _, err := b.Send(admin, fmt.Sprintf("📨 Рассылка завершена.\n✅ Отправлено: %d\n❌ Ошибок: %d", sent, failed)); err != nil {
			log.Printf("bot: broadcast report failed: %v", err)
		}
	})
}
