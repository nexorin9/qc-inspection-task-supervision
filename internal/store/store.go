// Package store 是本地 SQLite 仓储：单文件、纯 Go 免 cgo，内网办公机可分发。
//
// 事实权威是 store 中的复合键 batch_no + task_id；审计链只增不改，本包不提供
// 任何 update / delete 审计的路径。写回的幂等键与回执表用数据库唯一约束保证，
// 命中唯一约束返回既有回执而不是报错。
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"qc-inspection-task-supervision/internal/model"
)

// SchemaVersion 是当前 DDL 版本。
const SchemaVersion = 1

// Store 是仓储句柄。
type Store struct {
	db *sql.DB
}

// Open 打开（必要时初始化）一个 SQLite 库。
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 失败：%w", err)
	}
	// 单连接串行化写入：避免内网办公机上的 "database is locked" 抖动，
	// 同时让 :memory: 库在同一连接内可见。
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if _, err := db.Exec("PRAGMA busy_timeout=5000"); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
		// 内存库不支持 WAL，忽略即可，不影响正确性。
		_ = err
	}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭仓储。
func (s *Store) Close() error { return s.db.Close() }

// DB 返回底层句柄，供只读诊断使用（不提供审计更新路径）。
func (s *Store) DB() *sql.DB { return s.db }

// migration 是一条版本化 DDL。
type migration struct {
	version int
	name    string
	ddl     string
}

var migrations = []migration{
	{version: 1, name: "init", ddl: ddlV1},
}

const ddlV1 = `
CREATE TABLE IF NOT EXISTS schema_version (
    version INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    applied_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS tasks (
    batch_no TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    data TEXT NOT NULL,
    PRIMARY KEY (batch_no, task_id)
);
CREATE TABLE IF NOT EXISTS events (
    event_id TEXT PRIMARY KEY,
    batch_no TEXT NOT NULL,
    task_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    topic TEXT NOT NULL,
    occurred_at TEXT NOT NULL,
    data TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_events_batch ON events(batch_no, task_id, seq);
CREATE TABLE IF NOT EXISTS findings (
    finding_id TEXT NOT NULL,
    batch_no TEXT NOT NULL,
    task_id TEXT NOT NULL,
    catalog_version TEXT NOT NULL,
    dept_code TEXT NOT NULL,
    data TEXT NOT NULL,
    PRIMARY KEY (batch_no, task_id, finding_id, catalog_version)
);
CREATE INDEX IF NOT EXISTS idx_findings_batch ON findings(batch_no, catalog_version);
CREATE TABLE IF NOT EXISTS idempotency (
    idempotency_key TEXT NOT NULL UNIQUE,
    batch_no TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    PRIMARY KEY (batch_no, task_id, revision)
);
CREATE TABLE IF NOT EXISTS receipts (
    receipt_id TEXT NOT NULL PRIMARY KEY,
    idempotency_key TEXT NOT NULL UNIQUE,
    batch_no TEXT NOT NULL,
    task_id TEXT NOT NULL,
    revision INTEGER NOT NULL,
    accepted_at TEXT NOT NULL,
    data TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS audit (
    audit_id TEXT PRIMARY KEY,
    batch_no TEXT NOT NULL,
    task_id TEXT NOT NULL,
    occurred_at TEXT NOT NULL,
    actor TEXT NOT NULL,
    action TEXT NOT NULL,
    from_state TEXT NOT NULL,
    to_state TEXT NOT NULL,
    detail TEXT NOT NULL,
    idempotency_key TEXT NOT NULL,
    receipt_id TEXT NOT NULL,
    catalog_version TEXT NOT NULL,
    data TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_batch ON audit(batch_no, occurred_at, audit_id);
CREATE TABLE IF NOT EXISTS catalog_version (
    version TEXT PRIMARY KEY,
    registered_at TEXT NOT NULL
);
`

// migrate 顺序应用版本化 DDL；任一步失败即回滚，版本不推进。
func (s *Store) migrate() error {
	current, err := s.SchemaVersionNow()
	if err != nil {
		return err
	}
	for _, m := range migrations {
		if m.version <= current {
			continue
		}
		if err := s.ApplyMigration(m.version, m.name, m.ddl); err != nil {
			return err
		}
	}
	return nil
}

// SchemaVersionNow 返回已应用的 DDL 版本（未建表时为 0）。
func (s *Store) SchemaVersionNow() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT version FROM schema_version ORDER BY version DESC LIMIT 1`).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		// 版本表尚未建立。
		return 0, nil
	}
	return n, nil
}

// ApplyMigration 按顺序应用一条版本化 DDL。
//
// 版本必须等于当前版本 + 1；DDL 失败时整条事务回滚，版本号不推进，旧版本继续可用。
func (s *Store) ApplyMigration(version int, name, ddl string) error {
	current, err := s.currentVersion()
	if err != nil {
		return err
	}
	if version <= current {
		return nil
	}
	if version != current+1 {
		return fmt.Errorf("DDL 版本跳跃：当前 %d，目标 %d", current, version)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 首次迁移时版本表还不存在，先建表。
	if current == 0 {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema_version (
			version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL)`); err != nil {
			return err
		}
	}
	if strings.TrimSpace(ddl) != "" {
		for _, stmt := range strings.Split(ddl, ";") {
			if strings.TrimSpace(stmt) == "" {
				continue
			}
			if _, err := tx.Exec(stmt); err != nil {
				return fmt.Errorf("DDL 版本 %d 执行失败：%w", version, err)
			}
		}
	}
	if _, err := tx.Exec(`INSERT INTO schema_version(version, name, applied_at) VALUES(?,?,?)`,
		version, name, formatTime(time.Now())); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) currentVersion() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT version FROM schema_version ORDER BY version DESC LIMIT 1`).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		// 表不存在。
		return 0, nil
	}
	return n, nil
}

// SaveTask 保存一张检查单。同键同 revision 重复保存幂等；低 revision 不得覆盖高 revision。
func (s *Store) SaveTask(t model.InspectionTask) error {
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`
INSERT INTO tasks(batch_no,task_id,revision,data) VALUES(?,?,?,?)
ON CONFLICT(batch_no,task_id) DO UPDATE SET
    data=excluded.data, revision=excluded.revision
WHERE excluded.revision >= tasks.revision`,
		t.BatchNo, t.TaskID, t.Revision, string(data))
	return err
}

// Task 按复合键取检查单；第二返回值为是否命中。
func (s *Store) Task(batchNo, taskID string) (model.InspectionTask, bool, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM tasks WHERE batch_no=? AND task_id=?`, batchNo, taskID).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return model.InspectionTask{}, false, nil
	}
	if err != nil {
		return model.InspectionTask{}, false, err
	}
	var t model.InspectionTask
	if err := json.Unmarshal([]byte(data), &t); err != nil {
		return model.InspectionTask{}, false, err
	}
	return t, true, nil
}

// SaveEvent 幂等保存一个事件。同 event_id 重复保存不报错、不产生第二条。
func (s *Store) SaveEvent(ev model.TaskEvent) error {
	data, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT OR IGNORE INTO events(event_id,batch_no,task_id,seq,topic,occurred_at,data)
VALUES(?,?,?,?,?,?,?)`, ev.EventID, ev.BatchNo, ev.TaskID, ev.Seq, ev.Topic,
		fmtTime(ev.OccurredAt), string(data))
	return err
}

// Events 返回某批次的全部事件（按 seq、event_id 升序）。
func (s *Store) Events(batchNo string) ([]model.TaskEvent, error) {
	rows, err := s.db.Query(`SELECT data FROM events WHERE batch_no=? ORDER BY seq,event_id`, batchNo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.TaskEvent
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var ev model.TaskEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// SaveFinding 保存一条结论。同 finding_id + catalog_version 重复保存幂等；
// 不同口径版本并存，历史结论按版本保留不覆盖。
func (s *Store) SaveFinding(f model.Finding) error {
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT OR IGNORE INTO findings(finding_id,batch_no,task_id,catalog_version,dept_code,data)
VALUES(?,?,?,?,?,?)`, f.FindingID, f.BatchNo, f.TaskID, f.CatalogVersion, f.DeptCode, string(data))
	return err
}

// Findings 返回某批次全部结论（按口径版本、检查单号、结论号升序）。
func (s *Store) Findings(batchNo string) ([]model.Finding, error) {
	rows, err := s.db.Query(`SELECT data FROM findings WHERE batch_no=?
ORDER BY catalog_version,task_id,finding_id`, batchNo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Finding
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var f model.Finding
		if err := json.Unmarshal([]byte(data), &f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// AppendAudit 追加一条审计条目。审计链只增不改，本方法只有 INSERT。
func (s *Store) AppendAudit(a model.AuditEntry) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO audit(
audit_id,batch_no,task_id,occurred_at,actor,action,from_state,to_state,detail,
idempotency_key,receipt_id,catalog_version,data)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.AuditID, a.BatchNo, a.TaskID, fmtTime(a.OccurredAt), a.Actor.OperatorName,
		a.Action, string(a.From), string(a.To), a.Detail, a.IdempotencyKey,
		a.ReceiptID, a.CatalogVersion, string(data))
	return err
}

// Audits 返回某批次审计链（按发生时间、审计号升序）。
func (s *Store) Audits(batchNo string) ([]model.AuditEntry, error) {
	rows, err := s.db.Query(`SELECT data FROM audit WHERE batch_no=? ORDER BY occurred_at,audit_id`, batchNo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AuditEntry
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var a model.AuditEntry
		if err := json.Unmarshal([]byte(data), &a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// SaveCatalogVersion 登记一个口径版本。
func (s *Store) SaveCatalogVersion(version string) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO catalog_version(version,registered_at) VALUES(?,?)`,
		version, formatTime(time.Now()))
	return err
}

// CatalogVersions 返回已登记口径版本（升序）。
func (s *Store) CatalogVersions() ([]string, error) {
	rows, err := s.db.Query(`SELECT version FROM catalog_version ORDER BY version`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Idempotency 查询某次执行的既有回执。
//
// 第二个返回值表示是否命中：命中时调用方应直接复用回执号，不再重复外发。
func (s *Store) Idempotency(batchNo, taskID string, revision int) (model.Receipt, bool, error) {
	key := model.IdempotencyKey(batchNo, taskID, revision)
	var data string
	err := s.db.QueryRow(`SELECT data FROM receipts WHERE idempotency_key=?`, key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Receipt{}, false, nil
	}
	if err != nil {
		return model.Receipt{}, false, err
	}
	var r model.Receipt
	if err := json.Unmarshal([]byte(data), &r); err != nil {
		return model.Receipt{}, false, err
	}
	return r, true, nil
}

// ReceiptByKey 按幂等键取回执（命中唯一约束时用于返回既有回执）。
func (s *Store) ReceiptByKey(key string) (model.Receipt, bool, error) {
	var data string
	err := s.db.QueryRow(`SELECT data FROM receipts WHERE idempotency_key=?`, key).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return model.Receipt{}, false, nil
	}
	if err != nil {
		return model.Receipt{}, false, err
	}
	var r model.Receipt
	if err := json.Unmarshal([]byte(data), &r); err != nil {
		return model.Receipt{}, false, err
	}
	return r, true, nil
}

// SaveReceipt 保存回执。命中 idempotency_key 或 receipt_id 唯一约束时
// 不报错，而是保留既有回执（重复提交返回同一回执号）。
func (s *Store) SaveReceipt(r model.Receipt) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT OR IGNORE INTO receipts(
receipt_id,idempotency_key,batch_no,task_id,revision,accepted_at,data)
VALUES(?,?,?,?,?,?,?)`, r.ReceiptID, r.IdempotencyKey, r.BatchNo, r.TaskID,
		r.Revision, fmtTime(r.AcceptedAt), string(data))
	return err
}

// SaveIdempotency 登记一次执行的幂等键（唯一约束保证）。
func (s *Store) SaveIdempotency(batchNo, taskID string, revision int, key string) error {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO idempotency(
idempotency_key,batch_no,task_id,revision) VALUES(?,?,?,?)`, key, batchNo, taskID, revision)
	return err
}

// CommitFinding 在同一事务内写结论 + 审计 + 幂等键 + 回执。
//
// 任一步失败整笔回滚，不留孤儿记录；命中既有幂等键时只更新既有回执，不报错。
func (s *Store) CommitFinding(f model.Finding, a model.AuditEntry, r model.Receipt) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	fdata, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO findings(finding_id,batch_no,task_id,catalog_version,dept_code,data)
VALUES(?,?,?,?,?,?)`, f.FindingID, f.BatchNo, f.TaskID, f.CatalogVersion, f.DeptCode, string(fdata)); err != nil {
		return fmt.Errorf("写结论失败：%w", err)
	}

	adata, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO audit(
audit_id,batch_no,task_id,occurred_at,actor,action,from_state,to_state,detail,
idempotency_key,receipt_id,catalog_version,data)
VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.AuditID, a.BatchNo, a.TaskID, fmtTime(a.OccurredAt), a.Actor.OperatorName,
		a.Action, string(a.From), string(a.To), a.Detail, a.IdempotencyKey,
		a.ReceiptID, a.CatalogVersion, string(adata)); err != nil {
		return fmt.Errorf("写审计失败：%w", err)
	}

	if _, err := tx.Exec(`INSERT OR IGNORE INTO idempotency(
idempotency_key,batch_no,task_id,revision) VALUES(?,?,?,?)`,
		r.IdempotencyKey, r.BatchNo, r.TaskID, r.Revision); err != nil {
		return fmt.Errorf("写幂等键失败：%w", err)
	}

	rdata, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO receipts(
receipt_id,idempotency_key,batch_no,task_id,revision,accepted_at,data)
VALUES(?,?,?,?,?,?,?)`, r.ReceiptID, r.IdempotencyKey, r.BatchNo, r.TaskID,
		r.Revision, fmtTime(r.AcceptedAt), string(rdata)); err != nil {
		return fmt.Errorf("写回执失败：%w", err)
	}
	return tx.Commit()
}

// AtomicWrite 原子落盘：先写 path+".tmp"，成功后 rename 覆盖 path。
// 强杀进程只会留下 .tmp，不会产出半截正式文件。
func AtomicWrite(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ReadFile 读取 AtomicWrite 写入的文件（便于上层核对落盘结果）。
func ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

// TempPath 返回原子写临时文件路径，供恢复逻辑清理残留。
func TempPath(path string) string { return path + ".tmp" }

// CleanupTemp 清理某目标文件的残留临时文件。
func CleanupTemp(path string) error {
	err := os.Remove(path + ".tmp")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func formatTime(t time.Time) string { return fmtTime(t) }

// DBPathExists 判断数据库文件是否已存在（便于调用方区分初始化与复用）。
func DBPathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil && !strings.HasSuffix(filepath.Base(path), ".tmp")
}
