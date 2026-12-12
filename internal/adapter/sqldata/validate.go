package sqldata

import "strings"

// ValidateReadOnlyQuery 校验查询入口只接受单条 SELECT/WITH 只读查询。
//
// 机制：先剥离注释与字符串字面量，再在括号深度 0 上收集关键字与分号。
// 这样既不会把 WHERE note='delete' 误判成写语句，也能拦截
// 「多语句」「WITH ... INSERT」「SELECT ... INTO 表」等写路径。
func ValidateReadOnlyQuery(query string) error {
	s := strings.TrimSpace(query)
	if s == "" {
		return &SqlError{Code: ErrorCodeQuery, Message: "查询语句为空"}
	}
	// 允许末尾一个分号；去掉后再出现分号即为多语句。
	trimmed := strings.TrimSpace(s)
	if strings.HasSuffix(trimmed, ";") {
		trimmed = strings.TrimSpace(trimmed[:len(trimmed)-1])
	}
	tokens, semis := scanTopLevel(trimmed)
	if len(semis) > 0 {
		return &SqlError{Code: ErrorCodeMultiStmt, Message: "只允许单条查询，检测到多条语句", Detail: "分号分隔的语句被拒绝"}
	}
	if len(tokens) == 0 {
		return &SqlError{Code: ErrorCodeQuery, Message: "查询语句无有效标记"}
	}
	first := tokens[0]
	if first != "SELECT" && first != "WITH" {
		return &SqlError{Code: ErrorCodeWriteBlocked, Message: "只允许 SELECT/WITH 只读查询", Detail: "语句以 " + first + " 开头"}
	}
	for _, t := range tokens {
		switch t {
		case "INSERT", "UPDATE", "DELETE", "REPLACE", "MERGE", "CREATE", "DROP", "ALTER",
			"TRUNCATE", "GRANT", "REVOKE", "PRAGMA", "ATTACH", "DETACH", "VACUUM",
			"BEGIN", "COMMIT", "ROLLBACK", "EXEC", "EXECUTE", "CALL", "SET", "COPY", "LOAD":
			return &SqlError{Code: ErrorCodeWriteBlocked, Message: "查询中含写操作关键字", Detail: t}
		case "INTO":
			// SELECT ... INTO 表 / OUTFILE 是写路径，禁止。
			return &SqlError{Code: ErrorCodeWriteBlocked, Message: "禁止 SELECT ... INTO 写路径", Detail: t}
		}
	}
	return nil
}

// scanTopLevel 返回括号深度 0 上的大写关键字/词元，以及深度 0 的分号位置。
// 字符串字面量（单引号/双引号/反引号）与注释内的内容都被跳过。
func scanTopLevel(s string) ([]string, []int) {
	var tokens []string
	var semis []int
	var word strings.Builder
	depth := 0
	flush := func() {
		if word.Len() > 0 {
			tokens = append(tokens, word.String())
			word.Reset()
		}
	}
	for i := 0; i < len(s); {
		c := s[i]
		if depth == 0 && c == ';' {
			flush()
			semis = append(semis, i)
			i++
			continue
		}
		// 注释
		if c == '-' && i+1 < len(s) && s[i+1] == '-' {
			flush()
			for i < len(s) && s[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < len(s) && s[i+1] == '*' {
			flush()
			i += 2
			for i+1 < len(s) && !(s[i] == '*' && s[i+1] == '/') {
				i++
			}
			i += 2
			continue
		}
		// 字符串字面量：内部的分号/关键字不算语句结构。
		if c == '\'' || c == '"' || c == '`' {
			flush()
			quote := c
			i++
			for i < len(s) {
				if s[i] == quote {
					if i+1 < len(s) && s[i+1] == quote { // 转义引号
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			continue
		}
		if c == '(' {
			flush()
			depth++
			i++
			continue
		}
		if c == ')' {
			flush()
			if depth > 0 {
				depth--
			}
			i++
			continue
		}
		if isWordByte(c) {
			word.WriteByte(upper(c))
			i++
			continue
		}
		flush()
		i++
	}
	flush()
	return tokens, semis
}

func isWordByte(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_'
}

func upper(c byte) byte {
	if c >= 'a' && c <= 'z' {
		return c - 'a' + 'A'
	}
	return c
}
