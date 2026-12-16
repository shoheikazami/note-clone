package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/time/rate"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

// --- Models ---

type User struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Username  string    `gorm:"unique;not null" json:"username"`
	Password  string    `json:"-"` // パスワードはJSONに含めない
	CreatedAt time.Time `json:"created_at"`
}

type AuthInput struct {
	Username string `json:"username" binding:"required,min=3,max=32"`
	Password string `json:"password" binding:"required,min=8,max=72"`
}

type ArticleInput struct {
	Title    string `json:"title" binding:"required,max=200"`
	Content  string `json:"content" binding:"required"`
	ImageURL string `json:"image_url" binding:"max=2048"`
}

type Article struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	ImageURL  string    `json:"image_url"`
	UserID    uint      `json:"user_id"`
	User      User      `gorm:"foreignKey:UserID" json:"user"`
	LikedBy   []User    `gorm:"many2many:article_likes;" json:"-"`
	LikeCount int64     `gorm:"-" json:"like_count"`
	CreatedAt time.Time `json:"created_at"`
}

func isValidImageURL(imageURL string) bool {
	if imageURL == "" {
		return true
	}

	parsedURL, err := url.Parse(imageURL)
	return err == nil &&
		parsedURL.IsAbs() &&
		parsedURL.Host != "" &&
		(strings.EqualFold(parsedURL.Scheme, "http") || strings.EqualFold(parsedURL.Scheme, "https"))
}

func escapeLikeWildcards(value string) string {
	return strings.NewReplacer(
		"!", "!!",
		"%", "!%",
		"_", "!_",
	).Replace(value)
}

// --- JWT Claims ---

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

// --- Database ---

var db *gorm.DB

func initDB() error {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is not set")
	}

	var err error
	db, err = gorm.Open(postgres.Open(dsn), &gorm.Config{TranslateError: true})
	if err != nil {
		return fmt.Errorf("failed to connect database: %w", err)
	}

	// ユーザー、記事、および中間テーブルのマイグレーション
	if err := db.AutoMigrate(&User{}, &Article{}); err != nil {
		return fmt.Errorf("failed to migrate database: %w", err)
	}

	return nil
}

// --- Middleware ---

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
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Authorization header must use the Bearer scheme"})
			c.Abort()
			return
		}
		tokenString := authParts[1]

		claims := &Claims{}
		token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (interface{}, error) {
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

func loginHandler(loginLimiter *loginRateLimiter) gin.HandlerFunc {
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
		if err := db.Where("username = ?", input.Username).First(&user).Error; err != nil {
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

		expirationTime := time.Now().Add(24 * time.Hour)
		claims := &Claims{
			UserID: user.ID,
			RegisteredClaims: jwt.RegisteredClaims{
				ExpiresAt: jwt.NewNumericDate(expirationTime),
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

func registerArticleCreateRoute(auth *gin.RouterGroup) {
	auth.POST("/articles", func(c *gin.Context) {
		var input ArticleInput
		if err := c.ShouldBindJSON(&input); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if !isValidImageURL(input.ImageURL) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Image URL must be an absolute HTTP or HTTPS URL"})
			return
		}

		article := Article{
			Title:    input.Title,
			Content:  input.Content,
			ImageURL: input.ImageURL,
			UserID:   c.MustGet("userID").(uint),
		}
		if err := db.Create(&article).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create article"})
			return
		}
		if err := db.Preload("User").First(&article, article.ID).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch created article"})
			return
		}

		c.JSON(http.StatusCreated, article)
	})
}

func registerArticleEditRoutes(auth *gin.RouterGroup) {
	auth.PUT("/articles/:id", func(c *gin.Context) {
		articleID, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid article ID"})
			return
		}

		var article Article
		if err := db.First(&article, uint(articleID)).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": "Article not found"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch article"})
			return
		}

		if article.UserID != c.MustGet("userID").(uint) {
			c.JSON(http.StatusForbidden, gin.H{"error": "Forbidden"})
			return
		}

		var input ArticleInput
		if err := c.ShouldBindJSON(&input); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if !isValidImageURL(input.ImageURL) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Image URL must be an absolute HTTP or HTTPS URL"})
			return
		}

		updates := map[string]interface{}{
			"title":     input.Title,
			"content":   input.Content,
			"image_url": input.ImageURL,
		}
		if err := db.Model(&article).Updates(updates).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update article"})
			return
		}

		article.Title = input.Title
		article.Content = input.Content
		article.ImageURL = input.ImageURL
		if err := db.Preload("User").First(&article, article.ID).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch updated article"})
			return
		}
		if err := db.Table("article_likes").
			Where("article_id = ?", article.ID).
			Count(&article.LikeCount).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch updated article like count"})
			return
		}
		c.JSON(http.StatusOK, article)
	})

	auth.DELETE("/articles/:id", func(c *gin.Context) {
		articleID, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid article ID"})
			return
		}

		var article Article
		if err := db.First(&article, uint(articleID)).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": "Article not found"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch article"})
			return
		}

		if article.UserID != c.MustGet("userID").(uint) {
			c.JSON(http.StatusForbidden, gin.H{"error": "Forbidden"})
			return
		}

		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&article).Association("LikedBy").Clear(); err != nil {
				return err
			}
			return tx.Delete(&article).Error
		}); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete article"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "Article deleted successfully"})
	})
}

// --- Main ---

func main() {
	if err := initJWTKey(); err != nil {
		log.Fatal(err)
	}

	if err := initDB(); err != nil {
		log.Fatal(err)
	}

	r := gin.Default()
	if err := r.SetTrustedProxies(nil); err != nil {
		log.Fatal(err)
	}
	loginLimiter := newLoginRateLimiter()

	// 疎通確認用
	r.GET("/", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"message": "Note Clone API is running on PostgreSQL!"})
	})

	// ユーザー登録
	r.POST("/signup", func(c *gin.Context) {
		var input AuthInput
		if err := c.ShouldBindJSON(&input); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if len([]byte(input.Password)) > 72 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Password must not exceed 72 bytes"})
			return
		}

		hashedPassword, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		user := User{Username: input.Username, Password: string(hashedPassword)}
		if err := db.Create(&user).Error; err != nil {
			if errors.Is(err, gorm.ErrDuplicatedKey) {
				c.JSON(http.StatusConflict, gin.H{"error": "Username already taken"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create user"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "Signup successful"})
	})

	// ログイン
	r.POST("/login", loginHandler(loginLimiter))

	// 記事取得（キーワード検索対応）
	r.GET("/articles", func(c *gin.Context) {
		var articles []Article
		query := c.Query("q")

		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		limit, _ := strconv.Atoi(c.DefaultQuery("limit", "10"))
		if page < 1 {
			page = 1
		}
		if limit < 1 || limit > 100 {
			limit = 10
		}
		offset := (page - 1) * limit

		dbQuery := db.Preload("User")

		if query != "" {
			searchPattern := "%" + escapeLikeWildcards(query) + "%"
			dbQuery = dbQuery.Where(
				"title ILIKE ? ESCAPE '!' OR content ILIKE ? ESCAPE '!'",
				searchPattern,
				searchPattern,
			)
		}

		if err := dbQuery.Order("created_at desc").Offset(offset).Limit(limit).Find(&articles).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch articles"})
			return
		}

		if len(articles) > 0 {
			articleIDs := make([]uint, len(articles))
			for i := range articles {
				articleIDs[i] = articles[i].ID
			}

			var likeCounts []struct {
				ArticleID uint
				Count     int64
			}
			if err := db.Table("article_likes").
				Select("article_id, COUNT(*) AS count").
				Where("article_id IN ?", articleIDs).
				Group("article_id").
				Scan(&likeCounts).Error; err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch article like counts"})
				return
			}

			likeCountByArticleID := make(map[uint]int64, len(likeCounts))
			for _, likeCount := range likeCounts {
				likeCountByArticleID[likeCount.ArticleID] = likeCount.Count
			}
			for i := range articles {
				articles[i].LikeCount = likeCountByArticleID[articles[i].ID]
			}
		}
		c.JSON(http.StatusOK, articles)
	})

	// 認証が必要なルート
	auth := r.Group("/")
	auth.Use(AuthMiddleware())
	{
		// いいね機能
		auth.POST("/articles/:id/like", func(c *gin.Context) {
			articleID, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid article ID"})
				return
			}
			userID := c.MustGet("userID").(uint)

			var article Article
			if err := db.First(&article, uint(articleID)).Error; err != nil {
				c.JSON(http.StatusNotFound, gin.H{"error": "Article not found"})
				return
			}

			var user User
			if err := db.First(&user, userID).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
					return
				}
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to find user"})
				return
			}

			// 中間テーブルへ保存
			if err := db.Model(&article).Association("LikedBy").Append(&user); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to like article"})
				return
			}
			c.JSON(http.StatusOK, gin.H{"message": "Liked successfully"})
		})
	}
	registerArticleCreateRoute(auth)
	registerArticleEditRoutes(auth)

	// Render用のポート設定
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	if err := r.Run(":" + port); err != nil {
		log.Fatal(err)
	}
}
