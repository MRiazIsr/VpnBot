package main

import (
	"io"
	"log"
	"os"
	"strconv"
	"vpnbot/api/router"
	"vpnbot/bot"
	"vpnbot/database"
	"vpnbot/logredact"
	"vpnbot/service"

	"github.com/gin-gonic/gin"
)

func main() {
	log.SetOutput(logredact.NewWriter(os.Stderr, os.Getenv("BOT_TOKEN")))

	// Адреса серверов задаются только окружением — в коде дефолтов нет.
	if os.Getenv("SERVER_IP") == "" {
		log.Fatal("SERVER_IP is required (see .env.example)")
	}
	// До любых побочных действий: иначе цикл перезапусков дёргал бы sing-box.
	jwtSecret, err := router.JWTSecret()
	if err != nil {
		log.Fatal(err)
	}

	database.Init("vpn.db")

	err = service.GenerateAndReload()
	if err != nil {
		log.Println("Error generating initial config:", err)
	}

	// Настройка telemt (MTProto proxy) если включён
	if err := service.SetupTelemet(); err != nil {
		log.Println("Error setting up telemt:", err)
	}

	// Настройка WireGuard-туннеля RuVDS↔Hetzner (если включён в БД)
	if err := service.SetupWireGuard(); err != nil {
		log.Println("Error setting up WireGuard:", err)
	}

	// Состояние sing-box на RuVDS — только чтение. Разворачивать и
	// перезапускать его на старте демона нельзя: см. BootstrapSingboxRuVDS.
	// Полная установка — явным POST /api/singbox/ruvds/setup.
	if err := service.BootstrapSingboxRuVDS(); err != nil {
		log.Println("Error checking sing-box on RuVDS:", err)
	}

	// Установка telemt на RuVDS (если TelemetConfig.RuVDSEnabled)
	if err := service.SetupTelemtRuVDS(); err != nil {
		log.Println("Error setting up telemt on RuVDS:", err)
	}

	botToken := os.Getenv("BOT_TOKEN")
	var adminID int64
	if envAdminID := os.Getenv("ADMIN_ID"); envAdminID != "" {
		if parsed, err := strconv.ParseInt(envAdminID, 10, 64); err == nil {
			adminID = parsed
		}
	}

	// Фоновый учёт трафика: Hetzner каждые 10 с, RuVDS каждые 60 с.
	// Не зависит ни от Telegram, ни от наличия токена.
	service.StartTrafficPolling()

	if botToken != "" {
		go bot.Start(botToken, adminID)
	} else {
		log.Println("BOT_TOKEN not set, skipping bot start")
	}

	r := newEngine(os.Stdout, os.Stderr, botToken)
	// Перед API стоит только Caddy на этой же машине: адрес клиента берём из
	// его заголовка, а не из заголовка, который прислал сам клиент.
	if err := r.SetTrustedProxies([]string{"127.0.0.1"}); err != nil {
		log.Fatal(err)
	}
	router.SetupRouter(r, jwtSecret)

	// Только loopback: снаружи API отдаёт Caddy. На всех адресах его достал бы
	// клиент VPN через публичный адрес сервера, который правила sing-box не закрывают.
	log.Println("Server starting on 127.0.0.1:8085")
	if err := r.Run("127.0.0.1:8085"); err != nil {
		log.Fatal("Failed to start server:", err)
	}
}

// newEngine — gin.Default(), который пишет через logredact: журнал запросов,
// отладочные строки gin и Recovery печатают путь вместе с токеном подписки.
func newEngine(out, errOut io.Writer, botToken string) *gin.Engine {
	gin.DefaultWriter = logredact.NewWriter(out, botToken)
	gin.DefaultErrorWriter = logredact.NewWriter(errOut, botToken)
	return gin.Default()
}
