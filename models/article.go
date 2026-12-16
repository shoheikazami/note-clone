package models

import (
	"time" // これが必要
)

type Article struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	Title     string    `json:"title"`
	Content   string    `json:"content"`
	ImageURL  string    `json:"image_url"`
	UserID    uint      `json:"user_id"`
	User      User      `gorm:"foreignKey:UserID" json:"user"`
	LikedBy   []User    `gorm:"many2many:article_likes;" json:"liked_by"`
	CreatedAt time.Time `json:"created_at"`
}