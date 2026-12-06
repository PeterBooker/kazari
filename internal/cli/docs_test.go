package cli_test

import (
	"bufio"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/alecthomas/kong"

	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/cli"
)

const cliDoc = "../../docs/cli.md"

// TestDocumentedCommands checks docs/cli.md against the kong model: every
// command is named in a section of the page, by its heading, as `kazari <path>`
// or in a code span that starts with its path, and each of its flags appears in
// one of those sections; a global flag appears anywhere on the page.
func TestDocumentedCommands(t *testing.T) {
	k, err := kong.New(&cli.CLI{Features: app.Commands(), Admin: cli.AdminCmd{Features: app.AdminCommands()}}, kong.Name("kazari"))
	if err != nil {
		t.Fatal(err)
	}
	sections, err := docSections(cliDoc)
	if err != nil {
		t.Fatal(err)
	}
	var page strings.Builder
	for _, s := range sections {
		page.WriteString(s.text)
	}
	for _, f := range k.Model.Flags {
		if !f.Hidden && f.Name != "help" && !hasFlag(page.String(), f) {
			t.Errorf("%s: global flag --%s is not on the page", cliDoc, f.Name)
		}
	}
	for _, cmd := range k.Model.Leaves(true) {
		if cmd.Type != kong.CommandNode {
			continue
		}
		path := cmd.Path()
		var text strings.Builder
		for _, s := range sections {
			if s.names(path) {
				text.WriteString(s.text)
			}
		}
		if text.Len() == 0 {
			t.Errorf("%s: no section names kazari %s", cliDoc, path)
			continue
		}
		for n := cmd; n != nil && n.Type != kong.ApplicationNode; n = n.Parent {
			for _, f := range n.Flags {
				if !f.Hidden && !hasFlag(text.String(), f) {
					t.Errorf("%s: kazari %s: --%s is not in a section that names the command", cliDoc, path, f.Name)
				}
			}
		}
	}
}

func hasFlag(text string, f *kong.Flag) bool {
	names := []string{f.Name}
	if f.Tag.Negatable != "" {
		names = append(names, "no-"+f.Name)
	}
	for _, name := range names {
		if regexp.MustCompile(`--` + regexp.QuoteMeta(name) + `\b(?:[^-]|$)`).MatchString(text) {
			return true
		}
	}
	return false
}

// docSection is a heading and the text up to the next heading.
type docSection struct {
	heading string
	text    string
}

// names reports whether the section is about the command at path: its heading
// lists the path, or its text names it as `kazari <path>` or in a code span
// that starts with it.
func (s docSection) names(path string) bool {
	for name := range strings.SplitSeq(s.heading, ", ") {
		if strings.Trim(name, "`") == path {
			return true
		}
	}
	return regexp.MustCompile("(?:kazari |`)" + regexp.QuoteMeta(path) + "(?:[ `]|$)").MatchString(s.text)
}

func docSections(path string) ([]docSection, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var sections []docSection
	cur := docSection{}
	var text strings.Builder
	fenced := false
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := s.Text()
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(line, "#") {
			cur.text = text.String()
			sections = append(sections, cur)
			cur = docSection{heading: strings.TrimSpace(strings.TrimLeft(line, "#"))}
			text.Reset()
			continue
		}
		text.WriteString(line + "\n")
	}
	cur.text = text.String()
	return append(sections, cur), s.Err()
}
