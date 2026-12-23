package bot

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"vpnbot/database"
	"vpnbot/service"

	"github.com/gin-gonic/gin"
	tele "gopkg.in/telebot.v3"
)

// Админка мини-аппа: рассылка и действия с людьми. Описание:
// docs/superpowers/specs/2026-12-23-miniapp-admin-design.md.

const (
	adminMaxBody   = 8 << 20 // столько же пропускает nginx на RuVDS
	maxPostText    = 4096    // пределы Telegram, в единицах UTF-16
	maxPostCaption = 1024
	maxPostPhotos  = 10
	maxAddGB       = 1000
)

type miniAdminTemplate struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

// Тексты отдаёт сервер и только админу: на самой странице слова «VPN» быть не должно.
var miniAdminTemplates = []miniAdminTemplate{
	{"VPN упал", "VPN упал, работаем над восстановлением."},
	{"VPN восстановился", "VPN восстановился."},
}

// miniAdmin — то, что нужно админке от запущенного бота.
type miniAdmin struct {
	bot   *tele.Bot
	br    *broadcaster
	apply *applier

	mu      sync.Mutex
	draftID string // показанное админу сообщение; пусто — рассылать нечего
	draft   post
}

// adminPanel — nil, пока бот не подключился к Telegram.
var adminPanel atomic.Pointer[miniAdmin]

// miniAdminHandler выполняет одно действие. Права проверяются каждый раз заново.
func miniAdminHandler(c *gin.Context) {
	user := c.MustGet("miniAppUser").(database.User)
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, adminMaxBody)
	id, ok := initDataUser(os.Getenv("BOT_TOKEN"), c.PostForm("init"), time.Now())
	if !ok || id != user.TelegramID {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	if id != AdminID {
		miniAppNotFound(c)
		return
	}
	c.Header("Cache-Control", "no-store")

	out, err := gin.H(nil), errors.New("Бот ещё подключается к Telegram. Повторите через минуту.")
	if p := adminPanel.Load(); p != nil {
		switch c.PostForm("action") {
		case "people":
			out, err = p.people()
		case "status":
			out, err = p.setStatus(c.PostForm("id"), c.PostForm("status"))
		case "limit":
			out, err = p.addLimit(c.PostForm("id"), c.PostForm("add"))
		case "preview":
			out, err = p.preview(c.PostForm("text"), c.Request.MultipartForm)
		case "send":
			out, err = p.send(c.PostForm("draft"))
		default:
			err = errBadAction
		}
	}
	if err != nil { // 400 на любой отказ: 404 и 5xx nginx заменяет страницей сайта
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, out)
}

var errBadAction = errors.New("Неизвестное действие. Закройте страницу и откройте снова.")

// --- Рассылка ---

// preview присылает сообщение админу и запоминает его: людям уйдёт ровно оно.
func (p *miniAdmin) preview(text string, body *multipart.Form) (gin.H, error) {
	text = strings.TrimSpace(text)
	var files []*multipart.FileHeader
	if body != nil {
		files = body.File["photo"]
	}
	limit := maxPostText
	if len(files) > 0 {
		limit = maxPostCaption
	}
	switch {
	case text == "" && len(files) == 0:
		return nil, errors.New("Введите текст или добавьте картинку.")
	case len(files) > maxPostPhotos:
		return nil, fmt.Errorf("Картинок может быть не больше %d.", maxPostPhotos)
	case len(utf16.Encode([]rune(text))) > limit:
		return nil, fmt.Errorf("Текст слишком длинный: с картинками до %d знаков, без них до %d.", maxPostCaption, maxPostText)
	}
	photos := make([]*tele.Photo, len(files))
	for i, fh := range files {
		data, err := readPhoto(fh)
		if err != nil {
			return nil, err
		}
		photos[i] = &tele.Photo{File: tele.FromReader(bytes.NewReader(data))}
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.draftID = ""
	if err := sendPost(p.bot, &tele.User{ID: AdminID}, text, photos); err != nil {
		log.Printf("bot: broadcast preview failed: %v", err)
		return nil, errors.New("Telegram не принял сообщение. Повторите или измените его.")
	}
	p.draft = post{text: text}
	for _, ph := range photos {
		p.draft.photos = append(p.draft.photos, ph.FileID)
	}
	p.draftID = strconv.FormatInt(time.Now().UnixNano(), 36)
	return gin.H{"draft": p.draftID, "recipients": len(broadcastRecipients())}, nil
}

func readPhoto(fh *multipart.FileHeader) ([]byte, error) {
	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	if t := http.DetectContentType(data); t != "image/jpeg" && t != "image/png" {
		return nil, errors.New("Это не картинка: подойдут JPEG и PNG.")
	}
	return data, nil
}

// send рассылает показанное сообщение. Черновик одноразовый: второе нажатие не
// отправит рассылку ещё раз.
func (p *miniAdmin) send(draftID string) (gin.H, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if draftID == "" || draftID != p.draftID {
		return nil, errors.New("Сначала покажите сообщение себе.")
	}
	n, started := p.br.launch(p.bot, p.draft)
	if !started {
		return nil, errors.New("Предыдущая рассылка ещё идёт. Дождитесь отчёта в чате.")
	}
	p.draftID = ""
	log.Printf("admin: broadcast started, recipients: %d, photos: %d", n, len(p.draft.photos))
	return gin.H{"recipients": n}, nil
}

// --- Люди ---

type miniAdminPerson struct {
	ID     uint   `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"` // active, banned, expired
	Used   int64  `json:"used"`
	Limit  int64  `json:"limit"`
	Self   bool   `json:"self"`
}

func personOf(u database.User) miniAdminPerson {
	name := u.Username
	if u.TelegramUsername != "" {
		name = "@" + u.TelegramUsername
	}
	return miniAdminPerson{ID: u.ID, Name: name, Status: u.Status, Used: u.TrafficUsed, Limit: u.TrafficLimit, Self: u.TelegramID == AdminID}
}

func (p *miniAdmin) people() (gin.H, error) {
	var users []database.User
	if err := database.DB.Order("traffic_used DESC, id").Find(&users).Error; err != nil {
		return nil, errors.New("Не получилось прочитать список людей.")
	}
	out := make([]miniAdminPerson, len(users))
	for i, u := range users {
		out[i] = personOf(u)
	}
	return gin.H{"people": out}, nil
}

func personByID(id string) (user database.User, err error) {
	n, err := strconv.ParseUint(id, 10, 32)
	if err != nil || database.DB.First(&user, n).Error != nil {
		return user, errors.New("Человек не найден. Обновите список.")
	}
	return user, nil
}

// setStatus закрывает доступ (banned) или возвращает закрытый (active).
func (p *miniAdmin) setStatus(id, status string) (gin.H, error) {
	user, err := personByID(id)
	if err != nil {
		return nil, err
	}
	switch {
	case status == "banned" && user.TelegramID == AdminID:
		return nil, errors.New("Себе доступ закрыть нельзя.")
	case status == "banned":
	case status == "active" && user.Status == "banned":
		// Лимит исчерпан: учёт трафика закрыл бы его снова, нужна добавка лимита.
		if user.TrafficLimit > 0 && user.TrafficUsed >= user.TrafficLimit {
			status = "expired"
		}
	default:
		return nil, errBadAction
	}
	hadAccess := user.Status == "active"
	if err := database.DB.Model(&user).Update("status", status).Error; err != nil {
		return nil, errors.New("Не получилось сохранить. Повторите.")
	}
	log.Printf("admin: user %d status %s", user.ID, status)
	if hadAccess || status == "active" { // иначе в настройках ничего не меняется, а связь рвётся у всех
		p.applyAccess(user)
	}
	return gin.H{"person": personOf(user)}, nil
}

// addLimit добавляет гигабайты к лимиту; 0 — снять лимит. Безлимитному добавка
// считается от уже потраченного, иначе доступ закрылся бы сразу.
func (p *miniAdmin) addLimit(id, add string) (gin.H, error) {
	gigabytes, err := strconv.ParseInt(add, 10, 64)
	if err != nil || gigabytes < 0 || gigabytes > maxAddGB {
		return nil, errBadAction
	}
	user, err := personByID(id)
	if err != nil {
		return nil, err
	}
	limit := int64(0)
	if gigabytes > 0 {
		if limit = user.TrafficLimit; limit == 0 {
			limit = user.TrafficUsed
		}
		limit += gigabytes << 30
	}
	revived, err := service.SetUserLimit(&user, limit)
	if err != nil {
		return nil, errors.New("Не получилось сохранить. Повторите.")
	}
	log.Printf("admin: user %d limit %d", user.ID, limit)
	if revived {
		p.applyAccess(user)
	}
	return gin.H{"person": personOf(user)}, nil
}

// applyAccess применяет изменившийся доступ в фоне и меняет человеку кнопку «Меню».
func (p *miniAdmin) applyAccess(user database.User) {
	p.apply.request(true, func(err error) {
		if err != nil {
			log.Printf("admin: apply for user %d failed: %v", user.ID, err)
			text := fmt.Sprintf("⚠️ Доступ для %s изменён в базе, но настройки не применились: %v", personOf(user).Name, err)
			if _, e := p.bot.Send(&tele.User{ID: AdminID}, text); e != nil {
				log.Printf("admin: apply report failed: %v", e)
			}
		}
		if user.TelegramID != 0 {
			setMenuButton(p.bot, user.TelegramID)
		}
	})
}
