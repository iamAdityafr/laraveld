package devconfig

import (
	"errors"
	"strings"
)

const (
	argSeparators      = " \t\r\n"
	doubleQuoteEscapes = "$`\"\\"
	singleQuote        = '\''
	doubleQuote        = '"'
	backslash          = '\\'
	newline            = '\n'
)

var (
	errUnterminatedQuote = errors.New("unterminated quote")
	errTrailingBackslash = errors.New("trailing backslash")
)

type splitter struct {
	args    []string
	word    strings.Builder
	inWord  bool
	quote   rune
	escaped bool
}

func splitArgs(s string) ([]string, error) {
	var sp splitter

	for _, r := range s {
		sp.step(r)
	}

	if sp.escaped {
		return nil, errTrailingBackslash
	}

	if sp.quote != 0 {
		return nil, errUnterminatedQuote
	}

	sp.endWord()

	return sp.args, nil
}

func (sp *splitter) step(r rune) {
	switch {
	case sp.escaped:
		sp.escape(r)
	case sp.quote == singleQuote:
		sp.singleQuoted(r)
	case sp.quote == doubleQuote:
		sp.doubleQuoted(r)
	default:
		sp.unquoted(r)
	}
}

func (sp *splitter) escape(r rune) {
	sp.escaped = false

	if r == newline {
		return
	}

	if sp.quote == doubleQuote && !strings.ContainsRune(doubleQuoteEscapes, r) {
		sp.write(backslash)
	}

	sp.write(r)
}

func (sp *splitter) singleQuoted(r rune) {
	if r == singleQuote {
		sp.quote = 0

		return
	}

	sp.write(r)
}

func (sp *splitter) doubleQuoted(r rune) {
	switch r {
	case doubleQuote:
		sp.quote = 0
	case backslash:
		sp.escaped = true
	default:
		sp.write(r)
	}
}

func (sp *splitter) unquoted(r rune) {
	switch {
	case r == backslash:
		sp.escaped = true
	case r == singleQuote, r == doubleQuote:
		sp.quote = r
		sp.inWord = true
	case strings.ContainsRune(argSeparators, r):
		sp.endWord()
	default:
		sp.write(r)
	}
}

func (sp *splitter) write(r rune) {
	sp.word.WriteRune(r)
	sp.inWord = true
}

func (sp *splitter) endWord() {
	if !sp.inWord {
		return
	}

	sp.args = append(sp.args, sp.word.String())
	sp.word.Reset()
	sp.inWord = false
}
