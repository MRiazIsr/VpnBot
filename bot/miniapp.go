package bot

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
	"vpnbot/database"
	"vpnbot/service"
	"vpnbot/service/probe"

	"github.com/gin-gonic/gin"
	"github.com/skip2/go-qrcode"
	tele "gopkg.in/telebot.v3"
)

// Мини-апп: доступ, подключение и серверы на одной странице внутри Telegram.
// Описание: docs/superpowers/specs/2026-12-23-miniapp-design.md. Лежит в пакете
// bot, чтобы доступ и список серверов считали те же функции, что и ответы в чате.

const (
	initDataTTL     = time.Hour
	initDataMaxBody = 8 << 10
)

//go:embed miniapp/index.html
var miniAppPage []byte

type miniAppServer struct {
	Name string `json:"name"`
	Link string `json:"link"`
	QR   []byte `json:"qr"` // PNG; в JSON уходит как base64
}

type miniAppData struct {
	Note    string          `json:"note"` // почему доступ закрыт; пусто — доступ действует
	Month   int64           `json:"month"`
	Used    int64           `json:"used"`  // за всё время: с этим числом сравнивается лимит
	Limit   int64           `json:"limit"` // 0 = безлимит
	Sub     string          `json:"sub"`   // пусто, пока подписка не открывается из России
	SubQR   []byte          `json:"sub_qr"`
	Add     string          `json:"add"` // адрес этой же страницы для браузера: там она открывает Happ
	Servers []miniAppServer `json:"servers"`
	// Запас под белые списки; пусто — канала нет. WL понимает Happ, Calls — приложения olcRTC.
	WL      string `json:"wl"`
	WLQR    []byte `json:"wl_qr"`
	WLAdd   string `json:"wl_add"`
	Calls   string `json:"calls"`
	CallsQR []byte `json:"calls_qr"`
	// Готовые тексты рассылки. Есть только у админа: по ним страница показывает админку.
	Admin []miniAdminTemplate `json:"admin,omitempty"`
}

// miniAppURL — личный адрес страницы; пусто, если мини-апп выключен. Ключ тот же,
// что у страницы-зонда: он прячет раздел от посторонних, а доступ даёт подпись
// initData.
func miniAppURL(user database.User) string {
	host := probe.CleanHost(os.Getenv("MINIAPP_HOST"))
	key := probe.Key(probe.EnvSecret(), user.ID)
	if _, ok := probe.ParseKey(probe.EnvSecret(), key); host == "" || !ok {
		return ""
	}
	return "https://" + host + "/app/" + key + "/"
}

// miniAppRow — строка с кнопкой мини-аппа; пусто, если он выключен. Только под
// сообщением: из нижней клавиатуры Telegram присылает странице пустую initData.
func miniAppRow(rm *tele.ReplyMarkup, user database.User) []tele.Row {
	u := miniAppURL(user)
	if u == "" {
		return nil
	}
	return []tele.Row{rm.Row(rm.WebApp("📱 Всё на одном экране", &tele.WebApp{URL: u}))}
}

// setMenuButton ставит кнопку «Меню» у поля ввода: человеку с доступом она
// открывает мини-апп, остальным — список команд. Сами команды работают у всех.
func setMenuButton(b *tele.Bot, tgID int64) {
	var button interface{} = tele.MenuButtonDefault
	if user, err := activeUser(tgID); err == nil {
		if u := miniAppURL(user); u != "" {
			button = &tele.MenuButton{Type: tele.MenuButtonWebApp, Text: "📱 Открыть", WebApp: &tele.WebApp{URL: u}}
		}
	}
	if err := b.SetMenuButton(&tele.User{ID: tgID}, button); err != nil {
		log.Printf("bot: menu button for %d failed: %v", tgID, err)
	}
}

// syncMenuButtons расставляет кнопки всем, удалённым тоже: Telegram помнит кнопку,
// поэтому после закрытия доступа и выключения мини-аппа её надо вернуть.
func syncMenuButtons(b *tele.Bot) {
	var ids []int64
	database.DB.Unscoped().Model(&database.User{}).Where("telegram_id <> 0").Distinct().Pluck("telegram_id", &ids)
	for _, id := range ids {
		setMenuButton(b, id)
	}
}

// RegisterMiniApp вешает маршруты мини-аппа.
func RegisterMiniApp(r *gin.Engine) {
	g := r.Group("/app/:key", miniAppGate)
	g.GET("/", miniAppIndex)
	g.POST("/data", miniAppDataHandler)
	g.POST("/admin", miniAdminHandler)
}

func miniAppNotFound(c *gin.Context) {
	c.String(http.StatusNotFound, "Not found")
	c.Abort()
}

// miniAppGate отвечает 404, как будто раздела нет, на всё, кроме ключа живого
// человека. Заблокированного пропускает: страница покажет ему причину.
func miniAppGate(c *gin.Context) {
	id, ok := probe.ParseKey(probe.EnvSecret(), c.Param("key"))
	var user database.User
	if os.Getenv("MINIAPP_HOST") == "" || !ok || database.DB.First(&user, id).Error != nil {
		miniAppNotFound(c)
		return
	}
	c.Set("miniAppUser", user)
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Robots-Tag", "noindex, nofollow")
}

func miniAppIndex(c *gin.Context) {
	base := ""
	if os.Getenv("SUBSCRIPTION_HOST") != "" {
		base = buildSubURL("")
	}
	baseJS, _ := json.Marshal(base) // json экранирует и </script>
	c.Header("Cache-Control", "no-cache")
	c.Header("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; connect-src 'self'; base-uri 'none'; form-action 'none'")
	c.Data(http.StatusOK, "text/html; charset=utf-8", bytes.Replace(miniAppPage, []byte("/*SUB_BASE*/"), baseJS, 1))
}

func miniAppDataHandler(c *gin.Context) {
	user := c.MustGet("miniAppUser").(database.User)
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, initDataMaxBody))
	id, ok := initDataUser(os.Getenv("BOT_TOKEN"), string(body), time.Now())
	if err != nil || !ok || id != user.TelegramID {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, collectMiniApp(user))
}

func collectMiniApp(user database.User) miniAppData {
	month := service.UserMonthTraffic(user.ID, service.CurrentMonth())
	d := miniAppData{Month: month.Up + month.Down, Used: user.TrafficUsed, Limit: user.TrafficLimit}
	if user.TelegramID == AdminID {
		d.Admin = miniAdminTemplates
	}
	if _, err := activeUser(user.TelegramID); err != nil {
		d.Note = err.Error()
		return d
	}
	if os.Getenv("SUBSCRIPTION_HOST") != "" {
		d.Sub = buildSubURL(user.SubscriptionToken)
		d.SubQR, _ = qrcode.Encode(d.Sub, qrcode.Medium, 256)
		d.Add = "#add=" + user.SubscriptionToken
		// Та же подписка с ?wl=…: api/handlers/subscription.go. Скрытый вход xdns считается.
		var xdns int64
		database.DB.Model(&database.InboundConfig{}).Where("enabled = ? AND protocol = ?", true, "xdns").Count(&xdns)
		if xdns > 0 {
			d.WL = d.Sub + "?wl=1"
			d.WLQR, _ = qrcode.Encode(d.WL, qrcode.Medium, 256)
			d.WLAdd = d.Add + "&wl=1"
		}
		if service.CallsSubscription() != nil {
			d.Calls = d.Sub + "?wl=calls"
			d.CallsQR, _ = qrcode.Encode(d.Calls, qrcode.Medium, 256)
		}
	}
	for _, ib := range connectableInbounds() {
		addr := linkServerAddr(ib)
		if ib.Protocol == "xdns" || addr == "" { // xdns раздаётся файлом, в чате
			continue
		}
		link := service.GenerateLinkForInbound(ib, user, addr)
		if link == "" {
			continue
		}
		name := ib.DisplayName
		if ib.Protocol == "mask" {
			name += " (Happ)"
		}
		qr, _ := qrcode.Encode(link, qrcode.Medium, 256) // не влезла в QR — останется ссылка
		d.Servers = append(d.Servers, miniAppServer{Name: name, Link: link, QR: qr})
	}
	return d
}

// initDataUser проверяет подпись initData и возвращает Telegram ID человека.
// https://core.telegram.org/bots/webapps#validating-data-received-via-the-mini-app
func initDataUser(token, initData string, now time.Time) (int64, bool) {
	q, err := url.ParseQuery(initData)
	if err != nil || token == "" { // с пустым токеном подпись сделает кто угодно
		return 0, false
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		if k != "hash" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	lines := make([]string, len(keys))
	for i, k := range keys {
		lines[i] = k + "=" + q.Get(k)
	}
	want := hex.EncodeToString(hmacSHA256(hmacSHA256([]byte("WebAppData"), token), strings.Join(lines, "\n")))
	if !hmac.Equal([]byte(want), []byte(q.Get("hash"))) {
		return 0, false
	}
	signed, err := strconv.ParseInt(q.Get("auth_date"), 10, 64)
	if err != nil || now.Sub(time.Unix(signed, 0)) > initDataTTL {
		return 0, false
	}
	var user struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(q.Get("user")), &user); err != nil || user.ID == 0 {
		return 0, false
	}
	return user.ID, true
}

func hmacSHA256(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}
