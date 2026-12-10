package tenantschema

import (
	"strings"
	"unicode"
)

// Token is one SQL token. Line is its source line, starting at one.
type Token struct {
	Text string
	Line int
}

// Tokens removes comments and preserves quoted values as indivisible tokens.
// It folds unquoted names to lower case.
func Tokens(source string) []Token {
	var tokens []Token
	line := 1
	for i := 0; i < len(source); {
		ch := source[i]
		if ch == '\n' {
			line++
			i++
			continue
		}
		if unicode.IsSpace(rune(ch)) {
			i++
			continue
		}
		if strings.HasPrefix(source[i:], "--") {
			for i < len(source) && source[i] != '\n' {
				i++
			}
			continue
		}
		if strings.HasPrefix(source[i:], "/*") {
			i += 2
			depth := 1
			for i < len(source) && depth > 0 {
				switch {
				case strings.HasPrefix(source[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(source[i:], "*/"):
					depth--
					i += 2
				default:
					if source[i] == '\n' {
						line++
					}
					i++
				}
			}
			continue
		}
		start, at := i, line
		if ch == '\'' || ch == '"' {
			i++
			for i < len(source) {
				if source[i] == '\n' {
					line++
				}
				if source[i] == ch {
					i++
					if i < len(source) && source[i] == ch {
						i++
						continue
					}
					break
				}
				i++
			}
			value := source[start:i]
			if ch == '"' {
				value = strings.ReplaceAll(strings.Trim(value, "\""), "\"\"", "\"")
			}
			tokens = append(tokens, Token{value, at})
			continue
		}
		if ch == '$' {
			end := i + 1
			for end < len(source) && (isWord(source[end]) || source[end] == '$') {
				if source[end] == '$' {
					end++
					break
				}
				end++
			}
			if end > i+1 && source[end-1] == '$' {
				tag := source[i:end]
				if closeAt := strings.Index(source[end:], tag); closeAt >= 0 {
					i = end + closeAt + len(tag)
					line += strings.Count(source[start:i], "\n")
					tokens = append(tokens, Token{source[start:i], at})
					continue
				}
			}
		}
		if isWord(ch) || ch == '$' || ch == '@' {
			i++
			for i < len(source) && isWord(source[i]) {
				i++
			}
		} else {
			i++
		}
		tokens = append(tokens, Token{strings.ToLower(source[start:i]), at})
	}
	return tokens
}

func isWord(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_'
}
