// Package ansi cleans a line of container output to what a terminal would
// show of it, safe to print or to render: decision
// 2026-11-18-verbose-agent-output. The daemon's verbose view and the web
// page's output use it.
package ansi

import (
	"strings"
	"unicode/utf8"
)

// Clean returns line as a terminal would leave it, safe to print: only
// printable text, tabs and, when color is set, colour codes (SGR) survive.
// Every other escape (cursor moves, OSC titles and clipboard, modes) and
// control character is dropped. A carriage return or a move to column 1
// starts the line over, so a progress bar keeps its last frame; a last frame
// with nothing visible gives the one before it. With colour, the line ends
// with a reset so it does not bleed into the next.
func Clean(line string, color bool) string {
	var frame, last strings.Builder
	visible, lastVisible := false, false
	restart := func() {
		if visible {
			last.Reset()
			last.WriteString(frame.String())
			lastVisible = true
		}
		frame.Reset()
		visible = false
	}
	for i := 0; i < len(line); {
		c := line[i]
		switch {
		case c == 0x1b:
			n, sgr, col1 := escape(line[i:])
			if sgr && color {
				frame.WriteString(line[i : i+n])
			} else if col1 {
				restart()
			}
			i += n
		case c == '\r':
			restart()
			i++
		case c == '\t':
			frame.WriteByte(c)
			i++
		case c < 0x20 || c == 0x7f:
			i++
		default:
			r, size := utf8.DecodeRuneInString(line[i:])
			i += size
			switch {
			case r >= 0x80 && r <= 0x9f: // C1 controls, such as an 8-bit CSI
				continue
			case r == utf8.RuneError && size == 1:
				frame.WriteRune(utf8.RuneError)
			default:
				frame.WriteRune(r)
			}
			if r != ' ' {
				visible = true
			}
		}
	}
	out := frame.String()
	if !visible && lastVisible {
		out = last.String()
	}
	if strings.Contains(out, "\x1b") {
		out += "\x1b[0m"
	}
	return out
}

// escape measures the escape sequence at the start of s (s[0] is ESC) and
// says whether it is a plain SGR, `ESC [ digits ; : m`, or a move to column 1,
// `ESC [ G` or `ESC [ 1 G`. A string sequence (OSC, DCS, SOS, PM, APC) runs
// to its terminator, or to the end of s when it has none.
func escape(s string) (n int, sgr, col1 bool) {
	if len(s) < 2 {
		return len(s), false, false
	}
	switch s[1] {
	case '[':
		j := 2
		for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
			j++
		}
		params := s[2:j]
		k := j
		for k < len(s) && s[k] >= 0x20 && s[k] <= 0x2f {
			k++
		}
		if k == len(s) || s[k] < 0x40 || s[k] > 0x7e {
			return k, false, false // malformed: drop what was read
		}
		plain := k == j
		sgr = plain && s[k] == 'm' && strings.Trim(params, "0123456789;:") == ""
		col1 = plain && s[k] == 'G' && (params == "" || params == "1")
		return k + 1, sgr, col1
	case ']', 'P', 'X', '^', '_':
		for j := 2; j < len(s); j++ {
			if s[j] == 0x07 {
				return j + 1, false, false
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2, false, false
			}
		}
		return len(s), false, false
	default:
		j := 1
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j < len(s) && s[j] >= 0x30 && s[j] <= 0x7e {
			j++
		}
		return j, false, false
	}
}
