package service

import (
	"math"
	"testing"

	"github.com/hapiy/hapiy/internal/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// TestFlush_interruptedCountsSeparately proves a flush buckets
// "interrupted" rows apart from success/failed: they count towards
// total_requests and keep their consumed tokens/cost, but never touch
// success_count or failed_count. Event rows stay excluded entirely.
func TestFlush_interruptedCountsSeparately(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.UsageCounter{}, &model.UsageStat{}, &model.Log{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}

	writer := &LogWriter{db: db, pending: make([]*model.Log, 0, 8)}
	writer.Write(&model.Log{Status: "success", PromptTokens: 10, CompletionTokens: 5, UseTime: 100, Quota: 0.5})
	writer.Write(&model.Log{Status: "interrupted", Outcome: "client_disconnected", PromptTokens: 4, UseTime: 50, Quota: 0.2})
	writer.Write(&model.Log{Status: "failed"})
	writer.Write(&model.Log{Status: ""}) // event row
	writer.Flush()

	var counter model.UsageCounter
	if err := db.First(&counter, "id = ?", 1).Error; err != nil {
		t.Fatalf("load counter: %v", err)
	}
	if counter.TotalRequests != 3 || counter.SuccessCount != 1 || counter.FailedCount != 1 || counter.InterruptedCount != 1 {
		t.Fatalf("counter buckets = total %d / success %d / failed %d / interrupted %d, want 3/1/1/1",
			counter.TotalRequests, counter.SuccessCount, counter.FailedCount, counter.InterruptedCount)
	}
	if counter.TotalTokens != 19 {
		t.Fatalf("counter total_tokens = %d, want 19", counter.TotalTokens)
	}
	if math.Abs(counter.TotalCost-0.7) > 1e-9 {
		t.Fatalf("counter total_cost = %v, want 0.7", counter.TotalCost)
	}

	var stat model.UsageStat
	if err := db.First(&stat).Error; err != nil {
		t.Fatalf("load usage stat: %v", err)
	}
	if stat.TotalRequests != 3 || stat.SuccessCount != 1 || stat.FailedCount != 1 || stat.InterruptedCount != 1 {
		t.Fatalf("stat buckets = total %d / success %d / failed %d / interrupted %d, want 3/1/1/1",
			stat.TotalRequests, stat.SuccessCount, stat.FailedCount, stat.InterruptedCount)
	}
}
