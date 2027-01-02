package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/wegweiserzone/wegweiser/internal/cli/output"
)

// table renders aligned columns.
type table struct {
	w       io.Writer
	columns int
	rows    [][]string
}

// newTable starts a table with the given column titles.
func newTable(w io.Writer, titles ...string) *table {
	t := newRows(w, len(titles))
	t.row(titles...)
	return t
}

// newRows starts a table with no titles, for a block of name-and-value pairs
// where a header would name nothing.
func newRows(w io.Writer, columns int) *table {
	return &table{w: w, columns: columns}
}

// oneLine keeps what somebody else wrote in the cell it belongs to.
var oneLine = strings.NewReplacer("\n", " ", "\t", " ")

// row adds one line. A cell count other than the header's is a bug in the
// caller, and one that would silently produce a table with a column missing.
func (t *table) row(cells ...string) {
	if len(cells) != t.columns {
		// A programming error, and one whose other outcome is a table with a
		// column quietly missing. Any test that runs the command finds it.
		panic(fmt.Sprintf("table: %d cells for %d columns", len(cells), t.columns))
	}
	row := make([]string, len(cells))
	for i, cell := range cells {
		row[i] = oneLine.Replace(cell)
	}
	t.rows = append(t.rows, row)
}

// flush writes the table out, now that every column's width is known.
//
// Not by text/tabwriter, which counts the octets of a colour as width and so
// pushes what follows a coloured cell out of line.
func (t *table) flush() error {
	widths := make([]int, t.columns)
	for _, row := range t.rows {
		for i, cell := range row {
			widths[i] = max(widths[i], output.Width(cell))
		}
	}
	var b strings.Builder
	for _, row := range t.rows {
		for i, cell := range row {
			b.WriteString(cell)
			if i < t.columns-1 {
				// Two spaces between columns, which is enough to read as a gap
				// and narrow enough that a long zone name does not push the
				// rest off the terminal.
				b.WriteString(strings.Repeat(" ", widths[i]-output.Width(cell)+2))
			}
		}
		b.WriteByte('\n')
	}
	if _, err := io.WriteString(t.w, b.String()); err != nil {
		return fmt.Errorf("write the table: %w", err)
	}
	return nil
}
