// SPDX-FileCopyrightText: 2026 Zextras <https://www.zextras.com>
//
// SPDX-License-Identifier: AGPL-3.0-only

package logging

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const SupportedConversions = "%d, %p, %c, %s, %m, %h, %H, %N, %i, %n, %%"

const defaultDatePattern = "yyyy-MM-dd HH:mm:ss,SSS"

type segKind int

const (
	segLiteral segKind = iota
	segDate
	segLevel
	segCaller
	segMessage
	segShortHost
	segHost
	segProcess
	segPID
)

type segment struct {
	kind  segKind
	text  string
	date  []dateToken
	width int
	left  bool
}

// Pattern is a parsed JBoss/Quarkus log pattern.
type Pattern struct {
	segs []segment
}

// ParsePattern parses the supported subset of the JBoss pattern syntax.
func ParsePattern(p string) (*Pattern, error) {
	var segs []segment
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			segs = append(segs, segment{kind: segLiteral, text: lit.String()})
			lit.Reset()
		}
	}
	i := 0
	for i < len(p) {
		c := p[i]
		if c != '%' {
			lit.WriteByte(c)
			i++
			continue
		}
		i++
		left := false
		if i < len(p) && p[i] == '-' {
			left = true
			i++
		}
		width := 0
		for i < len(p) && p[i] >= '0' && p[i] <= '9' {
			width = width*10 + int(p[i]-'0')
			i++
		}
		if i >= len(p) {
			return nil, fmt.Errorf("pattern %q ends with an incomplete conversion; supported: %s", p, SupportedConversions)
		}
		conv := p[i]
		i++
		if conv != 'd' && i < len(p) && p[i] == '{' {
			return nil, fmt.Errorf("conversion %%%c does not take a {...} argument in pattern %q; supported: %s", conv, p, SupportedConversions)
		}
		seg := segment{width: width, left: left}
		switch conv {
		case '%':
			lit.WriteByte('%')
			continue
		case 'n':
			lit.WriteByte('\n')
			continue
		case 'd':
			dp := defaultDatePattern
			if i < len(p) && p[i] == '{' {
				end := strings.IndexByte(p[i:], '}')
				if end < 0 {
					return nil, fmt.Errorf("pattern %q has an unterminated %%d{...}", p)
				}
				dp = p[i+1 : i+end]
				i += end + 1
			}
			toks, err := parseDatePattern(dp)
			if err != nil {
				return nil, fmt.Errorf("pattern %q: %w", p, err)
			}
			seg.kind, seg.date = segDate, toks
		case 'p':
			seg.kind = segLevel
		case 'c':
			seg.kind = segCaller
		case 's', 'm':
			seg.kind = segMessage
		case 'h':
			seg.kind = segShortHost
		case 'H':
			seg.kind = segHost
		case 'N':
			seg.kind = segProcess
		case 'i':
			seg.kind = segPID
		default:
			return nil, fmt.Errorf("unsupported conversion %%%c in pattern %q; supported: %s", conv, p, SupportedConversions)
		}
		flush()
		segs = append(segs, seg)
	}
	flush()
	return &Pattern{segs: segs}, nil
}

type dateTokKind int

const (
	dtLiteral dateTokKind = iota
	dtYear4
	dtYear2
	dtMonth
	dtDay
	dtHour
	dtMinute
	dtSecond
	dtMilli
)

type dateToken struct {
	kind dateTokKind
	text string
	n    int
}

func parseDatePattern(dp string) ([]dateToken, error) {
	var toks []dateToken
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			toks = append(toks, dateToken{kind: dtLiteral, text: lit.String()})
			lit.Reset()
		}
	}
	i := 0
	for i < len(dp) {
		c := dp[i]
		if c == '\'' {
			if i+1 < len(dp) && dp[i+1] == '\'' {
				lit.WriteByte('\'')
				i += 2
				continue
			}
			j := i + 1
			closed := false
			for j < len(dp) {
				if dp[j] == '\'' {
					if j+1 < len(dp) && dp[j+1] == '\'' {
						lit.WriteByte('\'')
						j += 2
						continue
					}
					closed = true
					j++
					break
				}
				lit.WriteByte(dp[j])
				j++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated quote in date pattern %q", dp)
			}
			i = j
			continue
		}
		var kind dateTokKind
		switch c {
		case 'y':
			kind = dtYear4
		case 'M':
			kind = dtMonth
		case 'd':
			kind = dtDay
		case 'H':
			kind = dtHour
		case 'm':
			kind = dtMinute
		case 's':
			kind = dtSecond
		case 'S':
			kind = dtMilli
		default:
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				return nil, fmt.Errorf("unsupported letter %q in date pattern %q; supported: y, M, d, H, m, s, S", c, dp)
			}
			lit.WriteByte(c)
			i++
			continue
		}
		j := i
		for j < len(dp) && dp[j] == c {
			j++
		}
		n := j - i
		if c == 'M' && n >= 3 {
			return nil, fmt.Errorf("unsupported letter %q repeated %d times (month names) in date pattern %q; supported: y, M, d, H, m, s, S", c, n, dp)
		}
		if kind == dtYear4 && n == 2 {
			kind = dtYear2
		}
		flush()
		toks = append(toks, dateToken{kind: kind, n: n})
		i = j
	}
	flush()
	return toks, nil
}

func formatDate(toks []dateToken, t time.Time) string {
	var sb strings.Builder
	num := func(v, n int) {
		s := fmt.Sprintf("%d", v)
		for len(s) < n {
			s = "0" + s
		}
		sb.WriteString(s)
	}
	for _, tk := range toks {
		switch tk.kind {
		case dtLiteral:
			sb.WriteString(tk.text)
		case dtYear4:
			num(t.Year(), tk.n)
		case dtYear2:
			num(t.Year()%100, 2)
		case dtMonth:
			num(int(t.Month()), tk.n)
		case dtDay:
			num(t.Day(), tk.n)
		case dtHour:
			num(t.Hour(), tk.n)
		case dtMinute:
			num(t.Minute(), tk.n)
		case dtSecond:
			num(t.Second(), tk.n)
		case dtMilli:
			ms := fmt.Sprintf("%03d", t.Nanosecond()/1e6)
			for len(ms) < tk.n {
				ms += "0"
			}
			sb.WriteString(ms[:tk.n])
		}
	}
	return sb.String()
}

var (
	hostOnce sync.Once
	hostFull string
)

func hostName() string {
	hostOnce.Do(func() {
		h, err := os.Hostname()
		if err != nil {
			h = "unknown"
		}
		hostFull = h
	})
	return hostFull
}

func shortHostName() string {
	h := hostName()
	if i := strings.IndexByte(h, '.'); i > 0 {
		return h[:i]
	}
	return h
}

var lineEscaper = strings.NewReplacer("\r", `\r`, "\n", `\n`)

func escapeLine(s string) string { return lineEscaper.Replace(s) }

func pad(s string, width int, left bool) string {
	n := width - len([]rune(s))
	if n <= 0 {
		return s
	}
	if left {
		return s + strings.Repeat(" ", n)
	}
	return strings.Repeat(" ", n) + s
}

// Format renders one record; attrs is the already-rendered " key=value" suffix.
func (p *Pattern) Format(r slog.Record, attrs string) string {
	var sb strings.Builder
	for _, s := range p.segs {
		var v string
		switch s.kind {
		case segLiteral:
			sb.WriteString(s.text)
			continue
		case segDate:
			if !r.Time.IsZero() {
				v = formatDate(s.date, r.Time)
			}
		case segLevel:
			v = LevelName(r.Level)
		case segCaller:
			v = callerPackage(r.PC)
		case segMessage:
			v = escapeLine(r.Message) + attrs
		case segShortHost:
			v = shortHostName()
		case segHost:
			v = hostName()
		case segProcess:
			v = filepath.Base(os.Args[0])
		case segPID:
			v = fmt.Sprintf("%d", os.Getpid())
		}
		sb.WriteString(pad(v, s.width, s.left))
	}
	return sb.String()
}
