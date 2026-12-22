package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"vpnbot/database"
	"vpnbot/service"

	"github.com/gin-gonic/gin"
)

// ruvdsRedirectedPorts — порты, которые nftables PREROUTING на RuVDS уже
// перенаправляет другим сервисам (backhaul relay, telemt, VK TURN и т.д.) —
// см. "Global Constraints" в docs/superpowers/plans/2026-09-09-xray-mask-ruvds.md.
// Порт mask-инбаунда не должен совпадать ни с одним из них.
var ruvdsRedirectedPorts = map[int]bool{
	2053: true, 2054: true, 2055: true, 2056: true, 2057: true, 2058: true,
	4443: true, 8444: true, 8447: true, 9443: true,
}

func trimInboundStrings(input *database.InboundConfig) {
	input.Tag = strings.TrimSpace(input.Tag)
	input.DisplayName = strings.TrimSpace(input.DisplayName)
	input.Protocol = strings.TrimSpace(input.Protocol)
	input.TLSType = strings.TrimSpace(input.TLSType)
	input.SNI = strings.TrimSpace(input.SNI)
	input.CertPath = strings.TrimSpace(input.CertPath)
	input.KeyPath = strings.TrimSpace(input.KeyPath)
	input.Transport = strings.TrimSpace(input.Transport)
	input.ServiceName = strings.TrimSpace(input.ServiceName)
	input.UserType = strings.TrimSpace(input.UserType)
	input.Flow = strings.TrimSpace(input.Flow)
	input.ServerAddress = strings.TrimSpace(input.ServerAddress)
	input.EntryAddresses = strings.TrimSpace(input.EntryAddresses)
	input.RealityPrivateKey = strings.TrimSpace(input.RealityPrivateKey)
	input.RealityPublicKey = strings.TrimSpace(input.RealityPublicKey)
	input.Fingerprint = strings.TrimSpace(input.Fingerprint)
	input.MaskInnerTag = strings.TrimSpace(input.MaskInnerTag)
	input.MaskJSON = strings.TrimSpace(input.MaskJSON)
}

// validateInboundCombination проверяет совместимость полей инбаунда.
// Возвращает текст ошибки или пустую строку если всё ок.
func validateInboundCombination(input *database.InboundConfig) string {
	// engine=xray: вход на Xray на RuVDS. Он умеет только VLESS + Reality
	// поверх TCP или XHTTP (см. service/xrayentry.go).
	if input.Engine != "" && input.Engine != "xray" {
		return "Engine must be empty or 'xray'"
	}
	if input.Engine == "xray" {
		if input.Protocol != "" && input.Protocol != "vless" {
			return "Engine 'xray' requires protocol 'vless'"
		}
		if input.TLSType != "" && input.TLSType != "reality" {
			return "Engine 'xray' requires tls_type 'reality'"
		}
		if input.Transport != "" && input.Transport != "xhttp" {
			return "Engine 'xray' supports only TCP (empty transport) or 'xhttp'"
		}
	}

	// hysteria2: только certificate, user_type=hy2, без transport и flow
	if input.Protocol == "hysteria2" {
		if input.TLSType != "" && input.TLSType != "certificate" {
			return "Hysteria2 requires tls_type 'certificate'"
		}
		if input.UserType != "" && input.UserType != "hy2" {
			return "Hysteria2 requires user_type 'hy2'"
		}
		if input.Transport != "" {
			return "Hysteria2 does not support transport"
		}
		if input.Flow != "" {
			return "Hysteria2 does not support flow"
		}
	}

	// flow=xtls-rprx-vision только с TCP (transport пустой) и user_type=legacy
	if input.Flow != "" {
		if input.Transport != "" {
			return "Flow (XTLS-Vision) only works with TCP (empty transport)"
		}
		if input.UserType != "" && input.UserType != "legacy" {
			return "Flow (XTLS-Vision) requires user_type 'legacy'"
		}
	}

	// transport != "" требует user_type=new (без flow)
	if input.Transport != "" {
		if input.UserType == "legacy" {
			return "Transport '" + input.Transport + "' requires user_type 'new' (legacy adds flow which is incompatible)"
		}
	}

	return ""
}

// validateMaskInbound — проверки для Protocol="mask". Возвращает текст
// ошибки или "". Сбрасывает ExitOutbound: маршрут решает внутренний инбаунд.
func validateMaskInbound(input *database.InboundConfig) string {
	if input.ListenPort == 0 {
		return "listen_port is required for mask"
	}
	if ruvdsRedirectedPorts[input.ListenPort] {
		return "listen_port is redirected by RuVDS nftables PREROUTING; choose another port"
	}
	if input.MaskInnerTag == "" {
		return "mask_inner_tag is required for mask"
	}
	if err := service.ValidateMaskJSON(input.MaskJSON); err != nil {
		return "mask_json: " + err.Error()
	}
	var inner database.InboundConfig
	if err := database.DB.Where("tag = ?", input.MaskInnerTag).First(&inner).Error; err != nil {
		return "mask_inner_tag: inbound not found"
	}
	if inner.Protocol != "vless" || inner.Transport != "" {
		return "mask_inner_tag must point to a vless inbound over plain TCP"
	}
	if !inner.Enabled {
		return "mask_inner_tag: inner inbound is disabled"
	}
	// Exit решает внутренний инбаунд; у маски своего маршрута нет.
	input.ExitOutbound = ""
	return ""
}

// validateXDNSInboundHandler — проверки xdns-инбаунда при create/update.
func validateXDNSInboundHandler(input *database.InboundConfig) string {
	if err := service.ValidateXDNSInbound(*input); err != nil {
		return err.Error()
	}
	// exit решает freedom-аутбаунд самого XDNS; ExitOutbound не нужен.
	input.ExitOutbound = ""
	return ""
}

// enabledMasksPointingAt — enabled mask-инбаунды, чей mask_inner_tag
// указывает на tag. excludeID (0 — не исключать) — сам инбаунд, если это
// маска и мы проверяем её же обновление.
func enabledMasksPointingAt(tag string, excludeID uint) []database.InboundConfig {
	var masks []database.InboundConfig
	q := database.DB.Where("protocol = ? AND enabled = ? AND mask_inner_tag = ?", "mask", true, tag)
	if excludeID != 0 {
		q = q.Where("id != ?", excludeID)
	}
	q.Find(&masks)
	return masks
}

// maskDependencyError — текст 400-ошибки, когда операция сломала бы работающую
// маску (удаление/выключение/переименование inner-инбаунда, на который она указывает).
func maskDependencyError(masks []database.InboundConfig) string {
	tags := make([]string, 0, len(masks))
	for _, m := range masks {
		tags = append(tags, m.Tag)
	}
	return fmt.Sprintf("inbound is used by enabled mask inbound(s): %s", strings.Join(tags, ", "))
}

func GetSNIPresets() gin.HandlerFunc {
	return func(c *gin.Context) {
		type sniEntry struct {
			Domain      string `json:"domain"`
			Description string `json:"description"`
		}
		type sniGroup struct {
			Provider string     `json:"provider"`
			Entries  []sniEntry `json:"entries"`
		}

		c.JSON(http.StatusOK, []sniGroup{
			{
				Provider: "VK",
				Entries: []sniEntry{
					{Domain: "pp.userapi.com", Description: "CDN фото — максимальный трафик, каждый аватар/фото на VK"},
					{Domain: "sun.userapi.com", Description: "CDN медиа — видео, документы, вложения"},
					{Domain: "push.vk.com", Description: "Push-уведомления — долгие соединения выглядят нормально"},
					{Domain: "stats.vk.com", Description: "Аналитика/телеметрия — фоновый шум"},
				},
			},
			{
				Provider: "Yandex",
				Entries: []sniEntry{
					{Domain: "yastatic.net", Description: "CDN статики — JS/CSS/шрифты, максимальный трафик среди Яндекса"},
					{Domain: "avatars.mds.yandex.net", Description: "CDN аватаров и изображений всех сервисов Яндекса"},
					{Domain: "strm.yandex.net", Description: "Стриминг — Кинопоиск, Яндекс Музыка, длинные соединения"},
					{Domain: "an.yandex.ru", Description: "Рекламная сеть — высокий трафик на каждой странице с рекламой"},
				},
			},
			{
				Provider: "Sber",
				Entries: []sniEntry{
					{Domain: "cdn.sberbank.ru", Description: "CDN статических ресурсов — максимальный трафик Сбера"},
					{Domain: "app.sber.ru", Description: "Платформа приложений — Let's Encrypt сертификат"},
					{Domain: "salute.sber.ru", Description: "AI/умный дом — Let's Encrypt, высокий трафик"},
				},
			},
		})
	}
}

func GetInboundRules() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{
			"transports": []gin.H{
				{
					"value":       "",
					"label":       "TCP (прямое подключение)",
					"description": "Стандартный режим. Поддерживает XTLS-Vision (flow). Требует user_type=legacy.",
					"user_type":   "legacy",
					"flow":        "xtls-rprx-vision",
				},
				{
					"value":       "http",
					"label":       "HTTP/2",
					"description": "Мультиплексирование через HTTP/2. Может блокироваться ML-DPI. Требует user_type=new.",
					"user_type":   "new",
					"flow":        "",
				},
				{
					"value":       "httpupgrade",
					"label":       "HTTPUpgrade (HTTP/1.1)",
					"description": "HTTP/1.1 Upgrade — обходит ML-детекцию РКН, которая нацелена на HTTP/2. Рекомендуется при блокировках. Требует user_type=new. Поле service_name = path.",
					"user_type":   "new",
					"flow":        "",
				},
				{
					"value":       "grpc",
					"label":       "gRPC",
					"description": "Маскировка под gRPC API. Требует user_type=new. Поле service_name = имя сервиса.",
					"user_type":   "new",
					"flow":        "",
				},
				{
					"value":       "ws",
					"label":       "WebSocket",
					"description": "HTTP/1.1 WebSocket. Менее защищён чем httpupgrade. Требует user_type=new. Поле service_name = path.",
					"user_type":   "new",
					"flow":        "",
				},
				{
					"value":       "xhttp",
					"label":       "XHTTP (SplitHTTP)",
					"description": "Разделяет upload/download на отдельные HTTP-соединения. Максимально устойчив к ML-DPI. Требует sing-box-extended. Требует user_type=new. Поле service_name = path.",
					"user_type":   "new",
					"flow":        "",
				},
			},
			"protocols": []gin.H{
				{
					"value":     "vless",
					"label":     "VLESS",
					"tls_types": []string{"reality", "certificate"},
				},
				{
					"value":     "hysteria2",
					"label":     "Hysteria2",
					"tls_types": []string{"certificate"},
					"forced":    gin.H{"user_type": "hy2", "transport": "", "flow": ""},
				},
			},
		})
	}
}

func GetInbounds() gin.HandlerFunc {
	return func(c *gin.Context) {
		var inbounds []database.InboundConfig
		database.DB.Order("sort_order").Find(&inbounds)
		c.JSON(http.StatusOK, inbounds)
	}
}

type createInboundRequest struct {
	database.InboundConfig
	AutoOpenFirewall bool `json:"auto_open_firewall"`
	AutoAddForward   bool `json:"auto_add_forward"`
}

type actionResult struct {
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

func CreateInbound() gin.HandlerFunc {
	return func(c *gin.Context) {
		var req createInboundRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid input"})
			return
		}

		input := req.InboundConfig
		trimInboundStrings(&input)

		// Validation
		if input.Tag == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Tag is required"})
			return
		}
		if input.Protocol != "vless" && input.Protocol != "hysteria2" && input.Protocol != "shadowtls" && input.Protocol != "mask" && input.Protocol != "xdns" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Protocol must be 'vless', 'hysteria2', 'shadowtls', 'mask', or 'xdns'"})
			return
		}

		switch input.Protocol {
		case "mask":
			if msg := validateMaskInbound(&input); msg != "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": msg})
				return
			}
		case "xdns":
			if msg := validateXDNSInboundHandler(&input); msg != "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": msg})
				return
			}
		case "shadowtls":
		default:
			if err := validateInboundCombination(&input); err != "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": err})
				return
			}
		}

		// Check unique tag
		var count int64
		database.DB.Model(&database.InboundConfig{}).Where("tag = ?", input.Tag).Count(&count)
		if count > 0 {
			c.JSON(http.StatusConflict, gin.H{"error": "Tag already exists"})
			return
		}

		// Check unique port (if non-zero)
		if input.ListenPort != 0 {
			database.DB.Model(&database.InboundConfig{}).Where("listen_port = ?", input.ListenPort).Count(&count)
			if count > 0 {
				c.JSON(http.StatusConflict, gin.H{"error": "Port already in use"})
				return
			}
		}

		// Auto-copy Reality keys from existing inbound if not provided
		if input.TLSType == "reality" && input.RealityPrivateKey == "" {
			var donor database.InboundConfig
			if database.DB.Where("tls_type = ? AND reality_private_key != ''", "reality").First(&donor).Error == nil {
				input.RealityPrivateKey = donor.RealityPrivateKey
				input.RealityPublicKey = donor.RealityPublicKey
				input.RealityShortIDs = donor.RealityShortIDs
			}
		}

		input.IsBuiltin = false
		if err := database.DB.Create(&input).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create inbound"})
			return
		}

		service.GenerateAndReload()

		// Авто-открытие порта и проброс
		if !req.AutoOpenFirewall && !req.AutoAddForward {
			c.JSON(http.StatusCreated, input)
			return
		}

		netProto := service.InboundNetProtocol(input)
		response := gin.H{"inbound": input}

		if req.AutoOpenFirewall && input.ListenPort > 0 {
			result := actionResult{Success: true}
			if err := service.OpenFirewallPort(input.ListenPort, netProto, input.DisplayName); err != nil {
				result.Success = false
				result.Error = err.Error()
			}
			response["firewall_result"] = result
		}

		if req.AutoAddForward && input.ListenPort > 0 {
			result := actionResult{Success: true}
			if err := service.AddForward(input.ListenPort, netProto); err != nil {
				result.Success = false
				result.Error = err.Error()
			}
			response["forward_result"] = result
		}

		c.JSON(http.StatusCreated, response)
	}
}

func UpdateInbound() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")

		var existing database.InboundConfig
		if err := database.DB.First(&existing, id).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "Inbound not found"})
			return
		}

		// Читаем сырое тело отдельно от ShouldBindJSON: bool Enabled=false
		// неотличим от "поле не передано" после декодирования в структуру
		// (нулевое значение), а нам нужно различать это ниже.
		bodyBytes, _ := io.ReadAll(c.Request.Body)
		c.Request.Body = io.NopCloser(bytes.NewReader(bodyBytes))

		var input database.InboundConfig
		if err := c.ShouldBindJSON(&input); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid input"})
			return
		}

		explicitDisable := false
		var rawFields map[string]json.RawMessage
		if json.Unmarshal(bodyBytes, &rawFields) == nil {
			if v, ok := rawFields["enabled"]; ok {
				var enabled bool
				if json.Unmarshal(v, &enabled) == nil && !enabled {
					explicitDisable = true
				}
			}
		}

		trimInboundStrings(&input)

		if input.Protocol != "" && input.Protocol != "vless" && input.Protocol != "hysteria2" && input.Protocol != "shadowtls" && input.Protocol != "mask" && input.Protocol != "xdns" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Protocol must be 'vless', 'hysteria2', 'shadowtls', 'mask', or 'xdns'"})
			return
		}

		effectiveProtocol := input.Protocol
		if effectiveProtocol == "" {
			effectiveProtocol = existing.Protocol
		}

		if effectiveProtocol != "mask" {
			// Меняем сам inner-инбаунд маски (не маску) — если её тег, протокол,
			// транспорт меняются или её явно выключают, а на него ссылается
			// работающая маска, эта маска осталась бы форвардить в никуда (I1).
			if deps := enabledMasksPointingAt(existing.Tag, 0); len(deps) > 0 {
				breaking := (input.Tag != "" && input.Tag != existing.Tag) ||
					(input.Protocol != "" && input.Protocol != existing.Protocol) ||
					(input.Transport != "" && input.Transport != existing.Transport) ||
					explicitDisable
				if breaking {
					c.JSON(http.StatusBadRequest, gin.H{"error": maskDependencyError(deps)})
					return
				}
			}
		}

		switch effectiveProtocol {
		case "mask":
			// Для частичного апдейта берём недостающие поля из existing.
			merged := existing
			if input.ListenPort != 0 {
				merged.ListenPort = input.ListenPort
			}
			if input.MaskInnerTag != "" {
				merged.MaskInnerTag = input.MaskInnerTag
			}
			if input.MaskJSON != "" {
				merged.MaskJSON = input.MaskJSON
			}
			if msg := validateMaskInbound(&merged); msg != "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": msg})
				return
			}
			input.ExitOutbound = ""
		case "xdns":
			// Для частичного апдейта берём недостающие поля из existing.
			merged := existing
			if input.ListenPort != 0 {
				merged.ListenPort = input.ListenPort
			}
			if input.XDNSDomain != "" {
				merged.XDNSDomain = input.XDNSDomain
			}
			if input.XDNSResolvers != "" {
				merged.XDNSResolvers = input.XDNSResolvers
			}
			if msg := validateXDNSInboundHandler(&merged); msg != "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": msg})
				return
			}
			input.ExitOutbound = ""
		case "shadowtls":
		default:
			if err := validateInboundCombination(&input); err != "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": err})
				return
			}
		}

		// Check unique tag if changed
		if input.Tag != "" && input.Tag != existing.Tag {
			var count int64
			database.DB.Model(&database.InboundConfig{}).Where("tag = ? AND id != ?", input.Tag, existing.ID).Count(&count)
			if count > 0 {
				c.JSON(http.StatusConflict, gin.H{"error": "Tag already exists"})
				return
			}
		}

		// Check unique port if changed
		if input.ListenPort != 0 && input.ListenPort != existing.ListenPort {
			var count int64
			database.DB.Model(&database.InboundConfig{}).Where("listen_port = ? AND id != ?", input.ListenPort, existing.ID).Count(&count)
			if count > 0 {
				c.JSON(http.StatusConflict, gin.H{"error": "Port already in use"})
				return
			}
		}

		// Preserve IsBuiltin
		input.IsBuiltin = existing.IsBuiltin
		input.ID = existing.ID

		database.DB.Model(&existing).Updates(input)

		// Updates(struct) пропускает нулевые значения, поэтому exit_outbound
		// для маски и xdns обнуляем явно: маршрут решает внутренний инбаунд
		// (маска) или freedom-аутбаунд самого XDNS.
		if effectiveProtocol == "mask" || effectiveProtocol == "xdns" {
			database.DB.Model(&existing).Update("exit_outbound", "")
		}

		// Reload updated record
		database.DB.First(&existing, id)

		service.GenerateAndReload()

		c.JSON(http.StatusOK, existing)
	}
}

func DeleteInbound() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")

		var existing database.InboundConfig
		if err := database.DB.First(&existing, id).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "Inbound not found"})
			return
		}

		if existing.IsBuiltin {
			c.JSON(http.StatusForbidden, gin.H{"error": "Cannot delete builtin inbound. Disable it instead."})
			return
		}

		if deps := enabledMasksPointingAt(existing.Tag, 0); len(deps) > 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": maskDependencyError(deps)})
			return
		}

		database.DB.Delete(&existing)

		service.GenerateAndReload()

		c.JSON(http.StatusOK, gin.H{"message": "Inbound deleted"})
	}
}

func ToggleInbound() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")

		var existing database.InboundConfig
		if err := database.DB.First(&existing, id).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "Inbound not found"})
			return
		}

		newEnabled := !existing.Enabled

		if existing.Protocol != "mask" && !newEnabled {
			// Отключаем инбаунд — если на него ссылается работающая маска, она
			// осталась бы форвардить на мёртвый порт молча (см. I1).
			if deps := enabledMasksPointingAt(existing.Tag, 0); len(deps) > 0 {
				c.JSON(http.StatusBadRequest, gin.H{"error": maskDependencyError(deps)})
				return
			}
		}
		if existing.Protocol == "mask" && newEnabled {
			// Включаем маску — прогоняем те же проверки, что и при создании/апдейте,
			// иначе toggle обходит validateMaskInbound.
			if msg := validateMaskInbound(&existing); msg != "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": msg})
				return
			}
		}

		existing.Enabled = newEnabled
		database.DB.Model(&existing).Update("enabled", existing.Enabled)

		service.GenerateAndReload()

		c.JSON(http.StatusOK, existing)
	}
}
