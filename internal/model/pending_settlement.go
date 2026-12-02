package model

// SettlementLedger 的单行 UUID 是本 schema 的持久账本标识，多个网关实例共用。
type SettlementLedger struct {
	Slot     int    `gorm:"primaryKey;autoIncrement:false;check:chk_ledger_slot,slot = 1"`
	LedgerID string `gorm:"type:uuid;not null;default:gen_random_uuid()"`
}

// PendingSettlement 保存已返回给客户端的实际用量和价格快照。独立于用户和账单表，
// 因此余额行锁或计费事务超时不会阻止交接。成功入账时在同一事务删除。
type PendingSettlement struct {
	RequestID string  `gorm:"column:request_id;type:varchar(64);primaryKey;index:idx_pending_owner_request,priority:2,where:last_error IS NULL"`
	LedgerID  *string `gorm:"type:uuid;index:idx_pending_owner_request,priority:1,where:last_error IS NULL"` // NULL 代表升级前未核实的待办。
	Snapshot  []byte  `gorm:"column:snapshot;type:bytea;not null"`
	LastError *string `gorm:"column:last_error;type:text"` // 永久性数据错误，修正快照并清空此列后恢复重试。
}
