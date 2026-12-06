// Package kernel contains small, dependency-free boundaries shared by the
// Gateway server and its runtime adapters.
package kernel

import (
	"net/url"
	"strings"
)

const unparsableURLPlaceholder = "<unparsable-url>"

// urlTokenDelimiters end one scheme:// URL token inside free-form error text.
// Go's url.Error wraps its URL in double quotes, and nested error messages add
// the quote and bracket forms. Parenthesis is deliberately absent because it
// is legal inside a path.
const urlTokenDelimiters = " \t\r\n\"'\x60<>"

// ScrubURLCredentials rewrites every URL in text so that only the scheme, host
// (with port) and path survive. Userinfo, query and fragment are removed. An
// upstream transport error stringifies its full target, so a token that a
// client put in the query, or credentials a legacy upstream URL carried in
// userinfo, would otherwise reach an audit row verbatim.
//
// A URL is any "scheme://" token whose scheme matches RFC 3986
// ([A-Za-z][A-Za-z0-9+.-]*), not only http(s). Query is dropped for every
// scheme, and a URL that cannot be parsed is replaced as a whole by
// "<unparsable-url>".
func ScrubURLCredentials(text string) string {
	if text == "" {
		return text
	}
	var out strings.Builder
	out.Grow(len(text))
	for i := 0; i < len(text); {
		start := nextURLStart(text, i)
		if start < 0 {
			out.WriteString(text[i:])
			break
		}
		out.WriteString(text[i:start])
		end := start
		for end < len(text) && !strings.ContainsRune(urlTokenDelimiters, rune(text[end])) {
			end++
		}
		out.WriteString(scrubOneURL(text[start:end]))
		i = end
	}
	return out.String()
}

// nextURLStart returns the index of the scheme of the first "scheme://" token
// at or after from, or -1 when the text holds no further URL. The scheme is
// walked backwards from the colon so a word that merely ends in "://" keeps
// its whole word as the scheme. A token whose prospective scheme does not
// start with a letter is not a URL and stays untouched.
func nextURLStart(text string, from int) int {
	for from < len(text) {
		offset := strings.Index(text[from:], "://")
		if offset < 0 {
			return -1
		}
		colon := from + offset
		start := colon
		for start > 0 && isURLSchemeChar(text[start-1]) {
			start--
		}
		if start < colon && isURLSchemeStart(text[start]) {
			return start
		}
		from = colon + 1
	}
	return -1
}

func isURLSchemeStart(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z'
}

func isURLSchemeChar(b byte) bool {
	return isURLSchemeStart(b) || b >= '0' && b <= '9' || b == '+' || b == '-' || b == '.'
}

// scrubOneURL keeps scheme, host (with port) and path of one scheme:// URL and
// drops userinfo, query and fragment. http(s) keeps its historical strictness:
// an empty host fails closed. Other schemes may legitimately omit the authority
// (file:///path, unix:///run/x.sock); for those the URL fails closed only when it
// carries nothing but the scheme itself (a://). Anything Go's URL parser cannot
// read, or any opaque shape, still fails closed.
func scrubOneURL(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Opaque != "" {
		return unparsableURLPlaceholder
	}
	httpScheme := parsed.Scheme == "http" || parsed.Scheme == "https"
	if parsed.Host == "" && (httpScheme || parsed.Path == "") {
		return unparsableURLPlaceholder
	}
	return parsed.Scheme + "://" + parsed.Host + parsed.EscapedPath()
}
