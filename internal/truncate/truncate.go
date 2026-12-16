// Package truncate shortens text to a byte budget.
package truncate

import "unicode/utf8"

// UTF8 is the longest prefix of text of at most maxBytes bytes that does not
// end in a split UTF-8 sequence.
func UTF8(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}

	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}

	return text[:cut]
}
