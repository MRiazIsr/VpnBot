package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"vpnbot/database"
	"vpnbot/service"
	"vpnbot/service/dispatcher"
	"vpnbot/service/probe"

	"github.com/gin-gonic/gin"
)

const (
	appMaxBody       = 32 << 10
	appMaxLog        = 256 << 10
	appLogsKept      = 5  // журналов на устройство
	appLoginMaxFails = 20 // неудачных входов в минуту на весь сервис
	appPerHour       = 5  // журналов и кодов на человека, возвратов на отпечаток — в час
)

// appLoginFails — защита кода от подбора. При 39 битах в коде и 20 попытках
// в минуту подбор не успевает за срок жизни кода.
var appLoginFails = dispatcher.NewFailCap(appLoginMaxFails, time.Minute)

// Пределы на запись в базу. SQLite пускает одного писателя: без пределов один
// человек с ключом устройства запросами в цикле занимает базу и задерживает
// остальных, в том числе учёт трафика (service/traffic.go).
var (
	appLogCap     = dispatcher.NewKeyCap(appPerHour, time.Hour) // по человеку
	appCodeCap    = dispatcher.NewKeyCap(appPerHour, time.Hour) // по человеку
	appRestoreCap = dispatcher.NewKeyCap(appPerHour, time.Hour) // по отпечатку
)

func appUserKey(id uint) string { return strconv.FormatUint(uint64(id), 10) }

// RegisterApp вешает маршруты диспетчера для своего приложения
// (service/dispatcher, docs/app-dispatcher-runbook.md). Ключ устройства идёт в
// заголовке Authorization, код — в теле: в адрес и в журналы они не попадают.
func RegisterApp(r *gin.Engine) {
	g := r.Group("/app/v1", appEnabled)
	g.POST("/login", appLogin)

	dev := g.Group("", appDevice)
	dev.POST("/logout", appLogout)
	dev.POST("/log", appLog)

	active := dev.Group("", appActive)
	active.GET("/config", appConfig)
	active.POST("/report", appReport)
	active.POST("/code", appCode)
}

func appError(c *gin.Context, status int, code string) {
	c.AbortWithStatusJSON(status, gin.H{"error": code})
}

// appEnabled: пока владелец не задал APP_HOSTS, раздела как будто нет — та же
// 404, что у зонда и /sub.
func appEnabled(c *gin.Context) {
	if !dispatcher.Ready(dispatcher.SettingsFromEnv(), probe.EnvSecret()) {
		probeNotFound(c)
		return
	}
	c.Header("Cache-Control", "no-store")
}

// appDevice пропускает запрос с ключом не отозванного устройства.
func appDevice(c *gin.Context) {
	key, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	if !ok {
		key = "" // заголовка нет или схема другая
	}
	dev, user, err := dispatcher.Auth(database.DB, probe.EnvSecret(), key, time.Now())
	switch {
	case errors.Is(err, dispatcher.ErrNoDevice):
		appError(c, http.StatusUnauthorized, "no_device")
	case err != nil:
		appError(c, http.StatusInternalServerError, "internal")
	default:
		c.Set("appDevice", dev)
		c.Set("appUser", user)
	}
}

// appActive закрывает всё, что что-то выдаёт или принимает замеры, для
// заблокированных и исчерпавших лимит. Статус в ответе нужен экрану приложения.
func appActive(c *gin.Context) {
	if user := c.MustGet("appUser").(database.User); user.Status != "active" {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "inactive", "status": user.Status})
	}
}

// appJSON читает тело запроса; при негодном сам отвечает 400.
func appJSON(c *gin.Context, dst any) bool {
	body := http.MaxBytesReader(c.Writer, c.Request.Body, appMaxBody)
	if err := json.NewDecoder(body).Decode(dst); err != nil {
		appError(c, http.StatusBadRequest, "bad_request")
		return false
	}
	return true
}

// appLogin меняет код на ключ устройства. Без кода — возврат по отпечатку:
// переустановленное приложение получает новый ключ взамен потерянного.
func appLogin(c *gin.Context) {
	var req struct {
		Code       string `json:"code"`
		DeviceID   string `json:"device_id"`
		Model      string `json:"model"`
		AppVersion string `json:"app_version"`
	}
	if !appJSON(c, &req) {
		return
	}
	if !dispatcher.ValidDeviceID(req.DeviceID) {
		appError(c, http.StatusBadRequest, "bad_request")
		return
	}
	now := time.Now()
	if appLoginFails.Blocked(now) {
		appError(c, http.StatusTooManyRequests, "try_later")
		return
	}

	meta := dispatcher.Meta{Model: req.Model, AppVersion: req.AppVersion}
	var key string
	var err error
	if strings.TrimSpace(req.Code) == "" {
		// Неизвестных отпечатков сюда доходит не больше предела неудач в минуту,
		// поэтому память счётчика ограничена.
		if !appRestoreCap.Allow(req.DeviceID, now) {
			appError(c, http.StatusTooManyRequests, "try_later")
			return
		}
		key, err = dispatcher.Restore(database.DB, probe.EnvSecret(), req.DeviceID, meta, now)
	} else {
		key, err = dispatcher.Login(database.DB, probe.EnvSecret(), req.Code, req.DeviceID, meta, now)
	}
	switch {
	case errors.Is(err, dispatcher.ErrBadCode), errors.Is(err, dispatcher.ErrNoDevice):
		// Неизвестный отпечаток считается так же, как неверный код: его тоже можно перебирать.
		appLoginFails.Fail(now)
		appError(c, http.StatusUnauthorized, "bad_code")
	case err != nil:
		appError(c, http.StatusInternalServerError, "internal")
	default:
		c.JSON(http.StatusOK, gin.H{"device_key": key})
	}
}

func appConfig(c *gin.Context) {
	user := c.MustGet("appUser").(database.User)
	serverIP := os.Getenv("SERVER_IP")
	if serverIP == "" {
		appError(c, http.StatusInternalServerError, "internal")
		return
	}
	var inbounds []database.InboundConfig
	// Пустой список при сбое базы приложение приняло бы за правду и стёрло бы
	// рабочие пути: сбой — это 500.
	if err := database.DB.Where("enabled = ?", true).Order("sort_order").Find(&inbounds).Error; err != nil {
		appError(c, http.StatusInternalServerError, "internal")
		return
	}

	// Ядро приложения — Xray: связку ShadowTLS и hysteria2 из подписки оно не откроет.
	var vless []database.InboundConfig
	for _, ib := range inbounds {
		if ib.Protocol == "vless" {
			vless = append(vless, ib)
		}
	}
	pc := probe.ConfigFromEnv()
	cfg := dispatcher.BuildConfig(
		user, dispatcher.Devices(database.DB, user.ID),
		subscriptionLinks(vless, user, serverIP), service.CallsLinks(),
		pc, probe.BuildTargets(pc, inbounds, probe.LoadExtra(pc.ExtraPath)),
		dispatcher.SettingsFromEnv(),
	)
	if rel, ok := dispatcher.LatestRelease(database.DB); ok {
		cfg.Update.Version = rel.Version
	}
	c.JSON(http.StatusOK, cfg)
}

// appReport принимает замер в ту же таблицу, что и страница-зонд.
func appReport(c *gin.Context) {
	var report probe.Report
	if !appJSON(c, &report) {
		return
	}
	report.Source = "app" // источник знает сервер, а не тот, кто прислал отчёт
	saved, err := probe.Save(database.DB, c.MustGet("appUser").(database.User).ID, report, time.Now())
	switch {
	case errors.Is(err, probe.ErrInvalid):
		appError(c, http.StatusBadRequest, "bad_request")
	case errors.Is(err, probe.ErrRateLimited):
		appError(c, http.StatusTooManyRequests, "try_later")
	case err != nil:
		appError(c, http.StatusInternalServerError, "internal")
	default:
		c.JSON(http.StatusOK, gin.H{"saved": saved})
	}
}

// appCode выдаёт короткий код для входа с другого устройства.
func appCode(c *gin.Context) {
	user := c.MustGet("appUser").(database.User)
	now := time.Now()
	if !appCodeCap.Allow(appUserKey(user.ID), now) {
		appError(c, http.StatusTooManyRequests, "try_later")
		return
	}
	code, err := dispatcher.IssueCode(database.DB, probe.EnvSecret(), user.ID, dispatcher.CodeTTLDevice, now)
	if err != nil {
		appError(c, http.StatusInternalServerError, "internal")
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"code":       dispatcher.FormatCode(code),
		"expires_in": int(dispatcher.CodeTTLDevice / time.Second),
	})
}

func appLogout(c *gin.Context) {
	dev := c.MustGet("appDevice").(database.AppDevice)
	if err := dispatcher.Logout(database.DB, dev.ID, time.Now()); err != nil {
		appError(c, http.StatusInternalServerError, "internal")
		return
	}
	c.JSON(http.StatusOK, gin.H{})
}

// appLog принимает журнал приложения по кнопке «Отправить журнал». У устройства
// остаются appLogsKept последних.
func appLog(c *gin.Context) {
	dev := c.MustGet("appDevice").(database.AppDevice)
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, appMaxLog))
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		appError(c, http.StatusBadRequest, "bad_request")
		return
	}
	now := time.Now()
	// По человеку, а не по устройству: устройств у человека может быть много.
	if !appLogCap.Allow(appUserKey(dev.UserID), now) {
		appError(c, http.StatusTooManyRequests, "try_later")
		return
	}
	entry := database.AppLog{
		DeviceID: dev.ID, UserID: dev.UserID, ReceivedAt: now.UTC(),
		Body: strings.ToValidUTF8(string(raw), "\uFFFD"),
	}
	if err := database.DB.Create(&entry).Error; err != nil {
		appError(c, http.StatusInternalServerError, "internal")
		return
	}
	keep := database.DB.Model(&database.AppLog{}).Select("id").
		Where("device_id = ?", dev.ID).Order("id DESC").Limit(appLogsKept)
	database.DB.Where("device_id = ? AND id NOT IN (?)", dev.ID, keep).Delete(&database.AppLog{})
	c.JSON(http.StatusOK, gin.H{})
}
