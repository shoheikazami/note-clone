package main

import (
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/time/rate"
	"gorm.io/gorm"
)

type Claims struct {
	UserID uint `json:"user_id"`
	jwt.RegisteredClaims
}

var jwtKey []byte

const minJWTSecretLength = 32
const maxTrackedLoginUsernames = 10000

func initJWTKey() error {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		return errors.New("JWT_SECRET is not set")
	}
	if len([]byte(secret)) < minJWTSecretLength {
		return errors.New("JWT_SECRET must be at least 32 bytes for HS256")
	}

	jwtKey = []byte(secret)
	return nil
}

func AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Authorization header is required"})
			c.Abort()
			return
		}
		authParts := strings.Fields(authHeader)
		if len(authParts) != 2 || !strings.EqualFold(authParts[0], "Bearer") {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Authorization header must use the ******"})
			c.Abort()
			return
		}

		claims := &Claims{}
		token, err := jwt.ParseWithClaims(authParts[1], claims, func(token *jwt.Token) (interface{}, error) {
			if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
				return nil, errors.New("unexpected signing method")
			}
			return jwtKey, nil
		}, jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}))

		if err != nil || !token.Valid {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid token"})
			c.Abort()
			return
		}

		c.Set("userID", claims.UserID)
		c.Next()
	}
}

type loginRateLimitClient struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

type loginRateLimiter struct {
	mu          sync.Mutex
	clients     map[string]*loginRateLimitClient
	lastCleanup time.Time
}

func newLoginRateLimiter() *loginRateLimiter {
	return &loginRateLimiter{
		clients: make(map[string]*loginRateLimitClient),
	}
}

func (l *loginRateLimiter) limiterForUsername(username string, create bool) *rate.Limiter {
	now := time.Now()
	key := "user:" + strings.ToLower(username)

	l.mu.Lock()
	defer l.mu.Unlock()

	if now.Sub(l.lastCleanup) >= time.Minute {
		for clientKey, client := range l.clients {
			if now.Sub(client.lastSeen) >= 10*time.Minute {
				delete(l.clients, clientKey)
			}
		}
		l.lastCleanup = now
	}

	client, ok := l.clients[key]
	if !ok {
		if !create {
			return nil
		}
		if len(l.clients) >= maxTrackedLoginUsernames {
			var oldestKey string
			var oldestSeen time.Time
			for clientKey, trackedClient := range l.clients {
				if oldestKey == "" || trackedClient.lastSeen.Before(oldestSeen) {
					oldestKey = clientKey
					oldestSeen = trackedClient.lastSeen
				}
			}
			delete(l.clients, oldestKey)
		}
		client = &loginRateLimitClient{
			limiter: rate.NewLimiter(rate.Limit(1.0/12.0), 5),
		}
		l.clients[key] = client
	}
	client.lastSeen = now
	return client.limiter
}

func (l *loginRateLimiter) CanAttemptUsername(username string) bool {
	limiter := l.limiterForUsername(username, false)
	return limiter == nil || limiter.Tokens() >= 1
}

func (l *loginRateLimiter) RecordFailedUsername(username string) bool {
	return l.limiterForUsername(username, true).Allow()
}

func loginHandler(database *gorm.DB, loginLimiter *loginRateLimiter) gin.HandlerFunc {
	return func(c *gin.Context) {
		var input AuthInput
		if err := c.ShouldBindJSON(&input); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if len([]byte(input.Password)) > 72 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Password must not exceed 72 bytes"})
			return
		}
		canAttempt := loginLimiter.CanAttemptUsername(input.Username)

		var user User
		if err := database.Where("username = ?", input.Username).First(&user).Error; err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to find user"})
				return
			}
			if !canAttempt || !loginLimiter.RecordFailedUsername(input.Username) {
				c.Header("Retry-After", "12")
				c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many login attempts"})
				return
			}
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid username or password"})
			return
		}

		if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(input.Password)); err != nil {
			if !canAttempt || !loginLimiter.RecordFailedUsername(input.Username) {
				c.Header("Retry-After", "12")
				c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many login attempts"})
				return
			}
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid username or password"})
			return
		}

		claims := &Claims{
			UserID: user.ID,
			RegisteredClaims: jwt.RegisteredClaims{
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(24 * time.Hour)),
			},
		}
		token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
		tokenString, err := token.SignedString(jwtKey)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create token"})
			return
		}

		c.JSON(http.StatusOK, gin.H{"token": tokenString})
	}
}
