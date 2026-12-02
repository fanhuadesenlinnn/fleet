package console

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

// Completer returns candidate completions for the current line buffer.
type Completer func(line string) []string

// LineEditor provides a lightweight zero-dependency terminal line editor with
// history navigation, basic cursor editing, and Tab completion.
type LineEditor struct {
	history   []string
	completer Completer
	scanner   *bufio.Scanner
}

func NewLineEditor(completer Completer) *LineEditor {
	return &LineEditor{completer: completer}
}

func (e *LineEditor) AddHistory(line string) {
	line = strings.TrimSpace(line)
	if line == "" {
		return
	}
	if len(e.history) > 0 && e.history[len(e.history)-1] == line {
		return
	}
	e.history = append(e.history, line)
}

// ReadLine displays prompt and reads one line of input.
func (e *LineEditor) ReadLine(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		fmt.Fprint(os.Stdout, prompt)
		if e.scanner == nil {
			e.scanner = bufio.NewScanner(os.Stdin)
		}
		if !e.scanner.Scan() {
			if err := e.scanner.Err(); err != nil {
				return "", err
			}
			return "", io.EOF
		}
		return e.scanner.Text(), nil
	}

	oldState, err := term.MakeRaw(fd)
	if err != nil {
		return "", err
	}
	defer func() { _ = term.Restore(fd, oldState) }()

	var buf []rune
	cursor := 0
	histIdx := len(e.history)
	savedDraft := ""

	redraw := func() {
		fmt.Fprintf(os.Stdout, "\r\033[2K%s%s", prompt, string(buf))
		if back := len(buf) - cursor; back > 0 {
			fmt.Fprintf(os.Stdout, "\033[%dD", back)
		}
	}

	redraw()
	b := make([]byte, 1)

	for {
		n, err := os.Stdin.Read(b)
		if err != nil || n == 0 {
			return "", io.EOF
		}
		ch := b[0]

		switch ch {
		case '\r', '\n':
			fmt.Fprint(os.Stdout, "\r\n")
			return string(buf), nil

		case 3: // Ctrl+C
			fmt.Fprint(os.Stdout, "^C\r\n")
			return "", nil

		case 4: // Ctrl+D
			if len(buf) == 0 {
				fmt.Fprint(os.Stdout, "\r\n")
				return "", io.EOF
			}

		case 1: // Ctrl+A
			cursor = 0
			redraw()

		case 5: // Ctrl+E
			cursor = len(buf)
			redraw()

		case 11: // Ctrl+K
			buf = buf[:cursor]
			redraw()

		case 21: // Ctrl+U
			buf = buf[cursor:]
			cursor = 0
			redraw()

		case 12: // Ctrl+L
			fmt.Fprint(os.Stdout, "\033[2J\033[H")
			redraw()

		case 127, 8: // Backspace
			if cursor > 0 {
				buf = append(buf[:cursor-1], buf[cursor:]...)
				cursor--
				redraw()
			}

		case '\t': // Tab completion
			if e.completer != nil {
				line := string(buf[:cursor])
				cands := e.completer(line)
				if len(cands) == 1 {
					prefix := lastToken(line)
					rest := strings.TrimPrefix(cands[0], prefix)
					if rest != "" {
						ins := []rune(rest + " ")
						buf = append(buf[:cursor], append(ins, buf[cursor:]...)...)
						cursor += len(ins)
					}
					redraw()
				} else if len(cands) > 1 {
					common := commonPrefix(cands)
					prefix := lastToken(line)
					if len(common) > len(prefix) {
						ins := []rune(strings.TrimPrefix(common, prefix))
						buf = append(buf[:cursor], append(ins, buf[cursor:]...)...)
						cursor += len(ins)
						redraw()
					} else {
						fmt.Fprintf(os.Stdout, "\r\n  %s\r\n", strings.Join(cands, "   "))
						redraw()
					}
				}
			}

		case 27: // Escape sequence (arrows)
			seq := make([]byte, 2)
			if _, err := os.Stdin.Read(seq); err != nil {
				continue
			}
			if seq[0] == '[' {
				switch seq[1] {
				case 'A': // Up
					if histIdx > 0 {
						if histIdx == len(e.history) {
							savedDraft = string(buf)
						}
						histIdx--
						buf = []rune(e.history[histIdx])
						cursor = len(buf)
						redraw()
					}
				case 'B': // Down
					if histIdx < len(e.history) {
						histIdx++
						if histIdx == len(e.history) {
							buf = []rune(savedDraft)
						} else {
							buf = []rune(e.history[histIdx])
						}
						cursor = len(buf)
						redraw()
					}
				case 'C': // Right
					if cursor < len(buf) {
						cursor++
						redraw()
					}
				case 'D': // Left
					if cursor > 0 {
						cursor--
						redraw()
					}
				}
			}

		default:
			if ch >= 32 {
				raw := []byte{ch}
				for !utf8.FullRune(raw) && len(raw) < utf8.UTFMax {
					nb := make([]byte, 1)
					if _, err := os.Stdin.Read(nb); err != nil {
						break
					}
					raw = append(raw, nb[0])
				}
				r, _ := utf8.DecodeRune(raw)
				if r != utf8.RuneError {
					buf = append(buf[:cursor], append([]rune{r}, buf[cursor:]...)...)
					cursor++
					redraw()
				}
			}
		}
	}
}

func lastToken(s string) string {
	idx := strings.LastIndexAny(s, " \t")
	if idx < 0 {
		return s
	}
	return s[idx+1:]
}

func commonPrefix(items []string) string {
	if len(items) == 0 {
		return ""
	}
	pref := items[0]
	for _, s := range items[1:] {
		for !strings.HasPrefix(s, pref) && len(pref) > 0 {
			pref = pref[:len(pref)-1]
		}
	}
	return pref
}
