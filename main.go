package main

import (
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"strings"
	"time"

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

// --- Database ---

func initDB() (*gorm.DB, error) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return nil, errors.New("DATABASE_URL is not set")
	}

	database, err := gorm.Open(postgres.Open(dsn), &gorm.Config{TranslateError: true})
	if err != nil {
		return nil, fmt.Errorf("failed to connect database: %w", err)
	}

	// ユーザー、記事、および中間テーブルのマイグレーション
	if err := database.AutoMigrate(&User{}, &Article{}); err != nil {
		return nil, fmt.Errorf("failed to migrate database: %w", err)
	}

	return database, nil
}

func main() {
	if err := initJWTKey(); err != nil {
		log.Fatal(err)
	}

	database, err := initDB()
	if err != nil {
		log.Fatal(err)
	}

	r := setupRouter(database)

	// Render用のポート設定
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	if err := r.Run(":" + port); err != nil {
		log.Fatal(err)
	}
}
