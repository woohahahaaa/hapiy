package handler

import (
	"strings"
	"testing"

	"github.com/hapiy/hapiy/internal/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openTokenTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Token{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// TestEnsureDefaultToken covers the fresh-install path: a zero-token system
// gets one enabled "hapiy" key, and nothing else is ever created.
func TestEnsureDefaultToken(t *testing.T) {
	db := openTokenTestDB(t)

	if err := EnsureDefaultToken(db); err != nil {
		t.Fatalf("EnsureDefaultToken: %v", err)
	}
	var tok model.Token
	if err := db.First(&tok, "name = ?", "hapiy").Error; err != nil {
		t.Fatalf("default token not created: %v", err)
	}
	if !strings.HasPrefix(tok.Key, "hk-") || len(tok.Key) != len("hk-")+32 {
		t.Fatalf("unexpected key %q", tok.Key)
	}
	if !tok.Status {
		t.Fatalf("default token must be enabled: %+v", tok)
	}

	// Idempotent: a second call adds nothing.
	if err := EnsureDefaultToken(db); err != nil {
		t.Fatalf("EnsureDefaultToken (2): %v", err)
	}
	var count int64
	db.Model(&model.Token{}).Count(&count)
	if count != 1 {
		t.Fatalf("want 1 token after repeat call, got %d", count)
	}

	// A system that already has any token is left untouched.
	if err := db.Create(&model.Token{Name: "other", Key: generateTokenKey(), Status: true}).Error; err != nil {
		t.Fatalf("seed token: %v", err)
	}
	if err := EnsureDefaultToken(db); err != nil {
		t.Fatalf("EnsureDefaultToken (3): %v", err)
	}
	db.Model(&model.Token{}).Count(&count)
	if count != 2 {
		t.Fatalf("want 2 tokens, got %d", count)
	}
}

// TestGenerateTokenKey pins the format and checks keys are random (no
// repeats across a large sample).
func TestGenerateTokenKey(t *testing.T) {
	const prefix = "hk-"
	seen := make(map[string]bool, 500)
	for i := 0; i < 500; i++ {
		key := generateTokenKey()
		if !strings.HasPrefix(key, prefix) {
			t.Fatalf("key %q missing %q prefix", key, prefix)
		}
		if len(key) != len(prefix)+32 {
			t.Fatalf("key %q has wrong length %d", key, len(key))
		}
		for _, r := range key[len(prefix):] {
			switch {
			case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			default:
				t.Fatalf("key %q has non-alphanumeric rune %q", key, r)
			}
		}
		if seen[key] {
			t.Fatalf("duplicate key %q", key)
		}
		seen[key] = true
	}
}
