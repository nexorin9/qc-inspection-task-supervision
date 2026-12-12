package engine

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"qc-inspection-task-supervision/internal/model"
)

// TaskSpec 是一次「下发检查单」的期望运行态声明。
//
// 形状对应源产品 CreateOpts 的多要素声明：查哪几项、怎么取证、什么时候交、
// 归哪个科室、挂哪个口径、 revision 多少；本包只把领域对象换成检查单。
type TaskSpec struct {
	BatchNo        string
	TaskID         string
	CheckItems     []model.CheckItem
	EvidenceMode   model.EvidenceMode
	Deadline       time.Time
	DeptCode       string
	DeptName       string
	CatalogVersion string
	PolicyVersion  string
	Revision       int
	IssuedAt       time.Time
}

// 装配失败稳定错误码。
const (
	SpecCodeMissingField  = "SPEC_MISSING_FIELD"
	SpecCodeCatalogAbsent = "CATALOG_NOT_REGISTERED"
	SpecCodeDeptAbsent    = "DEPT_NOT_FOUND"
)

var (
	ErrSpecMissingField     = errors.New("检查单声明缺少必填字段")
	ErrCatalogNotRegistered = errors.New("口径版本未登记")
	ErrDeptNotFound         = errors.New("科室字典中无此科室")
)

// SpecError 是带稳定错误码的装配错误。
type SpecError struct {
	Code    string
	Message string
}

func (e *SpecError) Error() string { return e.Code + ": " + e.Message }

// SpecErrorCode 从错误中提取稳定错误码，非 SpecError 返回空串。
func SpecErrorCode(err error) string {
	var se *SpecError
	if errors.As(err, &se) {
		return se.Code
	}
	return ""
}

// CatalogRegistry 是口径版本登记视图（由条款库实现，engine 不依赖具体载体）。
type CatalogRegistry interface {
	HasVersion(version string) bool
}

// DeptDictionary 是 HIS 科室字典视图。
type DeptDictionary interface {
	HasDept(code string) bool
}

// CatalogSet 是内存口径版本登记表。
type CatalogSet struct {
	mu       sync.RWMutex
	versions map[string]bool
}

// NewCatalogSet 构造登记表。
func NewCatalogSet(versions ...string) *CatalogSet {
	s := &CatalogSet{versions: map[string]bool{}}
	for _, v := range versions {
		s.Add(v)
	}
	return s
}

// Add 登记一个版本。
func (s *CatalogSet) Add(version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.versions == nil {
		s.versions = map[string]bool{}
	}
	s.versions[version] = true
}

// HasVersion 实现 CatalogRegistry。
func (s *CatalogSet) HasVersion(version string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.versions[version]
}

// DeptSet 是内存科室字典。AllowAnyNonEmpty 表示未接入 HIS 字典时只校验非空。
type DeptSet struct {
	mu               sync.RWMutex
	codes            map[string]bool
	AllowAnyNonEmpty bool
}

// NewDeptSet 构造科室字典。
func NewDeptSet(codes ...string) *DeptSet {
	s := &DeptSet{codes: map[string]bool{}}
	for _, c := range codes {
		s.codes[c] = true
	}
	return s
}

// Add 登记一个科室编码。
func (s *DeptSet) Add(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.codes == nil {
		s.codes = map[string]bool{}
	}
	s.codes[code] = true
}

// HasDept 实现 DeptDictionary。
func (s *DeptSet) HasDept(code string) bool {
	if code == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.AllowAnyNonEmpty {
		return true
	}
	return s.codes[code]
}

// AssembleError 返回可读的装配错误（仅用于日志）。
func AssembleError(code, msg string) error {
	return &SpecError{Code: code, Message: fmt.Sprintf("%s：%s", code, msg)}
}
