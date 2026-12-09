package handler

import (
	"crypto/rand"
	"encoding/json"
	"math/big"
	"net/http"

	"github.com/hapiy/hapiy/internal/model"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// EnsureDefaultToken creates the built-in "hapiy" token when the system has
// no tokens at all, so a fresh install always has a usable key to paste into
// an agent. Existing tokens are never touched, and the key is random per
// install (never a shared constant).
func EnsureDefaultToken(db *gorm.DB) error {
	var count int64
	if err := db.Model(&model.Token{}).Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	return db.Create(&model.Token{
		Name:   "hapiy",
		Key:    generateTokenKey(),
		Status: true,
	}).Error
}

func ListTokens(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var tokens []model.Token
		limit := parseInt(c.Query("limit"), 50)
		offset := parseInt(c.Query("offset"), 0)
		var total int64
		if err := db.Model(&model.Token{}).Count(&total).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := db.Find(&tokens).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		// 令牌页面按名称字母表排序（中文按拼音）。
		sortByNameStable(tokens, func(tok model.Token) string { return tok.Name })
		c.JSON(http.StatusOK, gin.H{"data": sliceWindow(tokens, offset, limit), "total": total})
	}
}

func GetToken(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		var token model.Token
		if err := db.First(&token, "id = ?", id).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "token not found"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": token})
	}
}

func CreateToken(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var token model.Token
		if err := c.ShouldBindJSON(&token); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		var count int64
		if err := db.Model(&model.Token{}).Where("name = ?", token.Name).Count(&count).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if count > 0 {
			respondError(c, http.StatusConflict, "TOKEN_NAME_EXISTS", "令牌名称已存在")
			return
		}

		// Generate key if not provided
		if token.Key == "" {
			token.Key = generateTokenKey()
		}

		if err := db.Create(&token).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}

		c.JSON(http.StatusCreated, gin.H{"data": token})
	}
}

func UpdateToken(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		var token model.Token
		if err := db.First(&token, "id = ?", id).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "token not found"})
			return
		}

		if err := c.ShouldBindJSON(&token); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}

		var count int64
		if err := db.Model(&model.Token{}).Where("name = ?", token.Name).Where("id <> ?", id).Count(&count).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if count > 0 {
			respondError(c, http.StatusConflict, "TOKEN_NAME_EXISTS", "令牌名称已存在")
			return
		}

		if err := db.Save(&token).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}

		c.JSON(http.StatusOK, gin.H{"data": token})
	}
}

func DeleteToken(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		if err := db.Delete(&model.Token{}, "id = ?", id).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"message": "token deleted"})
	}
}

func ToggleToken(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		var token model.Token
		if err := db.First(&token, "id = ?", id).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "token not found"})
			return
		}

		token.Status = !token.Status
		if err := db.Save(&token).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}

		c.JSON(http.StatusOK, gin.H{"data": token})
	}
}

func RotateTokenKey(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		var token model.Token
		if err := db.First(&token, "id = ?", id).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "token not found"})
			return
		}

		// Move current key to history
		var history []string
		if token.HistoryKeys != "" {
			json.Unmarshal([]byte(token.HistoryKeys), &history)
		}
		history = append([]string{token.Key}, history...)
		if len(history) > 5 {
			history = history[:5]
		}
		historyJSON, _ := json.Marshal(history)
		token.HistoryKeys = string(historyJSON)

		// Generate new key
		token.Key = generateTokenKey()

		if err := db.Save(&token).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}

		c.JSON(http.StatusOK, gin.H{"data": token})
	}
}

func generateTokenKey() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	result := make([]byte, 32)
	limit := big.NewInt(int64(len(alphabet)))
	for i := range result {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			// crypto/rand does not fail on supported platforms; a silent
			// fallback here would produce a weak key, so fail loudly.
			panic("hapiy: token key generation failed: " + err.Error())
		}
		result[i] = alphabet[n.Int64()]
	}
	return "hk-" + string(result)
}
