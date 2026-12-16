package main

import (
	"embed"
	"errors"
	"html/template"
	"log"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

//go:embed templates/index.html
var uiFiles embed.FS

var uiTemplate = template.Must(template.ParseFS(uiFiles, "templates/index.html"))

func setupRouter(database *gorm.DB) *gin.Engine {
	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery())
	r.SetHTMLTemplate(uiTemplate)
	if err := r.SetTrustedProxies(nil); err != nil {
		log.Fatal(err)
	}
	loginLimiter := newLoginRateLimiter()

	r.GET("/", func(c *gin.Context) {
		c.HTML(http.StatusOK, "index.html", nil)
	})
	r.GET("/health", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"message": "Note Clone API is running!"})
	})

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
		if err := database.Create(&user).Error; err != nil {
			if errors.Is(err, gorm.ErrDuplicatedKey) {
				c.JSON(http.StatusConflict, gin.H{"error": "Username already taken"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create user"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "Signup successful"})
	})

	r.POST("/login", loginHandler(database, loginLimiter))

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

		dbQuery := database.Preload("User")
		if query != "" {
			searchPattern := "%" + escapeLikeWildcards(query) + "%"
			dbQuery = dbQuery.Where(
				"LOWER(title) LIKE LOWER(?) ESCAPE '!' OR LOWER(content) LIKE LOWER(?) ESCAPE '!'",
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
			if err := database.Table("article_likes").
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

	auth := r.Group("/")
	auth.Use(AuthMiddleware())
	auth.POST("/articles/:id/like", func(c *gin.Context) {
		articleID, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid article ID"})
			return
		}
		userID := c.MustGet("userID").(uint)

		var article Article
		if err := database.First(&article, uint(articleID)).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": "Article not found"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to find article"})
			return
		}

		var user User
		if err := database.First(&user, userID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to find user"})
			return
		}

		if err := database.Model(&article).Association("LikedBy").Append(&user); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to like article"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "Liked successfully"})
	})
	registerArticleCreateRoute(auth, database)
	registerArticleEditRoutes(auth, database)

	return r
}
