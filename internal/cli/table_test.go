package cli

import (
	"strings"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/cli/output"
)

// What follows a coloured cell stands under its title, and what somebody else
// wrote stays in its cell. Not parallel: t.Setenv.
func TestATableKeepsItsColumns(t *testing.T) {
	t.Setenv("CLICOLOR_FORCE", "1")
	var out syncBuffer
	p := output.New(&out, &out, output.FormatText)

	tab := newTable(&out, "NAME", "STATUS", "GROUPS")
	tab.row("Authentik", p.Paint(output.ColorYellow, "disabled"), "a")
	tab.row("Öl", "enabled", "b\nc\td")
	if err := tab.flush(); err != nil {
		t.Fatal(err)
	}
	want := "NAME       STATUS    GROUPS\n" +
		"Authentik  \x1b[33mdisabled\x1b[0m  a\n" +
		"Öl         enabled   b c d\n"
	if got := out.String(); got != want {
		t.Errorf("the table is\n%s\nwant\n%s", strings.ReplaceAll(got, "\x1b", "^"), strings.ReplaceAll(want, "\x1b", "^"))
	}
}
