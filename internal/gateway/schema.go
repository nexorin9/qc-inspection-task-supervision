package gateway

import "encoding/json"

// ValidateSchema 按 JSON Schema 的一个实用子集校验结构化输出。
// 支持 type / properties / required / items / enum / minItems / maxItems /
// minLength / additionalProperties，覆盖本包下发的两个输出契约。
func ValidateSchema(value any, schemaRaw json.RawMessage) bool {
	var s map[string]any
	if json.Unmarshal(schemaRaw, &s) != nil {
		return false
	}
	return validateValue(value, s)
}

func validateValue(v any, s map[string]any) bool {
	if t, ok := stringField(s, "type"); ok && !matchType(v, t) {
		return false
	}
	if enum, ok := s["enum"].([]any); ok {
		found := false
		for _, e := range enum {
			if e == v {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if minLen, ok := numberField(s, "minLength"); ok {
		str, isStr := v.(string)
		if !isStr || float64(len([]rune(str))) < minLen {
			return false
		}
	}

	switch typed := v.(type) {
	case map[string]any:
		props, _ := s["properties"].(map[string]any)
		if required, ok := s["required"].([]any); ok {
			for _, r := range required {
				key, isStr := r.(string)
				if !isStr {
					return false
				}
				if _, exists := typed[key]; !exists {
					return false
				}
			}
			_ = props
		}
		for key, val := range typed {
			ps, exists := props[key]
			if !exists {
				if allow, has := s["additionalProperties"].(bool); has && !allow {
					return false
				}
				continue
			}
			sub, ok := ps.(map[string]any)
			if !ok || !validateValue(val, sub) {
				return false
			}
		}
	case []any:
		if min, ok := numberField(s, "minItems"); ok && float64(len(typed)) < min {
			return false
		}
		if max, ok := numberField(s, "maxItems"); ok && float64(len(typed)) > max {
			return false
		}
		if items, ok := s["items"].(map[string]any); ok {
			for _, item := range typed {
				if !validateValue(item, items) {
					return false
				}
			}
		}
	}
	return true
}

func matchType(v any, t string) bool {
	switch t {
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == float64(int64(f))
	case "number":
		_, ok := v.(float64)
		return ok
	case "null":
		return v == nil
	default:
		return false
	}
}

func stringField(m map[string]any, key string) (string, bool) {
	v, ok := m[key].(string)
	return v, ok
}

func numberField(m map[string]any, key string) (float64, bool) {
	v, ok := m[key].(float64)
	return v, ok
}
