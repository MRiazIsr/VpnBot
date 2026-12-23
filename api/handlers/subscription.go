package handlers

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"vpnbot/database"
	"vpnbot/service"

	"github.com/gin-gonic/gin"
)

// inSubscription — попадает ли инбаунд в подписки /sub и /sub-ruvds.
// Скрытые (Hidden) не попадают никуда: ни сюда, ни в бот.
// Не попадают (но остаются в боте):
//   - mask и xdns: ссылку с fm / JSON-конфиг понимают только Xray-клиенты
//     (v2rayNG/Happ/Streisand), у части базы Hiddify — строку в подписке они
//     не откроют; раздаются кнопкой в боте;
//   - инбаунды с выходом direct (RU*): российский IP, Instagram/WhatsApp/
//     Telegram через них не работают, а пользователь видит «VPN сломан».
func inSubscription(ib database.InboundConfig) bool {
	if ib.Hidden {
		return false
	}
	if ib.Protocol == "mask" || ib.Protocol == "xdns" {
		return false
	}
	return ib.ExitOutbound != "direct"
}

// subscriptionUserinfo — заголовок для клиентов (Hiddify/Happ показывают
// «потрачено из лимита»). upload — учтённый за историю traffic_daily,
// download — остаток traffic_used: сумма равна счётчику, по которому
// работает лимит. Месяц в стандартный заголовок не помещается — бот/API.
func subscriptionUserinfo(user database.User, upload int64) string {
	download := user.TrafficUsed - upload
	if download < 0 {
		download = 0
	}
	return fmt.Sprintf("upload=%d; download=%d; total=%d", upload, download, user.TrafficLimit)
}

// whitelistConfigs — содержимое ссылки «белый список»: готовые конфиги Xray
// для сетей, где открыты только адреса из белого списка (сейчас — канал XDNS).
// Hidden не смотрим: ссылку нигде не показывают, её выдают вручную.
func whitelistConfigs(inbounds []database.InboundConfig, user database.User) []json.RawMessage {
	out := []json.RawMessage{}
	for _, ib := range inbounds {
		if ib.Protocol != "xdns" {
			continue
		}
		if cfg := service.GenerateXDNSClientConfig(ib, user); cfg != "" {
			out = append(out, json.RawMessage(cfg))
		}
	}
	return out
}

// subscriptionLinks — ссылки подписки /sub: то же получает своё приложение
// (api/handlers/app.go).
func subscriptionLinks(inbounds []database.InboundConfig, user database.User, serverIP string) []string {
	links := []string{}
	for _, ib := range inbounds {
		if !inSubscription(ib) {
			continue
		}
		links = append(links, service.GenerateLinksForInbound(ib, user, serverIP)...)
	}
	return links
}

func GetSubscription() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := c.Param("token")

		var user database.User
		if err := database.DB.Where("subscription_token = ?", token).First(&user).Error; err != nil {
			c.String(404, "Not found")
			return
		}

		if user.Status != "active" {
			c.String(404, "Not found")
			return
		}

		serverIP := os.Getenv("SERVER_IP")
		if serverIP == "" {
			c.String(500, "SERVER_IP is not configured")
			return
		}

		var inbounds []database.InboundConfig
		database.DB.Where("enabled = ?", true).Order("sort_order").Find(&inbounds)

		// /sub/<токен>?wl=1 — отдельная ссылка «белый список»: массив JSON-конфигов
		// Xray (такую подписку понимает Happ). Тот же путь, поэтому nginx сайта и
		// вырезание токена из журналов работают без правок.
		// ?wl=calls — та же ссылка для приложений olcRTC: комнаты сервисов звонков.
		// Happ такой канал не умеет, поэтому формат другой, а путь прежний.
		if c.Query("wl") == "calls" {
			body := service.CallsSubscription()
			if body == nil {
				c.String(404, "Not found")
				return
			}
			c.Data(200, "text/plain; charset=utf-8", body)
			return
		}
		if c.Query("wl") != "" {
			c.Header("Profile-Update-Interval", "6")
			c.Header("Profile-Title", "base64:"+base64.StdEncoding.EncodeToString([]byte("Белый список")))
			c.JSON(200, whitelistConfigs(inbounds, user))
			return
		}

		links := subscriptionLinks(inbounds, user, serverIP)

		body := base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n")))

		c.Header("Content-Type", "text/plain")
		c.Header("Profile-Update-Interval", "6")
		c.Header("Subscription-Userinfo", subscriptionUserinfo(user, service.UserUploadTotal(user.ID)))
		c.String(200, body)
	}
}

// GetSubscriptionRuVDS — подписка с ссылками, указывающими на RuVDS-фронт.
// Используется когда WG-туннель настроен и sing-box работает на RuVDS.
// Существующий /sub/:token остаётся неизменным для backward compat.
func GetSubscriptionRuVDS() gin.HandlerFunc {
	return func(c *gin.Context) {
		token := c.Param("token")

		var user database.User
		if err := database.DB.Where("subscription_token = ?", token).First(&user).Error; err != nil {
			c.String(404, "Not found")
			return
		}

		if user.Status != "active" {
			c.String(404, "Not found")
			return
		}

		ruvdsIP := service.GetRuVDSIP()
		if ruvdsIP == "" {
			c.String(503, "RuVDS not configured")
			return
		}

		var inbounds []database.InboundConfig
		database.DB.Where("enabled = ?", true).Order("sort_order").Find(&inbounds)

		links := []string{}
		for _, ib := range inbounds {
			if !inSubscription(ib) {
				continue
			}
			// Используем RuVDS IP вместо ServerAddress/SERVER_IP — клиент пойдёт на RuVDS.
			ibCopy := ib
			ibCopy.ServerAddress = "" // сбрасываем override чтобы serverAddr-параметр сработал
			links = append(links, service.GenerateLinksForInbound(ibCopy, user, ruvdsIP)...)
		}

		body := base64.StdEncoding.EncodeToString([]byte(strings.Join(links, "\n")))

		c.Header("Content-Type", "text/plain")
		c.Header("Profile-Update-Interval", "6")
		c.Header("Subscription-Userinfo", subscriptionUserinfo(user, service.UserUploadTotal(user.ID)))
		c.String(200, body)
	}
}
