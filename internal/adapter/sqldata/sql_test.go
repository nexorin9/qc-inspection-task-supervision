package sqldata

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 以下为注入式测试 driver：产品代码不依赖它，也不默认连接任何本地库。
type fakeDriver struct {
	mode string
	cols []string
	rows [][]driver.Value
}

var driverSeq int32

func registerFake(t *testing.T, d fakeDriver) string {
	t.Helper()
	name := fmt.Sprintf("sqldata-test-%d", atomic.AddInt32(&driverSeq, 1))
	sql.Register(name, d)
	return name
}

func (d fakeDriver) Open(string) (driver.Conn, error) { return &fakeConn{d: d}, nil }

type fakeConn struct{ d fakeDriver }

func (c *fakeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not supported") }
func (c *fakeConn) Close() error                        { return nil }
func (c *fakeConn) Begin() (driver.Tx, error)           { return nil, errors.New("not supported") }
func (c *fakeConn) QueryContext(ctx context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	switch c.d.mode {
	case "perm":
		return nil, errors.New("permission denied for user qc_readonly")
	case "unreachable":
		return nil, errors.New("dial tcp 10.0.0.9:3306: connection refused")
	case "timeout":
		<-ctx.Done()
		return nil, ctx.Err()
	case "rows":
		return &fakeRows{cols: c.d.cols, rows: c.d.rows}, nil
	default:
		return &fakeRows{cols: c.d.cols, rows: c.d.rows}, nil
	}
}

type fakeRows struct {
	cols []string
	rows [][]driver.Value
	pos  int
}

func (r *fakeRows) Columns() []string { return r.cols }
func (r *fakeRows) Close() error      { return nil }
func (r *fakeRows) Next(dest []driver.Value) error {
	if r.pos >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.pos])
	r.pos++
	return nil
}

func TestConfigFromEnv_NoDefaultDSN(t *testing.T) {
	t.Setenv("QC_SQL_DSN", "")
	if _, err := ConfigFromEnv(); CodeOf(err) != ErrorCodeConfig {
		t.Fatalf("缺 DSN 应报配置错误（不得默认连本地库），得到 %v", err)
	}
	t.Setenv("QC_SQL_DSN", "file:/views.db?mode=ro")
	t.Setenv("QC_SQL_QUERY_TIMEOUT_SECONDS", "3")
	cfg, err := ConfigFromEnv()
	if err != nil || cfg.Driver != "sqlite" || cfg.QueryTimeout != 3*time.Second {
		t.Fatalf("配置读取失败：%+v %v", cfg, err)
	}
}

func TestValidateReadOnlyQuery(t *testing.T) {
	ok := []string{
		"SELECT task_id, status FROM v_tasks WHERE batch_no='B1'",
		"WITH x AS (SELECT 1 AS n) SELECT * FROM x;",
		"SELECT 1;   ",
		"-- comment\nSELECT note FROM t WHERE note='delete and update'",
		"SELECT /* delete */ 1",
	}
	for _, q := range ok {
		if err := ValidateReadOnlyQuery(q); err != nil {
			t.Errorf("合法只读查询被拒：%q => %v", q, err)
		}
	}
	blocked := []struct {
		q    string
		code string
	}{
		{"DELETE FROM t", ErrorCodeWriteBlocked},
		{"UPDATE t SET x=1", ErrorCodeWriteBlocked},
		{"INSERT INTO t VALUES(1)", ErrorCodeWriteBlocked},
		{"DROP TABLE t", ErrorCodeWriteBlocked},
		{"CREATE TABLE t(x int)", ErrorCodeWriteBlocked},
		{"PRAGMA table_info(t)", ErrorCodeWriteBlocked},
		{"WITH x AS (SELECT 1) INSERT INTO t SELECT * FROM x", ErrorCodeWriteBlocked},
		{"SELECT * INTO backup FROM t", ErrorCodeWriteBlocked},
		{"SELECT 1; DELETE FROM t", ErrorCodeMultiStmt},
		{"SELECT 1;;", ErrorCodeMultiStmt},
	}
	for _, tc := range blocked {
		if err := ValidateReadOnlyQuery(tc.q); CodeOf(err) != tc.code {
			t.Errorf("%q 应被拦为 %s，得到 %v", tc.q, tc.code, err)
		}
	}
}

func TestQueryReadonly_MissingColumnsReportsAvailable(t *testing.T) {
	name := registerFake(t, fakeDriver{mode: "rows", cols: []string{"任务号", "状态"}, rows: [][]driver.Value{{"T1", "已下发"}}})
	db, err := sql.Open(name, "unused")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	c := NewWithDB(Config{QueryTimeout: time.Second}, db)
	_, err = c.QueryReadonly(context.Background(), "SELECT 任务号, 状态 FROM v", []string{"任务号", "检查单号"})
	se := &SqlError{}
	if !errors.As(err, &se) || se.Code != ErrorCodeMissingColumn {
		t.Fatalf("期望缺列错误，得到 %v", err)
	}
	if len(se.Missing) != 1 || se.Missing[0] != "检查单号" {
		t.Fatalf("应报出缺失列名：%+v", se.Missing)
	}
	if !strings.Contains(err.Error(), "检查单号") || !strings.Contains(err.Error(), "任务号") || !strings.Contains(err.Error(), "状态") {
		t.Fatalf("错误应同时含缺失列与实际可用列：%v", err)
	}
}

func TestQueryReadonly_ErrorCodes(t *testing.T) {
	cases := []struct {
		mode string
		want string
	}{
		{"perm", ErrorCodePermission},
		{"unreachable", ErrorCodeUnreachable},
		{"timeout", ErrorCodeTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.mode, func(t *testing.T) {
			name := registerFake(t, fakeDriver{mode: tc.mode, cols: []string{"x"}})
			db, _ := sql.Open(name, "unused")
			defer db.Close()
			c := NewWithDB(Config{QueryTimeout: 50 * time.Millisecond}, db)
			_, err := c.QueryReadonly(context.Background(), "SELECT x FROM v", nil)
			if CodeOf(err) != tc.want {
				t.Fatalf("期望 %s，得到 %v", tc.want, err)
			}
		})
	}
}

func TestQueryReadonly_SuccessViaInjectedDriver(t *testing.T) {
	name := registerFake(t, fakeDriver{
		mode: "rows",
		cols: []string{"task_id", "status", "deadline"},
		rows: [][]driver.Value{
			{"T1", "已下发", []byte("2026-12-01T10:00:00Z")},
			{"T2", "执行中", nil},
		},
	})
	db, _ := sql.Open(name, "unused")
	defer db.Close()
	c := NewWithDB(Config{QueryTimeout: time.Second}, db)
	res, err := c.QueryReadonly(context.Background(), "SELECT task_id, status, deadline FROM v", []string{"task_id", "status"})
	if err != nil {
		t.Fatalf("只读查询失败：%v", err)
	}
	if len(res.Rows) != 2 || res.Rows[0]["task_id"] != "T1" || res.Rows[1]["deadline"] != "" {
		t.Fatalf("结果不正确：%+v", res)
	}
}
