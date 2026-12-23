package cli

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/enzopita/nori/internal/api"
)

// logPrinter shows the lines of a log to a person. An app can write anything, and
// nothing of it can control the terminal.
type logPrinter struct {
	out  io.Writer
	last *api.LogLine // the one that goes on in the next line, or nil
	rest []byte       // of a character whose end is not here yet
}

// print shows a line, or the next part of one.
func (p *logPrinter) print(line api.LogLine) error {
	var text strings.Builder
	if p.last != nil && (p.last.Stream != line.Stream || p.last.Container != line.Container) {
		text.WriteString(p.close())
	}
	written := line.Base64
	if written == nil {
		written = []byte(line.Text)
	}
	written = append(p.rest, written...)
	p.rest, p.last = nil, nil
	if line.Continues {
		whole := len(written) - lengthOfHalfCharacter(written)
		written, p.rest, p.last = written[:whole], bytes.Clone(written[whole:]), &line
	} else {
		written = bytes.TrimSuffix(written, []byte("\r")) // as Windows ends a line
	}
	text.WriteString(harmless(written))
	if !line.Continues {
		text.WriteByte('\n')
	}
	_, err := io.WriteString(p.out, text.String())
	return err
}

// end shows what is left of a line that did not end.
func (p *logPrinter) end() error {
	_, err := io.WriteString(p.out, p.close())
	return err
}

// close returns what ends the last line.
func (p *logPrinter) close() string {
	if p.last == nil {
		return ""
	}
	text := harmless(p.rest) + "\n"
	p.rest, p.last = nil, nil
	return text
}

// lengthOfHalfCharacter returns how many bytes at the end of a text are the beginning
// of a character.
func lengthOfHalfCharacter(text []byte) int {
	for length := 1; length < utf8.UTFMax && length <= len(text); length++ {
		if end := text[len(text)-length:]; utf8.RuneStart(end[0]) {
			if utf8.FullRune(end) {
				return 0
			}
			return length
		}
	}
	return 0
}

// colors change only how the text after them looks, so leaving them out loses
// nothing.
var colors = regexp.MustCompile("\x1b\\[[0-9;:]*m")

// harmless replaces everything that can do more in a terminal than show a character.
func harmless(text []byte) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || joinsCharacters(r) || unicode.IsGraphic(r) {
			return r
		}
		return unicode.ReplacementChar
	}, string(colors.ReplaceAll(text, nil)))
}

// joinsCharacters reports whether a character only says how the ones beside it look
// together, as in some languages and in emojis.
func joinsCharacters(r rune) bool { return r == '\u200c' || r == '\u200d' }
