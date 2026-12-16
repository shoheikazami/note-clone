package main

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func registerArticleCreateRoute(auth *gin.RouterGroup, database *gorm.DB) {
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
		if err := database.Create(&article).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create article"})
			return
		}
		if err := database.Preload("User").First(&article, article.ID).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch created article"})
			return
		}

		c.JSON(http.StatusCreated, article)
	})
}

func registerArticleEditRoutes(auth *gin.RouterGroup, database *gorm.DB) {
	auth.PUT("/articles/:id", func(c *gin.Context) {
		articleID, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid article ID"})
			return
		}

		var article Article
		if err := database.First(&article, uint(articleID)).Error; err != nil {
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
		if err := database.Model(&article).Updates(updates).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update article"})
			return
		}

		article.Title = input.Title
		article.Content = input.Content
		article.ImageURL = input.ImageURL
		if err := database.Preload("User").First(&article, article.ID).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch updated article"})
			return
		}
		if err := database.Table("article_likes").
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
		if err := database.First(&article, uint(articleID)).Error; err != nil {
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

		if err := database.Transaction(func(tx *gorm.DB) error {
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
