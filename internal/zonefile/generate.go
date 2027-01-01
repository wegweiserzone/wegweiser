package zonefile

import (
	"bufio"
	"io"
	"regexp"
	"slices"
	"strconv"
)

// The two directives this package looks at itself, at the start of a line as
// the lexer wants them. The first group of generateLine ends where a TTL would
// stand, and the second is there when one does, before or after the class.
var (
	ttlLine      = regexp.MustCompile(`(?i)^\$TTL[ \t]+([0-9a-z]+)`)
	generateLine = regexp.MustCompile(
		`(?i)^(\$GENERATE[ \t]+\S+[ \t]+(?:\\.|[^ \t\\])+[ \t]+)((?:[ \t(]*(?:IN|CH|HS|CLASS\d+)[ \t(]+|[ \t(]*)\d)?`)
)

// generateTTL hands a file on with the TTL in force written into every
// $GENERATE that names none. The library expands such a line with 3600,
// whatever the file says (RFC 2308 §4).
//
// It reads no further than the line it is asked for, which is what makes the
// record returned last the one in front of the line.
type generateTTL struct {
	r    *bufio.Reader
	line []byte // what is left of the line being handed on

	ttl       string // in force, and empty while nothing has said
	directive bool   // it is $TTL's, which a record does not change

	// Inside of these a line goes on rather than begins.
	quoted bool
	depth  int
}

func newGenerateTTL(r io.Reader, ttl uint32) *generateTTL {
	g := &generateTTL{r: bufio.NewReader(r)}
	if ttl != 0 {
		g.last(ttl)
	}
	return g
}

// last takes the TTL of a record, for a file that sets no $TTL.
func (g *generateTTL) last(ttl uint32) {
	if !g.directive {
		g.ttl = strconv.FormatUint(uint64(ttl), 10)
	}
}

// ReadByte is what the library's lexer reads through.
func (g *generateTTL) ReadByte() (byte, error) {
	if len(g.line) == 0 {
		if err := g.next(); err != nil {
			return 0, err
		}
	}
	b := g.line[0]
	g.line = g.line[1:]
	return b, nil
}

func (g *generateTTL) Read(p []byte) (int, error) {
	if len(g.line) == 0 {
		if err := g.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, g.line)
	g.line = g.line[n:]
	return n, nil
}

func (g *generateTTL) next() error {
	line, err := g.r.ReadBytes('\n')
	if len(line) == 0 {
		return err
	}
	if !g.quoted && g.depth == 0 && line[0] == '$' {
		if m := ttlLine.FindSubmatch(line); m != nil {
			g.ttl, g.directive = string(m[1]), true
		} else if m := generateLine.FindSubmatchIndex(line); len(m) > 4 && m[4] < 0 && g.ttl != "" {
			line = slices.Insert(line, m[3], []byte(g.ttl+" ")...)
		}
	}
	g.follow(line)
	g.line = line
	return nil
}

// follow keeps track of what is open at the end of a line.
func (g *generateTTL) follow(line []byte) {
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\':
			i++
		case c == '"':
			g.quoted = !g.quoted
		case g.quoted:
		case c == ';':
			return
		case c == '(':
			g.depth++
		case c == ')':
			g.depth--
		}
	}
}
