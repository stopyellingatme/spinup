package tenantschema

import (
	"strings"
	"unicode"
)

// Token is one SQL token. Line is its source line, starting at one.
type Token struct {
	Text   string
	Line   int
	Quoted bool
}

// LineComment is a real line comment after only whitespace on its source line.
type LineComment struct {
	Text             string
	Start, End, Line int
}

// Tokens removes comments and preserves quoted values as indivisible tokens.
// It folds unquoted names to lower case.
func Tokens(source string) []Token {
	tokens, _, _ := Scan(source)
	return tokens
}

// Scan reads SQL tokens and comments without interpreting text inside quoted values.
// The last result is false for an unfinished string or block comment.
func Scan(source string) ([]Token, []LineComment, bool) {
	var tokens []Token
	var comments []LineComment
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
			start := i
			for i < len(source) && source[i] != '\n' {
				i++
			}
			lineStart := strings.LastIndexByte(source[:start], '\n') + 1
			if strings.TrimSpace(source[lineStart:start]) == "" {
				comments = append(comments, LineComment{source[start:i], lineStart, i, line})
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
			if depth != 0 {
				return tokens, comments, false
			}
			continue
		}
		start, at := i, line
		escape := (ch == 'E' || ch == 'e') && i+1 < len(source) && source[i+1] == '\''
		if escape {
			i++
			ch = '\''
		}
		if ch == '\'' || ch == '"' {
			i++
			closed := false
			for i < len(source) {
				if escape && source[i] == '\\' {
					i++
					if i < len(source) {
						if source[i] == '\n' {
							line++
						}
						i++
					}
					continue
				}
				if source[i] == '\n' {
					line++
				}
				if source[i] == ch {
					i++
					if i < len(source) && source[i] == ch {
						i++
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return tokens, comments, false
			}
			value := source[start:i]
			if ch == '"' {
				value = strings.ReplaceAll(source[start+1:i-1], "\"\"", "\"")
			}
			tokens = append(tokens, Token{Text: value, Line: at, Quoted: ch == '"'})
			continue
		}
		if ch == '$' {
			end := i + 1
			if end < len(source) && isNameStart(source[end]) {
				for end < len(source) && isWord(source[end]) {
					end++
				}
			}
			if end < len(source) && source[end] == '$' {
				end++
				tag := source[i:end]
				closeAt := strings.Index(source[end:], tag)
				if closeAt < 0 {
					return tokens, comments, false
				}
				i = end + closeAt + len(tag)
				line += strings.Count(source[start:i], "\n")
				tokens = append(tokens, Token{Text: source[start:i], Line: at})
				continue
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
		tokens = append(tokens, Token{Text: strings.ToLower(source[start:i]), Line: at})
	}
	return tokens, comments, true
}

func isWord(ch byte) bool {
	return isNameStart(ch) || ch >= '0' && ch <= '9'
}

func isNameStart(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch == '_' || ch >= 0x80
}
