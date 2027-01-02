package zonefile

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"

	"github.com/wegweiserzone/wegweiser/internal/zone"
)

// What this package looks for itself, at the start of a line as the lexer wants
// it. The first group of generateLine ends where a TTL would stand, and the
// second is there when one does, before or after the class. The group of
// bareLine is the last word of a line that has an owner, a TTL and a class at
// most in front of it.
var (
	ttlLine      = regexp.MustCompile(`(?i)^\$TTL[ \t]+([0-9a-z]+)`)
	generateWord = regexp.MustCompile(`(?i)^\$GENERATE[ \t]`)
	generateLine = regexp.MustCompile(
		`(?i)^(\$GENERATE[ \t]+\S+[ \t]+(?:\\.|[^ \t\\])+[ \t]+)((?:[ \t(]*(?:IN|CH|HS|CLASS\d+)[ \t(]+|[ \t(]*)\d)?`)
	bareLine = regexp.MustCompile(
		`(?i)^(?:(?:\\.|[^\s\\;()"$])(?:\\.|[^\s\\;()"])*)?(?:[ \t]+(?:IN|CH|HS|CLASS\d+|\d[0-9a-z]*))*[ \t]+([a-z][a-z0-9-]*)[ \t]*(?:;.*)?[\r\n]*$`)
	ipseckeyWord = regexp.MustCompile(`(?i)\bIPSECKEY\b`)
)

// longestGenerate is how many octets a $GENERATE may be written with. The library
// puts one together piece by piece, in time that grows with the square of them.
const longestGenerate = 4096

// source hands a file on to the library, with what the library gets wrong put
// right on the way:
//
//   - It expands a $GENERATE that names no TTL with 3600, whatever the file says
//     (RFC 2308 §4), so the one in force is written into the line.
//   - It makes a record of zeros from a line that ends after the type, which is
//     what a file cut off in the middle looks like. Such a line is an error.
//   - It reads on past the line of an IPSECKEY, so a blank one is put behind it.
//
// It reads no further than the line it is asked for, which is what makes the
// record returned last the one in front of the line.
type source struct {
	r    *bufio.Reader
	line []byte // what is left of the line being handed on
	err  error  // why it ended before the file did

	number  int  // of the line in the file
	added   int  // blank lines handed on in front of it
	padded  bool // one is handed on behind it
	padding bool // one is due once the record is over

	ttl       string // in force, and empty while nothing has said
	directive bool   // it is $TTL's, which a record does not change

	generating bool // the line belongs to a $GENERATE
	length     int  // of that so far

	// Inside of these a line goes on rather than begins.
	quoted bool
	depth  int
}

func newSource(r io.Reader, ttl uint32) *source {
	s := &source{r: bufio.NewReader(r)}
	if ttl != 0 {
		s.last(ttl)
	}
	return s
}

// last takes the TTL of a record, for a file that sets no $TTL.
func (s *source) last(ttl uint32) {
	if !s.directive {
		s.ttl = strconv.FormatUint(uint64(ttl), 10)
	}
}

// ReadByte is what the library's lexer reads through.
func (s *source) ReadByte() (byte, error) {
	if len(s.line) == 0 {
		if err := s.next(); err != nil {
			return 0, err
		}
	}
	b := s.line[0]
	s.line = s.line[1:]
	return b, nil
}

func (s *source) Read(p []byte) (int, error) {
	if len(s.line) == 0 {
		if err := s.next(); err != nil {
			return 0, err
		}
	}
	n := copy(p, s.line)
	s.line = s.line[n:]
	return n, nil
}

func (s *source) next() error {
	if s.err != nil {
		return s.err
	}
	if s.padded {
		s.added, s.padded = s.added+1, false
	}
	line, err := s.r.ReadBytes('\n')
	if len(line) == 0 {
		if !errors.Is(err, io.EOF) {
			s.err = fmt.Errorf("%w: reading the file: %w", zone.ErrInvalid, err)
		}
		return err
	}
	s.number++
	if !s.quoted && s.depth == 0 {
		if line, err = s.begin(line); err != nil {
			s.err = err
			return err
		}
	}
	if s.generating {
		if s.length += len(line); s.length > longestGenerate {
			s.err = fmt.Errorf("%w: %d: a $GENERATE may be %d octets long at most",
				zone.ErrInvalid, s.number, longestGenerate)
			return s.err
		}
	}
	s.follow(line)
	s.padding = s.padding || ipseckeyWord.Match(line)
	if s.padding && !s.quoted && s.depth == 0 && line[len(line)-1] == '\n' {
		line = append(line, '\n')
		s.padding, s.padded = false, true
	}
	s.line = line
	return nil
}

// begin looks at a line that begins a record or a directive.
func (s *source) begin(line []byte) ([]byte, error) {
	s.generating, s.length = generateWord.Match(line), 0
	if m := ttlLine.FindSubmatch(line); m != nil {
		s.ttl, s.directive = string(m[1]), true
	} else if m := generateLine.FindSubmatchIndex(line); len(m) > 4 && m[4] < 0 && s.ttl != "" {
		line = slices.Insert(line, m[3], []byte(s.ttl+" ")...)
	} else if m := bareLine.FindSubmatch(line); m != nil {
		if typ, err := zone.ParseRRType(string(m[1])); err == nil {
			return nil, fmt.Errorf("%w: %d: the %s record has no data", zone.ErrInvalid, s.number, typ)
		}
	}
	return line, nil
}

// follow keeps track of what is open at the end of a line.
func (s *source) follow(line []byte) {
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\':
			i++
		case c == '"':
			s.quoted = !s.quoted
		case s.quoted:
		case c == ';':
			return
		case c == '(':
			s.depth++
		case c == ')':
			s.depth--
		}
	}
}
