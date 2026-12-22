package handlers

import (
	"crypto/subtle"
	"net/http"
	"os"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

type LoginRequest struct {
	Password string `json:"password" binding:"required"`
}

func Login(jwtSecret []byte) gin.HandlerFunc {
	limiter := newLoginLimiter()
	return func(c *gin.Context) {
		ip := c.ClientIP()
		if limiter.blocked(ip, time.Now()) {
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many failed attempts, try again later"})
			return
		}

		var loginReq LoginRequest
		if err := c.ShouldBindJSON(&loginReq); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
			return
		}

		adminPassword := os.Getenv("ADMIN_PASSWORD")
		if adminPassword == "" {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Server admin password not configured"})
			return
		}

		if subtle.ConstantTimeCompare([]byte(loginReq.Password), []byte(adminPassword)) != 1 {
			limiter.fail(ip, time.Now())
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid password"})
			return
		}

		token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
			"admin": true,
			"exp":   time.Now().Add(time.Hour * 24).Unix(),
		})

		tokenString, err := token.SignedString(jwtSecret)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not generate token"})
			return
		}

		c.JSON(http.StatusOK, gin.H{"token": tokenString})
	}
}
