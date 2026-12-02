package model

// PendingSettlement 保存已返回给客户端的实际用量和价格快照。独立于用户和账单表，
// 因此余额行锁或计费事务超时不会阻止交接。成功入账时在同一事务删除。
type PendingSettlement struct {
	RequestID string `gorm:"column:request_id;type:varchar(64);primaryKey"`
	Snapshot  []byte `gorm:"column:snapshot;type:bytea;not null"`
}
