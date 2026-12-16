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

func splitArgs(text string) ([]string, error) {
	var split splitter

	for _, char := range text {
		split.step(char)
	}

	if split.escaped {
		return nil, errTrailingBackslash
	}

	if split.quote != 0 {
		return nil, errUnterminatedQuote
	}

	split.endWord()

	return split.args, nil
}

func (split *splitter) step(char rune) {
	switch {
	case split.escaped:
		split.escape(char)
	case split.quote == singleQuote:
		split.singleQuoted(char)
	case split.quote == doubleQuote:
		split.doubleQuoted(char)
	default:
		split.unquoted(char)
	}
}

func (split *splitter) escape(char rune) {
	split.escaped = false

	if char == newline {
		return
	}

	if split.quote == doubleQuote && !strings.ContainsRune(doubleQuoteEscapes, char) {
		split.write(backslash)
	}

	split.write(char)
}

func (split *splitter) singleQuoted(char rune) {
	if char == singleQuote {
		split.quote = 0

		return
	}

	split.write(char)
}

func (split *splitter) doubleQuoted(char rune) {
	switch char {
	case doubleQuote:
		split.quote = 0
	case backslash:
		split.escaped = true
	default:
		split.write(char)
	}
}

func (split *splitter) unquoted(char rune) {
	switch {
	case char == backslash:
		split.escaped = true
	case char == singleQuote, char == doubleQuote:
		split.quote = char
		split.inWord = true
	case strings.ContainsRune(argSeparators, char):
		split.endWord()
	default:
		split.write(char)
	}
}

func (split *splitter) write(char rune) {
	split.word.WriteRune(char)
	split.inWord = true
}

func (split *splitter) endWord() {
	if !split.inWord {
		return
	}

	split.args = append(split.args, split.word.String())
	split.word.Reset()
	split.inWord = false
}
