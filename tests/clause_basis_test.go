package tests

import "testing"

// TestClauseBasis 由 test_clause_basis.go 中的机械核对主体执行。
func TestClauseBasis(t *testing.T) { CheckClauseBasis(t) }

// TestClauseBasisVersion 校验版本升序、三态比对与拒写回。
func TestClauseBasisVersion(t *testing.T) { CheckClauseBasisVersion(t) }

// TestClauseBasisRefusal 校验条款未登记标记与 G1/G2 原因码兼容。
func TestClauseBasisRefusal(t *testing.T) { CheckClauseBasisRefusal(t) }
