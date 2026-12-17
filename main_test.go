package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
)

func setupArticleRouter(t *testing.T) (*gin.Engine, *gorm.DB) {
	t.Helper()
	gin.SetMode(gin.TestMode)

	var (
		testDB *gorm.DB
		err    error
	)
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		testDB, err = gorm.Open(postgres.Open(dsn), &gorm.Config{TranslateError: true})
	} else {
		testDB, err = gorm.Open(sqlite.Open(":memory:"), &gorm.Config{TranslateError: true})
	}
	require.NoError(t, err)

	sqlDB, err := testDB.DB()
	require.NoError(t, err)
	if os.Getenv("TEST_DATABASE_URL") == "" {
		sqlDB.SetMaxOpenConns(1)
	}
	t.Cleanup(func() {
		require.NoError(t, sqlDB.Close())
	})

	require.NoError(t, testDB.AutoMigrate(&User{}, &Article{}))
	if os.Getenv("TEST_DATABASE_URL") != "" {
		require.NoError(t, testDB.Exec("TRUNCATE TABLE article_likes, articles, users RESTART IDENTITY CASCADE").Error)
	}

	previousJWTKey := jwtKey
	jwtKey = []byte("test-secret-key-at-least-32-bytes")
	t.Cleanup(func() {
		jwtKey = previousJWTKey
	})

	return setupRouter(testDB), testDB
}

func requirePostgres(t *testing.T) {
	t.Helper()
	if os.Getenv("TEST_DATABASE_URL") == "" {
		t.Skip("requires PostgreSQL (set TEST_DATABASE_URL)")
	}
}

func createArticleForUser(t *testing.T, database *gorm.DB, username string) Article {
	t.Helper()

	user := User{Username: username, Password: "hashed-password"}
	require.NoError(t, database.Create(&user).Error)

	article := Article{
		Title:   "Original title",
		Content: "Original content",
		UserID:  user.ID,
	}
	require.NoError(t, database.Create(&article).Error)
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

func TestRootServesNoteUIAndHealthEndpoint(t *testing.T) {
	router, _ := setupArticleRouter(t)

	uiResponse := httptest.NewRecorder()
	router.ServeHTTP(uiResponse, httptest.NewRequest(http.MethodGet, "/", nil))
	require.Equal(t, http.StatusOK, uiResponse.Code)
	require.Contains(t, uiResponse.Header().Get("Content-Type"), "text/html")
	require.Contains(t, uiResponse.Body.String(), "<title>余白 | Note</title>")

	healthResponse := httptest.NewRecorder()
	router.ServeHTTP(healthResponse, httptest.NewRequest(http.MethodGet, "/health", nil))
	require.Equal(t, http.StatusOK, healthResponse.Code)
	require.Contains(t, healthResponse.Body.String(), "Note Clone API is running!")
}

func TestUpdateArticleForbiddenForNonOwner(t *testing.T) {
	router, testDB := setupArticleRouter(t)
	article := createArticleForUser(t, testDB, "owner")
	attacker := User{Username: "attacker", Password: "hashed-password"}
	require.NoError(t, testDB.Create(&attacker).Error)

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
	require.NoError(t, testDB.First(&unchanged, article.ID).Error)
	require.Equal(t, article.Title, unchanged.Title)
	require.Equal(t, article.Content, unchanged.Content)
}

func TestDeleteArticleForbiddenForNonOwner(t *testing.T) {
	router, testDB := setupArticleRouter(t)
	article := createArticleForUser(t, testDB, "owner")
	attacker := User{Username: "attacker", Password: "hashed-password"}
	require.NoError(t, testDB.Create(&attacker).Error)

	response := httptest.NewRecorder()
	router.ServeHTTP(response, authorizedRequest(
		http.MethodDelete,
		fmt.Sprintf("/articles/%d", article.ID),
		signedToken(t, attacker.ID),
		nil,
	))

	require.Equal(t, http.StatusForbidden, response.Code)
	require.NoError(t, testDB.First(&Article{}, article.ID).Error)
}

func TestOwnerCanUpdateAndDeleteArticle(t *testing.T) {
	router, testDB := setupArticleRouter(t)
	article := createArticleForUser(t, testDB, "owner")
	var owner User
	require.NoError(t, testDB.First(&owner, article.UserID).Error)
	liker := User{Username: "liker", Password: "hashed-password"}
	require.NoError(t, testDB.Create(&liker).Error)
	require.NoError(t, testDB.Model(&article).Association("LikedBy").Append(&liker))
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
	require.NoError(t, testDB.First(&updated, article.ID).Error)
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
	require.ErrorIs(t, testDB.First(&Article{}, article.ID).Error, gorm.ErrRecordNotFound)
}

func TestOwnerCanDeleteArticleWithLikes(t *testing.T) {
	requirePostgres(t)
	router, testDB := setupArticleRouter(t)
	article := createArticleForUser(t, testDB, "owner")
	liker := User{Username: "liker", Password: "hashed-password"}
	require.NoError(t, testDB.Create(&liker).Error)
	require.NoError(t, testDB.Model(&article).Association("LikedBy").Append(&liker))

	var likeCount int64
	require.NoError(t, testDB.Table("article_likes").Where("article_id = ?", article.ID).Count(&likeCount).Error)
	require.EqualValues(t, 1, likeCount)

	var owner User
	require.NoError(t, testDB.First(&owner, article.UserID).Error)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, authorizedRequest(
		http.MethodDelete,
		fmt.Sprintf("/articles/%d", article.ID),
		signedToken(t, owner.ID),
		nil,
	))

	require.Equal(t, http.StatusOK, response.Code)
	require.ErrorIs(t, testDB.First(&Article{}, article.ID).Error, gorm.ErrRecordNotFound)
	require.NoError(t, testDB.Table("article_likes").Where("article_id = ?", article.ID).Count(&likeCount).Error)
	require.Zero(t, likeCount)
}

func TestCreateArticleReturnsCreatedArticleWithUser(t *testing.T) {
	router, testDB := setupArticleRouter(t)
	user := User{Username: "author", Password: "hashed-password"}
	require.NoError(t, testDB.Create(&user).Error)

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

func TestSignupRejectsShortPasswordAndDuplicateUsername(t *testing.T) {
	router, _ := setupArticleRouter(t)

	sendSignup := func(username, password string) *httptest.ResponseRecorder {
		body, err := json.Marshal(AuthInput{Username: username, Password: password})
		require.NoError(t, err)
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/signup", bytes.NewReader(body)))
		return response
	}

	require.Equal(t, http.StatusBadRequest, sendSignup("new-user", "short").Code)
	require.Equal(t, http.StatusOK, sendSignup("new-user", "long-enough-password").Code)
	require.Equal(t, http.StatusConflict, sendSignup("new-user", "long-enough-password").Code)
}

func TestLoginRejectsDifferentPassword(t *testing.T) {
	router, testDB := setupArticleRouter(t)
	passwordHash, err := bcrypt.GenerateFromPassword([]byte("correct-password"), bcrypt.MinCost)
	require.NoError(t, err)
	user := User{Username: "login-user", Password: string(passwordHash)}
	require.NoError(t, testDB.Create(&user).Error)

	body, err := json.Marshal(AuthInput{Username: user.Username, Password: "different-password"})
	require.NoError(t, err)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/login", bytes.NewReader(body)))
	require.Equal(t, http.StatusUnauthorized, response.Code)
}

func TestListArticlesEscapesWildcardsAndNormalizesLimit(t *testing.T) {
	router, testDB := setupArticleRouter(t)
	user := User{Username: "search-author", Password: "hashed-password"}
	require.NoError(t, testDB.Create(&user).Error)

	for i := range 11 {
		title := fmt.Sprintf("Article %d", i)
		if i == 0 {
			title = "100% literal"
		} else if i == 1 {
			title = "100X literal"
		}
		require.NoError(t, testDB.Create(&Article{
			Title:   title,
			Content: "search content",
			UserID:  user.ID,
		}).Error)
	}

	wildcardResponse := httptest.NewRecorder()
	router.ServeHTTP(wildcardResponse, httptest.NewRequest(http.MethodGet, "/articles?q=%25", nil))
	require.Equal(t, http.StatusOK, wildcardResponse.Code)
	var wildcardArticles []Article
	require.NoError(t, json.Unmarshal(wildcardResponse.Body.Bytes(), &wildcardArticles))
	require.Len(t, wildcardArticles, 1)
	require.Equal(t, "100% literal", wildcardArticles[0].Title)

	limitResponse := httptest.NewRecorder()
	router.ServeHTTP(limitResponse, httptest.NewRequest(http.MethodGet, "/articles?limit=-1", nil))
	require.Equal(t, http.StatusOK, limitResponse.Code)
	var articles []Article
	require.NoError(t, json.Unmarshal(limitResponse.Body.Bytes(), &articles))
	require.Len(t, articles, 10)
}

func TestLikeIsIdempotentAndMissingArticleReturnsNotFound(t *testing.T) {
	router, testDB := setupArticleRouter(t)
	user := User{Username: "liker-user", Password: "hashed-password"}
	require.NoError(t, testDB.Create(&user).Error)
	article := Article{Title: "Liked article", Content: "Content", UserID: user.ID}
	require.NoError(t, testDB.Create(&article).Error)
	token := signedToken(t, user.ID)

	for range 2 {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, authorizedRequest(
			http.MethodPost,
			fmt.Sprintf("/articles/%d/like", article.ID),
			token,
			nil,
		))
		require.Equal(t, http.StatusOK, response.Code)
	}

	var likeCount int64
	require.NoError(t, testDB.Table("article_likes").Where("article_id = ?", article.ID).Count(&likeCount).Error)
	require.EqualValues(t, 1, likeCount)

	missingArticleResponse := httptest.NewRecorder()
	router.ServeHTTP(missingArticleResponse, authorizedRequest(
		http.MethodPost,
		"/articles/999999/like",
		token,
		nil,
	))
	require.Equal(t, http.StatusNotFound, missingArticleResponse.Code)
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
	router, testDB := setupArticleRouter(t)

	passwordHash, err := bcrypt.GenerateFromPassword([]byte("correct-password"), bcrypt.MinCost)
	require.NoError(t, err)
	user := User{Username: "test-account", Password: string(passwordHash)}
	require.NoError(t, testDB.Create(&user).Error)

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
