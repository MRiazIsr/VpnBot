package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"vpnbot/database"
	"vpnbot/service/probe"

	"github.com/gin-gonic/gin"
)

const (
	probeMaxBody = 16 << 10
	probePauseMs = 2000 // пауза между целями: частые рукопожатия к одному SNI дают заморозку
)

// RegisterProbe вешает публичные маршруты страницы-зонда. Всё, что не прошло
// проверку, отвечает той же 404, что и /sub: раздела как будто нет.
func RegisterProbe(r *gin.Engine) {
	r.GET("/check/blob.bin", probeBlob)

	// Путь без косой черты заведён явно: иначе gin перенаправляет его сам, ещё до
	// проверки ключа, и по ответу 301 раздел виден любому.
	r.GET("/check/:key", probeAccess, func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, "/check/"+c.Param("key")+"/")
	})

	g := r.Group("/check/:key", probeAccess)
	g.GET("/", probePage)
	g.GET("/sw.js", probeSW)
	g.GET("/targets", probeTargets)
	g.POST("/report", probeReport)
}

func probeNotFound(c *gin.Context) {
	c.String(http.StatusNotFound, "Not found")
	c.Abort()
}

// probeAccess пропускает только активного пользователя с ключом, выданным ботом.
func probeAccess(c *gin.Context) {
	cfg := probe.ConfigFromEnv()
	if !cfg.Enabled() {
		probeNotFound(c)
		return
	}
	id, ok := probe.ParseKey(probe.EnvSecret(), c.Param("key"))
	if !ok {
		probeNotFound(c)
		return
	}
	var user database.User
	if err := database.DB.First(&user, id).Error; err != nil || user.Status != "active" {
		probeNotFound(c)
		return
	}
	c.Set("probeUserID", user.ID)
	c.Set("probeConfig", cfg)
	// Ключ стоит в адресе страницы: сторонним целям замера его не показываем.
	c.Header("Referrer-Policy", "no-referrer")
	c.Header("X-Robots-Tag", "noindex, nofollow")
}

func probePage(c *gin.Context) {
	c.Header("Cache-Control", "no-cache")
	c.Data(http.StatusOK, "text/html; charset=utf-8", probe.Page)
}

func probeSW(c *gin.Context) {
	c.Header("Cache-Control", "no-cache")
	c.Data(http.StatusOK, "application/javascript; charset=utf-8", probe.SW)
}

func probeTargets(c *gin.Context) {
	cfg := c.MustGet("probeConfig").(probe.Config)
	var inbounds []database.InboundConfig
	database.DB.Where("enabled = ?", true).Order("sort_order").Find(&inbounds)

	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"targets":   probe.BuildTargets(cfg, inbounds, probe.LoadExtra(cfg.ExtraPath)),
		"profiles":  probe.Profiles(inbounds),
		"min_bytes": probe.MinBytes,
		"pause_ms":  probePauseMs,
	})
}

func probeReport(c *gin.Context) {
	var report probe.Report
	body := http.MaxBytesReader(c.Writer, c.Request.Body, probeMaxBody)
	if err := json.NewDecoder(body).Decode(&report); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad report"})
		return
	}
	report.Source = "page" // источник знает сервер, а не тот, кто прислал отчёт
	saved, err := probe.Save(database.DB, c.MustGet("probeUserID").(uint), report, time.Now())
	switch {
	case errors.Is(err, probe.ErrInvalid):
		c.JSON(http.StatusBadRequest, gin.H{"error": "bad report"})
	case errors.Is(err, probe.ErrRateLimited):
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many runs"})
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "not saved"})
	default:
		c.JSON(http.StatusOK, gin.H{"saved": saved})
	}
}

// probeBlob — файл выкачки без ключа: тот же путь на сайте отдаёт nginx
// статикой, а запрос с другого порта ключ передать не может.
func probeBlob(c *gin.Context) {
	if !probe.ConfigFromEnv().Enabled() {
		probeNotFound(c)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/octet-stream", probe.Blob())
}

// GetProbes — сводка замеров по операторам за ?days= суток (1..90, иначе 7).
func GetProbes() gin.HandlerFunc {
	return func(c *gin.Context) {
		days, err := strconv.Atoi(c.Query("days"))
		if err != nil || days < 1 || days > 90 {
			days = 7
		}
		since := time.Now().AddDate(0, 0, -days)
		c.JSON(http.StatusOK, gin.H{
			"days":      days,
			"operators": probe.Summarize(probe.Load(database.DB, since)),
		})
	}
}
