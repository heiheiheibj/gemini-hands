// Package jsontext quotes strings as JSON without escaping non-ASCII characters.
package jsontext

import (
	"fmt"
	"strings"
)

// Quote returns a JSON string literal. UTF-8 characters are left as themselves
// so a workspace path stays readable in tool results.
func Quote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
				continue
			}
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// QuoteArray returns a JSON array of strings.
func QuoteArray(items []string) string {
	parts := make([]string, 0, len(items))
	for _, s := range items {
		parts = append(parts, Quote(s))
	}
	return "[" + strings.Join(parts, ",") + "]"
}
