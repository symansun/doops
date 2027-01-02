package dialect

import (
	"strings"
	"unicode"
)

// TokenKind classifies SQL lexical tokens.
type TokenKind int

const (
	TokenWord TokenKind = iota
	TokenString
	TokenNumber
	TokenSymbol
)

// Token is a single SQL lexical unit with comments removed (except MySQL
// executable comments /*! ... */, whose inner tokens ARE exposed so hidden
// writes cannot bypass policy checks).
type Token struct {
	Kind  TokenKind
	Value string
	Upper string
}

// Statement represents one lexically separated SQL statement.
type Statement struct {
	Raw    string
	Tokens []Token
}

// SplitStatements splits a SQL script into individual non-empty statements
// while respecting string literals, quoted identifiers, line/block comments,
// MySQL executable comments, and PostgreSQL dollar-quoted strings.
func SplitStatements(sql string, engine string) []Statement {
	var stmts []Statement
	var curRaw strings.Builder
	var curTokens []Token

	flush := func() {
		raw := strings.TrimSpace(curRaw.String())
		if len(curTokens) > 0 && raw != "" {
			stmts = append(stmts, Statement{
				Raw:    raw,
				Tokens: curTokens,
			})
		}
		curRaw.Reset()
		curTokens = nil
	}

	n := len(sql)
	i := 0
	isMySQL := strings.EqualFold(engine, "mysql")
	isPostgres := strings.EqualFold(engine, "postgres")

	for i < n {
		ch := sql[i]

		// Whitespace
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			curRaw.WriteByte(ch)
			i++
			continue
		}

		// Statement separator
		if ch == ';' {
			flush()
			i++
			continue
		}

		// Line comment: -- ...
		if ch == '-' && i+1 < n && sql[i+1] == '-' {
			start := i
			i += 2
			for i < n && sql[i] != '\n' {
				i++
			}
			curRaw.WriteString(sql[start:i])
			continue
		}

		// MySQL hash line comment: # ...
		if isMySQL && ch == '#' {
			start := i
			i++
			for i < n && sql[i] != '\n' {
				i++
			}
			curRaw.WriteString(sql[start:i])
			continue
		}

		// Block comment: /* ... */ (handle MySQL executable comment /*! ... */)
		if ch == '/' && i+1 < n && sql[i+1] == '*' {
			if isMySQL && i+2 < n && sql[i+2] == '!' {
				// Executable comment: skip /*!<digits> prefix and parse inner tokens
				curRaw.WriteString("/*!")
				i += 3
				for i < n && sql[i] >= '0' && sql[i] <= '9' {
					curRaw.WriteByte(sql[i])
					i++
				}
				continue
			}
			start := i
			i += 2
			depth := 1
			for i < n && depth > 0 {
				if isPostgres && sql[i] == '/' && i+1 < n && sql[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if sql[i] == '*' && i+1 < n && sql[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				i++
			}
			curRaw.WriteString(sql[start:i])
			continue
		}

		// Closing delimiter of a MySQL executable comment
		if isMySQL && ch == '*' && i+1 < n && sql[i+1] == '/' {
			curRaw.WriteString("*/")
			i += 2
			continue
		}

		// PostgreSQL dollar-quoted string: $tag$...$tag$
		if isPostgres && ch == '$' {
			if tag, endTagIdx, ok := matchDollarTag(sql, i); ok {
				start := i
				i = endTagIdx
				closePos := strings.Index(sql[i:], tag)
				if closePos >= 0 {
					i += closePos + len(tag)
				} else {
					i = n
				}
				lit := sql[start:i]
				curRaw.WriteString(lit)
				curTokens = append(curTokens, Token{Kind: TokenString, Value: lit})
				continue
			}
		}

		// Single-quoted string literal
		if ch == '\'' {
			start := i
			i++
			for i < n {
				if sql[i] == '\\' && isMySQL && i+1 < n {
					i += 2
					continue
				}
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			lit := sql[start:i]
			curRaw.WriteString(lit)
			curTokens = append(curTokens, Token{Kind: TokenString, Value: lit})
			continue
		}

		// Double-quoted identifier / string or backtick identifier
		if ch == '"' || ch == '`' {
			quote := ch
			start := i
			i++
			for i < n {
				if sql[i] == '\\' && isMySQL && quote == '"' && i+1 < n {
					i += 2
					continue
				}
				if sql[i] == quote {
					if i+1 < n && sql[i+1] == quote {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			lit := sql[start:i]
			curRaw.WriteString(lit)
			kind := TokenWord
			if quote == '"' && isMySQL {
				kind = TokenString
			}
			curTokens = append(curTokens, Token{Kind: kind, Value: lit, Upper: strings.ToUpper(lit)})
			continue
		}

		// Word / identifier / keyword
		if isWordStart(ch) {
			start := i
			i++
			for i < n && isWordContinue(sql[i]) {
				i++
			}
			word := sql[start:i]
			curRaw.WriteString(word)
			curTokens = append(curTokens, Token{Kind: TokenWord, Value: word, Upper: strings.ToUpper(word)})
			continue
		}

		// Number
		if ch >= '0' && ch <= '9' {
			start := i
			i++
			for i < n && ((sql[i] >= '0' && sql[i] <= '9') || sql[i] == '.') {
				i++
			}
			num := sql[start:i]
			curRaw.WriteString(num)
			curTokens = append(curTokens, Token{Kind: TokenNumber, Value: num})
			continue
		}

		// Any other symbol
		curRaw.WriteByte(ch)
		curTokens = append(curTokens, Token{Kind: TokenSymbol, Value: string(ch), Upper: string(ch)})
		i++
	}

	flush()
	return stmts
}

func matchDollarTag(sql string, pos int) (string, int, bool) {
	n := len(sql)
	if pos >= n || sql[pos] != '$' {
		return "", 0, false
	}
	j := pos + 1
	if j < n && sql[j] == '$' {
		return "$$", j + 1, true
	}
	if j >= n || !isDollarTagStart(sql[j]) {
		return "", 0, false
	}
	j++
	for j < n && isDollarTagContinue(sql[j]) {
		j++
	}
	if j < n && sql[j] == '$' {
		return sql[pos : j+1], j + 1, true
	}
	return "", 0, false
}

func isDollarTagStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isDollarTagContinue(b byte) bool {
	return isDollarTagStart(b) || (b >= '0' && b <= '9')
}

func isWordStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b >= 0x80
}

func isWordContinue(b byte) bool {
	if isWordStart(b) || (b >= '0' && b <= '9') || b == '$' {
		return true
	}
	return unicode.IsLetter(rune(b))
}
