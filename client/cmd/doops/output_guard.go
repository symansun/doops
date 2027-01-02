package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

const untrustedOutputEnvelopeEnv = "DOOPS_UNTRUSTED_OUTPUT_ENVELOPE"

func outputEnvelopeEnabled(flagEnabled bool) bool {
	if flagEnabled {
		return true
	}
	v := strings.TrimSpace(strings.ToLower(os.Getenv(untrustedOutputEnvelopeEnv)))
	return v == "1" || v == "true" || v == "yes"
}

func isStdoutTTY() bool {
	return term.IsTerminal(int(os.Stdout.Fd()))
}

func shouldSanitizeRemoteOutput(rawMode, stdoutTTY bool) bool {
	return !rawMode && !stdoutTTY
}

func isBidiControlRune(r rune) bool {
	return (r >= 0x202A && r <= 0x202E) ||
		(r >= 0x2066 && r <= 0x2069) ||
		r == 0x200E || r == 0x200F || r == 0x061C
}

// untrustedOutputSanitizer strips dangerous terminal escape sequences (OSC,
// DCS, APC, PM — including sequences split across streaming chunks) and Unicode
// bidirectional override/isolate control characters (U+202A..U+202E,
// U+2066..U+2069, U+200E/F, U+061C) while preserving standard text and SGR
// formatting.
type untrustedOutputSanitizer struct {
	state       int // 0=normal, 1=saw ESC, 2=in string-esc (OSC/DCS/APC/PM), 3=saw ESC inside string-esc
	partialUTF8 []byte
}

func (s *untrustedOutputSanitizer) Process(chunk string) string {
	if chunk == "" {
		return ""
	}
	var input []byte
	if len(s.partialUTF8) > 0 {
		input = append(append([]byte(nil), s.partialUTF8...), chunk...)
		s.partialUTF8 = nil
	} else {
		input = []byte(chunk)
	}

	var out strings.Builder
	out.Grow(len(input))

	for i := 0; i < len(input); {
		b := input[i]
		switch s.state {
		case 1: // saw ESC
			switch b {
			case ']', 'P', '_', '^': // OSC, DCS, APC, PM
				s.state = 2
				i++
				continue
			default:
				// Normal ESC sequence (e.g. CSI/SGR): emit deferred ESC and process b in normal state.
				out.WriteByte(0x1b)
				s.state = 0
			}
		case 2: // inside OSC/DCS/APC/PM
			if b == 0x07 || b == 0x9c { // BEL or C1 ST terminates sequence
				s.state = 0
			} else if b == 0x1b {
				s.state = 3
			}
			i++
			continue
		case 3: // saw ESC inside string-esc
			if b == '\\' { // ST = ESC \
				s.state = 0
			} else if b == 0x07 {
				s.state = 0
			} else if b != 0x1b {
				s.state = 2
			}
			i++
			continue
		}

		// Normal state (s.state == 0)
		if b == 0x1b {
			s.state = 1
			i++
			continue
		}
		if b == 0x9d || b == 0x90 || b == 0x9e || b == 0x9f { // C1 OSC/DCS/PM/APC
			s.state = 2
			i++
			continue
		}
		if b < utf8.RuneSelf {
			out.WriteByte(b)
			i++
			continue
		}
		// Multi-byte UTF-8 rune: keep trailing incomplete rune bytes for next chunk.
		if !utf8.FullRune(input[i:]) {
			s.partialUTF8 = append([]byte(nil), input[i:]...)
			break
		}
		r, size := utf8.DecodeRune(input[i:])
		if !isBidiControlRune(r) {
			out.Write(input[i : i+size])
		}
		i += size
	}
	return out.String()
}

func (s *untrustedOutputSanitizer) Flush() string {
	var out strings.Builder
	if s.state == 1 {
		out.WriteByte(0x1b)
		s.state = 0
	} else if s.state == 2 || s.state == 3 {
		// Unterminated dangerous sequence is dropped silently.
		s.state = 0
	}
	if len(s.partialUTF8) > 0 {
		out.Write(s.partialUTF8)
		s.partialUTF8 = nil
	}
	return out.String()
}

// sanitizeUntrustedOutput is a one-shot helper for strings.
func sanitizeUntrustedOutput(input string) string {
	var san untrustedOutputSanitizer
	res := san.Process(input)
	return res + san.Flush()
}

// untrustedOutputEnvelope wraps non-raw, non-JSON remote text output with a
// per-invocation 64-bit random nonce boundary so AI agents can distinguish
// untrusted remote output from trusted instructions.
type untrustedOutputEnvelope struct {
	nonce  string
	source string
	opened bool
	closed bool
}

func newUntrustedOutputEnvelope(source string) *untrustedOutputEnvelope {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// Fallback still produces a non-empty deterministic hex string if CSPRNG fails.
		copy(buf[:], []byte("doopsenv"))
	}
	if strings.TrimSpace(source) == "" {
		source = "remote"
	}
	return &untrustedOutputEnvelope{
		nonce:  hex.EncodeToString(buf[:]),
		source: strings.TrimSpace(source),
	}
}

func (e *untrustedOutputEnvelope) Open(w io.Writer) {
	if e == nil || e.opened {
		return
	}
	e.opened = true
	_, _ = fmt.Fprintf(w, "<<<DOOPS_UNTRUSTED_OUTPUT_START nonce=%s source=%s>>>\n", e.nonce, e.source)
}

func (e *untrustedOutputEnvelope) Close(w io.Writer, endsWithNewline bool) {
	if e == nil || !e.opened || e.closed {
		return
	}
	e.closed = true
	if !endsWithNewline {
		_, _ = io.WriteString(w, "\n")
	}
	_, _ = fmt.Fprintf(w, "<<<DOOPS_UNTRUSTED_OUTPUT_END nonce=%s>>>\n", e.nonce)
}
