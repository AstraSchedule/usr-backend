package transfer

import (
	"sync"
	"time"

	"AstraScheduleServerGo/db"
	"AstraScheduleServerGo/model"
)

var cleanupState struct {
	mu   sync.Mutex
	last time.Time
}

// maybeCleanupTransfer 请求触发的懒清理：最多每 10 分钟执行一次，
// 避免每次请求都扫表，也无需后端定时任务。
func maybeCleanupTransfer() {
	cleanupState.mu.Lock()
	if time.Since(cleanupState.last) < 10*time.Minute {
		cleanupState.mu.Unlock()
		return
	}
	cleanupState.last = time.Now()
	cleanupState.mu.Unlock()
	retention := time.Duration(model.Configs.Transfer.EffectiveRetentionDays()) * 24 * time.Hour
	_ = db.CleanupExpiredTransfer(time.Now(), retention)
}
