package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

func setupArticleRouter(t *testing.T) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	testDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{TranslateError: true})
	require.NoError(t, err)
	db = testDB
	require.NoError(t, db.AutoMigrate(&User{}, &Article{}))

	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, sqlDB.Close())
	})

	previousJWTKey := jwtKey
	jwtKey = []byte("test-secret-key-at-least-32-bytes")
	t.Cleanup(func() {
		jwtKey = previousJWTKey
	})

	router := gin.New()
	auth := router.Group("/")
	auth.Use(AuthMiddleware())
	registerArticleCreateRoute(auth)
	registerArticleEditRoutes(auth)
	return router
}

func createArticleForUser(t *testing.T, username string) Article {
	t.Helper()

	user := User{Username: username, Password: "hashed-password"}
	require.NoError(t, db.Create(&user).Error)

	article := Article{
		Title:   "Original title",
		Content: "Original content",
		UserID:  user.ID,
	}
	require.NoError(t, db.Create(&article).Error)
	return article
}

func signedToken(t *testing.T, userID uint) string {
	t.Helper()

	claims := &Claims{
		UserID: userID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(jwtKey)
	require.NoError(t, err)
	return token
}

func authorizedRequest(method, path, token string, body []byte) *http.Request {
	request := httptest.NewRequest(method, path, bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	return request
}

func TestUpdateArticleForbiddenForNonOwner(t *testing.T) {
	router := setupArticleRouter(t)
	article := createArticleForUser(t, "owner")
	attacker := User{Username: "attacker", Password: "hashed-password"}
	require.NoError(t, db.Create(&attacker).Error)

	body, err := json.Marshal(ArticleInput{Title: "Changed title", Content: "Changed content"})
	require.NoError(t, err)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, authorizedRequest(
		http.MethodPut,
		fmt.Sprintf("/articles/%d", article.ID),
		signedToken(t, attacker.ID),
		body,
	))

	require.Equal(t, http.StatusForbidden, response.Code)
	var unchanged Article
	require.NoError(t, db.First(&unchanged, article.ID).Error)
	require.Equal(t, article.Title, unchanged.Title)
	require.Equal(t, article.Content, unchanged.Content)
}

func TestDeleteArticleForbiddenForNonOwner(t *testing.T) {
	router := setupArticleRouter(t)
	article := createArticleForUser(t, "owner")
	attacker := User{Username: "attacker", Password: "hashed-password"}
	require.NoError(t, db.Create(&attacker).Error)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, authorizedRequest(
		http.MethodDelete,
		fmt.Sprintf("/articles/%d", article.ID),
		signedToken(t, attacker.ID),
		nil,
	))

	require.Equal(t, http.StatusForbidden, response.Code)
	require.NoError(t, db.First(&Article{}, article.ID).Error)
}

func TestOwnerCanUpdateAndDeleteArticle(t *testing.T) {
	router := setupArticleRouter(t)
	article := createArticleForUser(t, "owner")
	var owner User
	require.NoError(t, db.First(&owner, article.UserID).Error)
	liker := User{Username: "liker", Password: "hashed-password"}
	require.NoError(t, db.Create(&liker).Error)
	require.NoError(t, db.Model(&article).Association("LikedBy").Append(&liker))
	token := signedToken(t, owner.ID)

	body, err := json.Marshal(ArticleInput{
		Title:   "Updated title",
		Content: "Updated content",
	})
	require.NoError(t, err)
	updateResponse := httptest.NewRecorder()
	router.ServeHTTP(updateResponse, authorizedRequest(
		http.MethodPut,
		fmt.Sprintf("/articles/%d", article.ID),
		token,
		body,
	))
	require.Equal(t, http.StatusOK, updateResponse.Code)

	var updated Article
	require.NoError(t, db.First(&updated, article.ID).Error)
	require.Equal(t, "Updated title", updated.Title)
	require.Equal(t, "Updated content", updated.Content)

	var updatedResponse Article
	require.NoError(t, json.Unmarshal(updateResponse.Body.Bytes(), &updatedResponse))
	require.Equal(t, owner.ID, updatedResponse.User.ID)
	require.Equal(t, owner.Username, updatedResponse.User.Username)
	require.EqualValues(t, 1, updatedResponse.LikeCount)

	deleteResponse := httptest.NewRecorder()
	router.ServeHTTP(deleteResponse, authorizedRequest(
		http.MethodDelete,
		fmt.Sprintf("/articles/%d", article.ID),
		token,
		nil,
	))
	require.Equal(t, http.StatusOK, deleteResponse.Code)
	require.ErrorIs(t, db.First(&Article{}, article.ID).Error, gorm.ErrRecordNotFound)
}

func TestOwnerCanDeleteArticleWithLikes(t *testing.T) {
	router := setupArticleRouter(t)
	article := createArticleForUser(t, "owner")
	liker := User{Username: "liker", Password: "hashed-password"}
	require.NoError(t, db.Create(&liker).Error)
	require.NoError(t, db.Model(&article).Association("LikedBy").Append(&liker))

	var likeCount int64
	require.NoError(t, db.Table("article_likes").Where("article_id = ?", article.ID).Count(&likeCount).Error)
	require.EqualValues(t, 1, likeCount)

	var owner User
	require.NoError(t, db.First(&owner, article.UserID).Error)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, authorizedRequest(
		http.MethodDelete,
		fmt.Sprintf("/articles/%d", article.ID),
		signedToken(t, owner.ID),
		nil,
	))

	require.Equal(t, http.StatusOK, response.Code)
	require.ErrorIs(t, db.First(&Article{}, article.ID).Error, gorm.ErrRecordNotFound)
	require.NoError(t, db.Table("article_likes").Where("article_id = ?", article.ID).Count(&likeCount).Error)
	require.Zero(t, likeCount)
}

func TestCreateArticleReturnsCreatedArticleWithUser(t *testing.T) {
	router := setupArticleRouter(t)
	user := User{Username: "author", Password: "hashed-password"}
	require.NoError(t, db.Create(&user).Error)

	body, err := json.Marshal(ArticleInput{
		Title:   "New article",
		Content: "Article content",
	})
	require.NoError(t, err)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, authorizedRequest(
		http.MethodPost,
		"/articles",
		signedToken(t, user.ID),
		body,
	))

	require.Equal(t, http.StatusCreated, response.Code)
	var created Article
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &created))
	require.NotZero(t, created.ID)
	require.Equal(t, user.ID, created.UserID)
	require.Equal(t, user.ID, created.User.ID)
	require.Equal(t, user.Username, created.User.Username)
}

func TestLoginRateLimitIsPerUsername(t *testing.T) {
	limiter := newLoginRateLimiter()

	for range 5 {
		require.True(t, limiter.CanAttemptUsername("Account"))
		require.True(t, limiter.RecordFailedUsername("Account"))
	}

	require.False(t, limiter.CanAttemptUsername("account"))
	require.True(t, limiter.CanAttemptUsername("another-account"))
}

func TestLoginRateLimitCountsOnlyFailedAttempts(t *testing.T) {
	router := setupArticleRouter(t)
	router.POST("/login", loginHandler(newLoginRateLimiter()))

	passwordHash, err := bcrypt.GenerateFromPassword([]byte("correct-password"), bcrypt.MinCost)
	require.NoError(t, err)
	user := User{Username: "test-account", Password: string(passwordHash)}
	require.NoError(t, db.Create(&user).Error)

	login := func(password string) *httptest.ResponseRecorder {
		body, err := json.Marshal(AuthInput{Username: user.Username, Password: password})
		require.NoError(t, err)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(body)))
		return response
	}

	for range 5 {
		require.Equal(t, http.StatusOK, login("correct-password").Code)
	}
	for range 5 {
		require.Equal(t, http.StatusUnauthorized, login("wrong-password").Code)
	}

	blockedResponse := login("wrong-password")
	require.Equal(t, http.StatusTooManyRequests, blockedResponse.Code)
	require.Equal(t, "12", blockedResponse.Header().Get("Retry-After"))
	require.Equal(t, http.StatusOK, login("correct-password").Code)
}

func TestLoginRateLimiterBoundsTrackedUsernames(t *testing.T) {
	limiter := newLoginRateLimiter()

	for i := range maxTrackedLoginUsernames + 1 {
		require.True(t, limiter.RecordFailedUsername(fmt.Sprintf("account-%d", i)))
	}

	require.Len(t, limiter.clients, maxTrackedLoginUsernames)
	require.True(t, limiter.CanAttemptUsername("account-0"))
}

func TestEscapeLikeWildcards(t *testing.T) {
	require.Equal(t, "100!%!_!! match", escapeLikeWildcards("100%_! match"))
}
