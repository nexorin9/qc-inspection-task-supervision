package engine

import "sync"

// NSMap 是按命名空间（批次）分区的泛型内存视图。
//
// 事实仍以 store 中的复合键为准；这里只做内存索引与批次隔离，
// 未命中一律返回 ErrTaskNotFound，不跨批次兜底。
type NSMap[T any] struct {
	mu      sync.RWMutex
	objects map[string]map[string]T
}

// NewNSMap 构造一个空的命名空间映射。
func NewNSMap[T any]() *NSMap[T] {
	return &NSMap[T]{objects: map[string]map[string]T{}}
}

// Add 在命名空间 ns 下放入一个键值对象。
func (m *NSMap[T]) Add(ns, key string, value T) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objects == nil {
		m.objects = map[string]map[string]T{}
	}
	inner, ok := m.objects[ns]
	if !ok {
		inner = map[string]T{}
		m.objects[ns] = inner
	}
	inner[key] = value
}

// AddWithNamespace 与 Add 同义，保留该命名以便与源机制对齐。
func (m *NSMap[T]) AddWithNamespace(ns, key string, value T) { m.Add(ns, key, value) }

// Get 取命名空间 ns 下的对象；未命中返回 ErrTaskNotFound。
func (m *NSMap[T]) Get(ns, key string) (T, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var zero T
	inner, ok := m.objects[ns]
	if !ok {
		return zero, &ErrTaskNotFound{BatchNo: ns, TaskID: key}
	}
	v, ok := inner[key]
	if !ok {
		return zero, &ErrTaskNotFound{BatchNo: ns, TaskID: key}
	}
	return v, nil
}

// GetAll 返回某命名空间下的全部对象（值拷贝，不保证顺序）。
func (m *NSMap[T]) GetAll(ns string) []T {
	m.mu.RLock()
	defer m.mu.RUnlock()
	inner := m.objects[ns]
	out := make([]T, 0, len(inner))
	for _, v := range inner {
		out = append(out, v)
	}
	return out
}

// Namespaces 返回全部命名空间名（升序）。
func (m *NSMap[T]) Namespaces() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.objects))
	for ns := range m.objects {
		out = append(out, ns)
	}
	sortStrings(out)
	return out
}

// Len 返回某命名空间下的对象数。
func (m *NSMap[T]) Len(ns string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.objects[ns])
}

// sortStrings 是本地小工具，避免为排序引入额外依赖。
func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}
