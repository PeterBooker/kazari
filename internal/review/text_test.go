package review_test

import (
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/review"
)

func TestText(t *testing.T) {
	for _, tt := range []struct {
		name string
		html string
		want string
	}{
		{"nothing", "", ""},
		{"text alone", "  just \n words ", "just words"},
		{"blocks end a word", "<h1>Plans</h1><p>Team</p>", "Plans Team"},
		{"inline elements do not", "<p>bill<b>ed</b> <a href=x>year<i>ly</i></a>.</p>", "billed yearly."},
		{"a line break ends a word", "one<br>two<br/>three", "one two three"},
		{"entities", "<p>Fish &amp; chips&nbsp;&mdash; &#163;5</p>", "Fish & chips — £5"},
		{"scripts and styles", "<style>p{}</style><p>seen</p><script>var hidden = '<p>no</p>'</script>", "seen"},
		{"a template", "<template><p>not yet</p></template><p>seen</p>", "seen"},
		{"the title", "<head><title>Tab</title></head><body>seen</body>", "seen"},
		{"noscript", "<noscript><p>Turn scripts on</p></noscript><p>seen</p>", "seen"},
		{"a comment", "<p>seen<!-- not this --></p>", "seen"},
		{"a script that never ends", "<p>seen</p><script>var a = 1", "seen"},
		{"an end tag without its start", "</script><p>seen</p></template>too", "seen too"},
		{"svg text", `<svg><text x="0">Revenue</text><text>2026</text></svg>`, "Revenue 2026"},
		{"table cells", "<table><tr><td>a</td><td>b</td></tr></table>", "a b"},
		{"upper case tags", "<P>one</P><SCRIPT>no</SCRIPT><P>two</P>", "one two"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := review.Text([]byte(tt.html)); got != tt.want {
				t.Errorf("Text(%q) = %q, want %q", tt.html, got, tt.want)
			}
		})
	}
}

func TestLocate(t *testing.T) {
	const text = "Plans Team Team plan, billed yearly per seat. Solo plan, billed monthly."
	for _, tt := range []struct {
		name   string
		exact  string
		want   review.Quote
		wantOK bool
	}{
		{"words", "billed yearly", review.Quote{Exact: "billed yearly", Prefix: "Plans Team Team plan,", Suffix: "per seat. Solo plan, billed mont"}, true},
		{"the first of several", "billed", review.Quote{Exact: "billed", Prefix: "Plans Team Team plan,", Suffix: "yearly per seat. Solo plan, bill"}, true},
		{"at the start", "Plans", review.Quote{Exact: "Plans", Suffix: "Team Team plan, billed yearly pe"}, true},
		{"at the end", "monthly.", review.Quote{Exact: "monthly.", Prefix: "arly per seat. Solo plan, billed"}, true},
		{"white space is not compared", "Team\n\nTeam  plan,billed", review.Quote{Exact: "Team Team plan, billed", Prefix: "Plans", Suffix: "yearly per seat. Solo plan, bill"}, true},
		{"words run together in the quote", "PlansTeam", review.Quote{Exact: "Plans Team", Suffix: "Team plan, billed yearly per sea"}, true},
		{"another case", "BILLED YEARLY", review.Quote{}, false},
		{"not there", "billed weekly", review.Quote{}, false},
		{"nothing", " \n", review.Quote{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := review.Locate(text, tt.exact)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("Locate(text, %q) = %+v, %v; want %+v, %v", tt.exact, got, ok, tt.want, tt.wantOK)
			}
		})
	}
	if got, ok := review.Locate("", "x"); ok {
		t.Errorf(`Locate("", "x") = %+v, true; want false`, got)
	}
	if got, ok := review.Locate("naïve café", "ve ca"); !ok || got.Exact != "ve ca" || got.Prefix != "naï" || got.Suffix != "fé" {
		t.Errorf("Locate in text with accents = %+v, %v", got, ok)
	}
}

func TestCleanGuestName(t *testing.T) {
	for _, tt := range []struct {
		name, in, want string
		ok             bool
	}{
		{"a name", "Ana", "Ana", true},
		{"spaces", "  Ana \t María  ", "Ana María", true},
		{"the longest", strings.Repeat("é", review.MaxGuestName), strings.Repeat("é", review.MaxGuestName), true},
		{"too long", strings.Repeat("a", review.MaxGuestName+1), "", false},
		{"empty", "   ", "", false},
		{"a control character", "A\x00na", "", false},
		{"a direction override", "Ana\u202e", "", false},
		{"not UTF-8", "An\xffa", "", false},
	} {
		got, err := review.CleanGuestName(tt.in)
		if got != tt.want || (err == nil) != tt.ok {
			t.Errorf("CleanGuestName(%q) = %q, %v; want %q, ok %v", tt.in, got, err, tt.want, tt.ok)
		}
	}
}

func TestLocateWork(t *testing.T) {
	for _, n := range []int{1 << 10, 1 << 14} {
		text := strings.Repeat("a ", n)
		steps, places := review.SpanSteps(text, "a")
		if places != n || steps > 2*len(text) {
			t.Errorf("spans(%d bytes of %q, %q): %d places in %d steps; want %d places in at most %d steps", len(text), "a ", "a", places, steps, n, 2*len(text))
		}
	}
}
