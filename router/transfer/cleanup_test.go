package transfer

import (
	"testing"
	"time"

	"AstraScheduleServerGo/db"
	"AstraScheduleServerGo/model/dbTable"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCleanupExpiredTransfer(t *testing.T) {
	oss := newFakeOSS(t)
	setupTransferTest(t, oss)
	conn := db.GetDB()
	now := time.Now()
	old := now.Add(-25 * time.Hour)
	expired := &dbTable.TransferSession{Namespace: "default", HostDeviceID: 1, TicketHash: "cleanup-ticket", CodeHash: "cleanup-code", ExpiresAt: old, CreatedAt: old}
	active := &dbTable.TransferSession{Namespace: "default", HostDeviceID: 1, TicketHash: "active-ticket", CodeHash: "active-code", ExpiresAt: now.Add(time.Hour), CreatedAt: old}
	require.NoError(t, conn.Create(expired).Error)
	require.NoError(t, conn.Create(active).Error)
	require.NoError(t, conn.Create(&dbTable.TransferSessionParticipant{SessionID: expired.ID, DeviceID: 1, JoinedAt: old, LastSeenAt: old}).Error)
	stale := &dbTable.TransferItem{Namespace: "default", SessionID: expired.ID, SenderDeviceID: 1, ReceiverDeviceID: 2, ObjectKey: "cleanup/stale", FileName: "stale.txt", Size: 1, CreatedAt: old}
	confirmed := &dbTable.TransferItem{Namespace: "default", SessionID: expired.ID, SenderDeviceID: 1, ReceiverDeviceID: 2, ObjectKey: "cleanup/confirmed", FileName: "confirmed.txt", Size: 1, Uploaded: true, CreatedAt: old}
	fresh := &dbTable.TransferItem{Namespace: "default", SessionID: active.ID, SenderDeviceID: 1, ReceiverDeviceID: 2, ObjectKey: "cleanup/fresh", FileName: "fresh.txt", Size: 1, CreatedAt: now}
	require.NoError(t, conn.Create(stale).Error)
	require.NoError(t, conn.Create(confirmed).Error)
	require.NoError(t, conn.Create(fresh).Error)
	require.NoError(t, db.CleanupExpiredTransfer(now, 14*24*time.Hour))
	var count int64
	require.NoError(t, conn.Model(&dbTable.TransferSession{}).Where("id = ?", expired.ID).Count(&count).Error)
	assert.Zero(t, count)
	require.NoError(t, conn.Model(&dbTable.TransferSession{}).Where("id = ?", active.ID).Count(&count).Error)
	assert.Equal(t, int64(1), count)
	require.NoError(t, conn.Model(&dbTable.TransferSessionParticipant{}).Where("session_id = ?", expired.ID).Count(&count).Error)
	assert.Zero(t, count)
	require.NoError(t, conn.Model(&dbTable.TransferItem{}).Where("object_key = ?", "cleanup/stale").Count(&count).Error)
	assert.Zero(t, count)
	require.NoError(t, conn.Model(&dbTable.TransferItem{}).Where("object_key = ?", "cleanup/confirmed").Count(&count).Error)
	assert.Equal(t, int64(1), count)
	require.NoError(t, conn.Model(&dbTable.TransferItem{}).Where("object_key = ?", "cleanup/fresh").Count(&count).Error)
	assert.Equal(t, int64(1), count)
}
