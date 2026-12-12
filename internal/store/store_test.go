package store

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("打开库失败：%v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func testTime() time.Time { return time.Date(2026, 11, 16, 9, 0, 0, 0, time.UTC) }

func testTask(batch, id string, rev int) model.InspectionTask {
	return model.InspectionTask{
		BatchNo: batch, TaskID: id, Revision: rev, DeptCode: "DEPT-A",
		CatalogVersion: "v1", Deadline: testTime().AddDate(0, 0, 7),
	}
}

func TestOpenCreatesVersionedSchema(t *testing.T) {
	s := newStore(t)
	v, err := s.SchemaVersionNow()
	if err != nil || v != SchemaVersion {
		t.Fatalf("期望 schema 版本 %d，实际 %d / %v", SchemaVersion, v, err)
	}
	// 重复打开应幂等。
	dbPath := filepath.Join(t.TempDir(), "again.db")
	s2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = s2.Close()
	s3, err := Open(dbPath)
	if err != nil {
		t.Fatalf("重复打开已初始化库应成功：%v", err)
	}
	_ = s3.Close()
}

func TestTaskCompositeKeyAndIdempotency(t *testing.T) {
	s := newStore(t)
	if err := s.SaveTask(testTask("批次甲", "ZD-01", 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveTask(testTask("批次乙", "ZD-01", 1)); err != nil {
		t.Fatal(err)
	}
	a, ok, err := s.Task("批次甲", "ZD-01")
	if !ok || err != nil || a.DeptCode != "DEPT-A" {
		t.Fatalf("批次甲取回失败：%v %v %+v", ok, err, a)
	}
	b, ok, _ := s.Task("批次乙", "ZD-01")
	if !ok || b.DeptCode != "DEPT-A" {
		t.Fatal("同编号跨批次应互不可见但各自可取回")
	}
	if _, ok, _ := s.Task("批次丙", "ZD-01"); ok {
		t.Fatal("不存在的批次不应命中")
	}
	// 低 revision 不得覆盖高 revision。
	if err := s.SaveTask(testTask("批次甲", "ZD-01", 0)); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.Task("批次甲", "ZD-01")
	if got.Revision != 1 {
		t.Fatalf("低 revision 覆盖了高 revision：%d", got.Revision)
	}
}

func TestSaveEventIdempotent(t *testing.T) {
	s := newStore(t)
	ev := model.TaskEvent{EventID: "E-1", BatchNo: "批次甲", TaskID: "ZD-01", Seq: 1,
		Topic: "/inspection/dispatch", OccurredAt: testTime(), Revision: 1}
	if err := s.SaveEvent(ev); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveEvent(ev); err != nil {
		t.Fatalf("同 event_id 重复保存应幂等：%v", err)
	}
	events, err := s.Events("批次甲")
	if err != nil || len(events) != 1 {
		t.Fatalf("期望 1 条事件，实际 %d / %v", len(events), err)
	}
}

func TestFindingsVersionRetention(t *testing.T) {
	s := newStore(t)
	f := model.Finding{FindingID: "F-1", BatchNo: "批次甲", TaskID: "ZD-01",
		CatalogVersion: "v1", DeptCode: "DEPT-A", ReviewStatus: model.ReviewPending}
	if err := s.SaveFinding(f); err != nil {
		t.Fatal(err)
	}
	f.CatalogVersion = "v2"
	f.ReviewStatus = model.ReviewConfirmed
	if err := s.SaveFinding(f); err != nil {
		t.Fatal(err)
	}
	all, err := s.Findings("批次甲")
	if err != nil || len(all) != 2 {
		t.Fatalf("新旧口径结论应并存，实际 %d / %v", len(all), err)
	}
	if all[0].CatalogVersion != "v1" || all[0].ReviewStatus != model.ReviewPending {
		t.Fatalf("旧口径历史结论被覆盖：%+v", all[0])
	}
	if all[1].CatalogVersion != "v2" || all[1].ReviewStatus != model.ReviewConfirmed {
		t.Fatalf("新口径结论不正确：%+v", all[1])
	}
}

func TestAuditAppendOnlyAndOrdered(t *testing.T) {
	s := newStore(t)
	a1 := model.AuditEntry{AuditID: "A2", BatchNo: "批次甲", TaskID: "ZD-01",
		OccurredAt: testTime().Add(2 * time.Hour), Actor: model.Actor{OperatorName: "专员"},
		Action: "状态推进", From: model.StateIssued, To: model.StateDispatched, Detail: "派发"}
	a2 := model.AuditEntry{AuditID: "A1", BatchNo: "批次甲", TaskID: "ZD-01",
		OccurredAt: testTime(), Actor: model.Actor{OperatorName: "专员"},
		Action: "状态推进", From: model.StateIssued, To: model.StateDispatched, Detail: "下发"}
	for _, a := range []model.AuditEntry{a1, a2} {
		if err := s.AppendAudit(a); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Audits("批次甲")
	if err != nil || len(got) != 2 {
		t.Fatalf("期望 2 条审计，实际 %d / %v", len(got), err)
	}
	if got[0].AuditID != "A1" || got[1].AuditID != "A2" {
		t.Fatal("审计链应按时间升序")
	}
	// 历史条目逐字不变（无 update 路径，重新追加也不改旧条目）。
	again, _ := s.Audits("批次甲")
	if again[0].Detail != "下发" || again[1].Detail != "派发" {
		t.Fatal("历史审计条目被改写")
	}
}

func TestReceiptUniqueConstraintReturnsExisting(t *testing.T) {
	s := newStore(t)
	key := model.IdempotencyKey("批次甲", "ZD-01", 1)
	r1 := model.Receipt{ReceiptID: "R-1", IdempotencyKey: key, BatchNo: "批次甲",
		TaskID: "ZD-01", Revision: 1, AcceptedAt: testTime()}
	if err := s.SaveReceipt(r1); err != nil {
		t.Fatal(err)
	}
	// 同幂等键、不同回执号：命中唯一约束，不报错，保留既有回执。
	r2 := r1
	r2.ReceiptID = "R-2"
	if err := s.SaveReceipt(r2); err != nil {
		t.Fatalf("命中唯一约束应返回既有回执而非报错：%v", err)
	}
	got, hit, err := s.Idempotency("批次甲", "ZD-01", 1)
	if err != nil || !hit || got.ReceiptID != "R-1" {
		t.Fatalf("期望命中既有回执 R-1，实际 hit=%v r=%+v err=%v", hit, got, err)
	}
	byKey, hit2, _ := s.ReceiptByKey(key)
	if !hit2 || byKey.ReceiptID != "R-1" {
		t.Fatal("按幂等键应取回同一回执")
	}
	// 未命中时 hit=false。
	if _, hit3, _ := s.Idempotency("批次甲", "ZD-02", 1); hit3 {
		t.Fatal("未提交的执行不应命中")
	}
}

func TestCommitFindingRollsBackOnFailure(t *testing.T) {
	s := newStore(t)
	// 预先占用一条审计号，使 CommitFinding 在写审计时失败。
	blocker := model.AuditEntry{AuditID: "A-BLOCK", BatchNo: "批次甲", TaskID: "ZD-01",
		OccurredAt: testTime(), Actor: model.Actor{OperatorName: "专员"},
		Action: "状态推进", From: model.StateIssued, To: model.StateDispatched, Detail: "占位"}
	if err := s.AppendAudit(blocker); err != nil {
		t.Fatal(err)
	}
	f := model.Finding{FindingID: "F-ROLLBACK", BatchNo: "批次甲", TaskID: "ZD-01",
		CatalogVersion: "v1", DeptCode: "DEPT-A"}
	a := blocker
	r := model.Receipt{ReceiptID: "R-ROLLBACK", IdempotencyKey: model.IdempotencyKey("批次甲", "ZD-01", 1),
		BatchNo: "批次甲", TaskID: "ZD-01", Revision: 1, AcceptedAt: testTime()}
	if err := s.CommitFinding(f, a, r); err == nil {
		t.Fatal("审计号冲突应导致整笔失败")
	}
	findings, _ := s.Findings("批次甲")
	if len(findings) != 0 {
		t.Fatalf("回滚后不应留下结论孤儿，实际 %d 条", len(findings))
	}
	audits, _ := s.Audits("批次甲")
	if len(audits) != 1 || audits[0].AuditID != "A-BLOCK" {
		t.Fatalf("回滚后审计链应只剩原有条目，实际 %d 条", len(audits))
	}
	if _, hit, _ := s.Idempotency("批次甲", "ZD-01", 1); hit {
		t.Fatal("回滚后不应留下幂等键孤儿")
	}
}

func TestCommitFindingSuccess(t *testing.T) {
	s := newStore(t)
	f := model.Finding{FindingID: "F-OK", BatchNo: "批次甲", TaskID: "ZD-01",
		CatalogVersion: "v1", DeptCode: "DEPT-A"}
	a := model.AuditEntry{AuditID: "A-OK", BatchNo: "批次甲", TaskID: "ZD-01",
		OccurredAt: testTime(), Actor: model.Actor{OperatorName: "专员"},
		Action: "写回", From: model.StatePendingReview, To: model.StateClosed, Detail: "回写完成"}
	r := model.Receipt{ReceiptID: "R-OK", IdempotencyKey: model.IdempotencyKey("批次甲", "ZD-01", 1),
		BatchNo: "批次甲", TaskID: "ZD-01", Revision: 1, AcceptedAt: testTime()}
	if err := s.CommitFinding(f, a, r); err != nil {
		t.Fatalf("同事务提交应成功：%v", err)
	}
	got, hit, _ := s.Idempotency("批次甲", "ZD-01", 1)
	if !hit || got.ReceiptID != "R-OK" {
		t.Fatalf("回执未落库：%+v", got)
	}
}

func TestApplyMigrationFailureDoesNotAdvanceVersion(t *testing.T) {
	s := newStore(t)
	before, _ := s.SchemaVersionNow()
	// 故意用非法 DDL，迁移应失败且版本不推进。
	if err := s.ApplyMigration(before+1, "bad", "THIS IS NOT SQL"); err == nil {
		t.Fatal("非法 DDL 应报错")
	}
	after, _ := s.SchemaVersionNow()
	if after != before {
		t.Fatalf("迁移失败后版本号不应推进：%d → %d", before, after)
	}
	// 修正后重试应成功且旧版本仍可用。
	if err := s.ApplyMigration(before+1, "extra", `CREATE TABLE extra_probe(id TEXT PRIMARY KEY)`); err != nil {
		t.Fatalf("修正后迁移应成功：%v", err)
	}
	final, _ := s.SchemaVersionNow()
	if final != before+1 {
		t.Fatalf("迁移成功后版本应推进到 %d，实际 %d", before+1, final)
	}
}

func TestAtomicWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ledger.csv")
	if err := AtomicWrite(path, []byte("header\nrow1\n")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "header\nrow1\n" {
		t.Fatalf("原子写内容不符：%q / %v", data, err)
	}
	// 残留 .tmp 在下次写入时被覆盖，不产生半截正式文件。
	if err := os.WriteFile(TempPath(path), []byte("partial"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AtomicWrite(path, []byte("header\nrow1\nrow2\n")); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(path)
	if string(data) != "header\nrow1\nrow2\n" {
		t.Fatalf("覆盖写内容不符：%q", data)
	}
	if _, err := os.Stat(TempPath(path)); !os.IsNotExist(err) {
		t.Fatal("成功后临时文件应被 rename 清理")
	}
	if err := CleanupTemp(path); err != nil {
		t.Fatalf("清理不存在的临时文件应幂等：%v", err)
	}
}

func TestConcurrentSameKeyCommit(t *testing.T) {
	s := newStore(t)
	const n = 16
	var wg sync.WaitGroup
	var errs = make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			f := model.Finding{FindingID: "F-CONC", BatchNo: "批次甲", TaskID: "ZD-01",
				CatalogVersion: "v1", DeptCode: "DEPT-A"}
			a := model.AuditEntry{AuditID: fmt.Sprintf("A-CONC-%d", i), BatchNo: "批次甲", TaskID: "ZD-01",
				OccurredAt: testTime(), Actor: model.Actor{OperatorName: "专员"},
				Action: "写回", From: model.StatePendingReview, To: model.StateClosed, Detail: "并发提交"}
			r := model.Receipt{ReceiptID: fmt.Sprintf("R-CONC-%d", i),
				IdempotencyKey: model.IdempotencyKey("批次甲", "ZD-01", 1),
				BatchNo: "批次甲", TaskID: "ZD-01", Revision: 1, AcceptedAt: testTime()}
			if err := s.CommitFinding(f, a, r); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("并发同键提交不应报错：%v", err)
	}
	findings, _ := s.Findings("批次甲")
	if len(findings) != 1 {
		t.Fatalf("并发同键结果条数应恒为 1，实际 %d", len(findings))
	}
	got, hit, _ := s.Idempotency("批次甲", "ZD-01", 1)
	if !hit || got.ReceiptID == "" {
		t.Fatalf("应有唯一回执，实际 %+v", got)
	}
	// 其余并发提交的审计仍逐条追加（审计只增不改）。
	audits, _ := s.Audits("批次甲")
	if len(audits) != n {
		t.Fatalf("审计应只增不漏，期望 %d 条，实际 %d", n, len(audits))
	}
}
