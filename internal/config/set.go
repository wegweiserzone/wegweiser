package config

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Setting is one value for the file, named the way `weg config show` names it:
// "dns.listen".
type Setting struct{ Path, Value string }

// blank stands in for an empty line while the document is taken apart: the
// parser keeps comments and drops those.
const blank = "#(blank)"

var (
	emptyLine = regexp.MustCompile(`(?m)^[ \t]*\r?$\n`)
	blankLine = regexp.MustCompile(`(?m)^ *` + regexp.QuoteMeta(blank) + `$`)
)

// Set returns the document raw with the settings in it changed or added, and
// everything else as it was, comments and empty lines included.
func Set(raw []byte, settings []Setting) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(emptyLine.ReplaceAll(raw, []byte(blank+"\n")), &doc); err != nil {
		return nil, fmt.Errorf("read the configuration to change it: %w", err)
	}
	// The parser keeps comments beside what they stand next to, and drops them
	// where there is nothing.
	var above []byte
	if doc.Kind == 0 || doc.Content[0].ShortTag() == "!!null" && doc.Content[0].Value == "" {
		above = raw
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			above = append(bytes.Clone(raw), '\n')
		}
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	for _, s := range settings {
		n := doc.Content[0]
		for key := range strings.SplitSeq(s.Path, ".") {
			// A section with nothing in it is no mapping yet.
			if n.Kind != yaml.MappingNode {
				n.Kind, n.Tag, n.Value, n.Style = yaml.MappingNode, "", "", 0
			}
			n = entry(n, key)
		}
		n.Kind, n.Tag, n.Value, n.Style = yaml.ScalarNode, "!!str", s.Value, yaml.DoubleQuotedStyle
	}

	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("write the configuration: %w", err)
	}
	return append(bytes.Clone(above), blankLine.ReplaceAll(out.Bytes(), nil)...), enc.Close()
}

// entry is the value of a key in a mapping, added at its end when it has none.
func entry(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	v := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null"}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v)
	return v
}
