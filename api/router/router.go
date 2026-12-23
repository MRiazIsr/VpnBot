package router

import (
	"errors"
	"os"
	"vpnbot/api/handlers"
	"vpnbot/api/middleware"
	"vpnbot/bot"

	"github.com/gin-gonic/gin"
)

// JWTSecret читает секрет подписи токенов из окружения. Запасного значения в
// коде нет: с ним админский токен выпустил бы любой, кто читал репозиторий.
func JWTSecret() ([]byte, error) {
	secret := os.Getenv("JWT_SECRET")
	if len(secret) < 32 {
		return nil, errors.New("JWT_SECRET is required and must be at least 32 bytes (see .env.example)")
	}
	return []byte(secret), nil
}

func SetupRouter(r *gin.Engine, jwtSecret []byte) {

	r.Use(middleware.CORS())

	api := r.Group("/api")
	{
		api.POST("/login", handlers.Login(jwtSecret))

		auth := api.Group("/")
		auth.Use(middleware.Auth(jwtSecret), middleware.NumericID())
		{
			// Users
			auth.GET("/users", handlers.GetUsers())
			auth.PUT("/users/:id/status", handlers.UpdateUserStatus())
			auth.PUT("/users/:id/limit", handlers.UpdateUserLimit())
			auth.DELETE("/users/:id", handlers.DeleteUser())
			auth.POST("/users/sync", handlers.SyncUsers())

			// Config reload
			auth.POST("/reload", handlers.ReloadConfig())

			// Inbounds
			auth.GET("/inbounds/sni-presets", handlers.GetSNIPresets())
			auth.GET("/inbounds/rules", handlers.GetInboundRules())
			auth.GET("/inbounds", handlers.GetInbounds())
			auth.POST("/inbounds", handlers.CreateInbound())
			auth.PUT("/inbounds/:id", handlers.UpdateInbound())
			auth.DELETE("/inbounds/:id", handlers.DeleteInbound())
			auth.PUT("/inbounds/:id/toggle", handlers.ToggleInbound())
			auth.GET("/inbounds/validate-sni", handlers.ValidateSNI())

			// Stats
			auth.GET("/stats", handlers.GetStats())
			auth.GET("/traffic/users", handlers.GetTrafficUsers())
			auth.GET("/traffic/users/:id", handlers.GetTrafficUser())
			auth.GET("/traffic/inbounds", handlers.GetTrafficInbounds())
			auth.GET("/probes", handlers.GetProbes())

			// Network (Firewall + Port Forwarding + Connectivity)
			auth.GET("/network/status", handlers.GetNetworkStatus())
			auth.GET("/network/firewall/info", handlers.GetFirewallInfo())
			auth.GET("/network/firewall/rules", handlers.GetFirewallRules())
			auth.POST("/network/firewall/rules", handlers.OpenFirewallPort())
			auth.DELETE("/network/firewall/rules", handlers.CloseFirewallPort())
			auth.GET("/network/forwards/info", handlers.GetPortForwardInfo())
			auth.GET("/network/forwards/rules", handlers.GetForwardRules())
			auth.POST("/network/forwards/rules", handlers.AddForwardRule())
			auth.DELETE("/network/forwards/rules", handlers.RemoveForwardRule())
			auth.POST("/network/ping", handlers.PingPort())
			auth.GET("/network/check-all", handlers.CheckAllPorts())

			// Telemt (MTProto proxy)
			auth.GET("/telemt/config", handlers.GetTelemetConfig())
			auth.POST("/telemt/config", handlers.UpdateTelemetConfig())
			auth.POST("/telemt/setup", handlers.SetupTelemet())
			auth.POST("/telemt/stop", handlers.StopTelemet())
			auth.GET("/telemt/status", handlers.GetTelemetStatus())
			auth.GET("/telemt/users", handlers.GetTelemetUsers())
			auth.POST("/telemt/sync", handlers.SyncTelemetUsers())

			// WireGuard tunnel (RuVDS ↔ Hetzner)
			auth.GET("/wireguard/config", handlers.GetWireGuardConfig())
			auth.PUT("/wireguard/config", handlers.UpdateWireGuardConfig())
			auth.POST("/wireguard/setup", handlers.SetupWireGuard())
			auth.POST("/wireguard/restart", handlers.RestartWireGuard())
			auth.POST("/wireguard/stop", handlers.StopWireGuard())
			auth.GET("/wireguard/status", handlers.GetWireGuardStatus())

			// Sing-box mirror on RuVDS
			auth.POST("/singbox/ruvds/setup", handlers.SetupSingboxRuVDS())
			auth.POST("/singbox/ruvds/reload", handlers.ReloadSingboxRuVDS())
			auth.POST("/singbox/ruvds/start", handlers.StartSingboxRuVDS())
			auth.POST("/singbox/ruvds/stop", handlers.StopSingboxRuVDS())
			auth.GET("/singbox/ruvds/status", handlers.GetSingboxRuVDSStatus())
			auth.GET("/singbox/ruvds/config", handlers.PreviewSingboxRuVDSConfig())
			auth.GET("/singbox/ruvds/logs", handlers.GetSingboxRuVDSLogs())
			auth.POST("/singbox/ruvds/rollback", handlers.RollbackRuVDSSingbox())

			// Xray finalmask-сайдкар на RuVDS
			auth.POST("/xray/ruvds/setup", handlers.SetupXrayRuVDS())
			auth.POST("/xray/ruvds/reload", handlers.ReloadXrayRuVDS())
			auth.POST("/xray/ruvds/start", handlers.StartXrayRuVDS())
			auth.POST("/xray/ruvds/stop", handlers.StopXrayRuVDS())
			auth.GET("/xray/ruvds/status", handlers.GetXrayRuVDSStatus())
			auth.GET("/xray/ruvds/config", handlers.PreviewXrayRuVDSConfig())
			auth.GET("/xray/ruvds/logs", handlers.GetXrayRuVDSLogs())

			// XDNS-канал на Hetzner (локальный Xray)
			auth.POST("/xray/xdns/setup", handlers.SetupXrayXDNS())
			auth.POST("/xray/xdns/reload", handlers.ReloadXrayXDNS())
			auth.POST("/xray/xdns/start", handlers.StartXrayXDNS())
			auth.POST("/xray/xdns/stop", handlers.StopXrayXDNS())
			auth.GET("/xray/xdns/status", handlers.GetXrayXDNSStatus())
			auth.GET("/xray/xdns/config", handlers.PreviewXrayXDNSConfig())
			auth.GET("/xray/xdns/logs", handlers.GetXrayXDNSLogs())

			// Telemt mirror on RuVDS
			auth.POST("/telemt/ruvds/setup", handlers.SetupTelemtRuVDS())
			auth.POST("/telemt/ruvds/reload", handlers.ReloadTelemtRuVDS())
			auth.POST("/telemt/ruvds/start", handlers.StartTelemtRuVDS())
			auth.POST("/telemt/ruvds/stop", handlers.StopTelemtRuVDS())
			auth.GET("/telemt/ruvds/status", handlers.GetTelemtRuVDSStatus())
			auth.GET("/telemt/ruvds/logs", handlers.GetTelemtRuVDSLogs())
			auth.GET("/telemt/ruvds/diagnose", handlers.DiagnoseTelemtRuVDS())
			auth.POST("/telemt/ruvds/upgrade", handlers.UpgradeTelemtRuVDS())
		}
	}

	// Public subscription endpoints
	r.GET("/sub/:token", handlers.GetSubscription())            // Hetzner-направленная (backward compat)
	r.GET("/sub-ruvds/:token", handlers.GetSubscriptionRuVDS()) // RuVDS-направленная (новая)

	// Страница-зонд: замеры из сети пользователя (service/probe)
	handlers.RegisterProbe(r)

	// Диспетчер для своего приложения (service/dispatcher)
	handlers.RegisterApp(r)

	// Мини-апп бота: страница и данные по подписи Telegram
	bot.RegisterMiniApp(r)
}
