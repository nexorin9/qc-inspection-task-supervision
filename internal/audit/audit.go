// Package audit 实现审计四要素齐备性校验（G4）与六项可回指链检查。
//
// 审计链只增不改：本包只提供校验与只读检查，不提供任何修改路径。
package audit

import (
	"errors"
	"fmt"
	"strings"

	"qc-inspection-task-supervision/internal/model"
)

// 稳定错误码（G4 缺要素）。
const (
	CodeMissingActor      = "AUDIT_MISSING_ACTOR"
	CodeMissingTime       = "AUDIT_MISSING_TIME"
	CodeMissingContent    = "AUDIT_MISSING_CONTENT"
	CodeMissingTransition = "AUDIT_MISSING_TRANSITION"
)

// CodeError 是带稳定错误码的校验错误。
type CodeError struct {
	Code string
	Msg  string
}

func (e *CodeError) Error() string { return e.Code + ": " + e.Msg }

// ErrorCode 从错误中提取稳定错误码，非 CodeError 返回空串。
func ErrorCode(err error) string {
	var ce *CodeError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return ""
}

// Validate 校验审计条目四要素（人员 / 时间 / 内容 / 前后状态）齐备，
// 缺一返回带稳定错误码的错误，不产生半条审计。
func Validate(a model.AuditEntry) error {
	actor := strings.TrimSpace(a.Actor.OperatorName)
	if actor == "" {
		actor = strings.TrimSpace(a.Actor.OperatorID)
	}
	if actor == "" {
		return &CodeError{Code: CodeMissingActor, Msg: "审计条目缺少操作人"}
	}
	if a.OccurredAt.IsZero() {
		return &CodeError{Code: CodeMissingTime, Msg: "审计条目缺少发生时间"}
	}
	if strings.TrimSpace(a.Action) == "" || strings.TrimSpace(a.Detail) == "" {
		return &CodeError{Code: CodeMissingContent, Msg: "审计条目缺少内容描述"}
	}
	if a.From == "" || a.To == "" {
		return &CodeError{Code: CodeMissingTransition, Msg: "审计条目缺少前后状态"}
	}
	return nil
}

// CanLink 检查审计条目是否具备六项可回指要素：
// 操作人 / 时间 / 前后状态 / 幂等键 / 回执号 / 口径版本。
//
// 六项在写回成功后才补齐回执号；写回前该检查返回 false 是预期行为。
func CanLink(a model.AuditEntry) bool {
	actor := strings.TrimSpace(a.Actor.OperatorName)
	if actor == "" {
		actor = strings.TrimSpace(a.Actor.OperatorID)
	}
	return actor != "" &&
		!a.OccurredAt.IsZero() &&
		a.From != "" && a.To != "" &&
		strings.TrimSpace(a.IdempotencyKey) != "" &&
		strings.TrimSpace(a.ReceiptID) != "" &&
		strings.TrimSpace(a.CatalogVersion) != ""
	}

// MissingLinks 返回六项可回指要素中缺失的项名（稳定英文标签），便于结构化日志。
func MissingLinks(a model.AuditEntry) []string {
	var missing []string
	actor := strings.TrimSpace(a.Actor.OperatorName)
	if actor == "" {
		actor = strings.TrimSpace(a.Actor.OperatorID)
	}
	if actor == "" {
		missing = append(missing, "operator")
	}
	if a.OccurredAt.IsZero() {
		missing = append(missing, "occurred_at")
	}
	if a.From == "" || a.To == "" {
		missing = append(missing, "transition")
	}
	if strings.TrimSpace(a.IdempotencyKey) == "" {
		missing = append(missing, "idempotency_key")
	}
	if strings.TrimSpace(a.ReceiptID) == "" {
		missing = append(missing, "receipt_id")
	}
	if strings.TrimSpace(a.CatalogVersion) == "" {
		missing = append(missing, "catalog_version")
	}
	return missing
}

// Describe 返回可读的校验回执（错误码 + 说明），供上层直接记入错误日志。
func Describe(a model.AuditEntry) string {
	if err := Validate(a); err != nil {
		return fmt.Sprintf("%s: %v", ErrorCode(err), err)
	}
	return "AUDIT_OK"
}
