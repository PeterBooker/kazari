package review_test

import (
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/review"
)

func quote(exact, prefix, suffix string) review.Anchor {
	return review.Anchor{Kind: review.AnchorText, Quote: &review.Quote{Exact: exact, Prefix: prefix, Suffix: suffix}}
}

// Pairs of versions: an anchor written on the first, and what the second
// makes of it.
func TestPlace(t *testing.T) {
	const pricing = `<main><h1 id="plans">Plans</h1>
<section id="team"><h3>Team</h3><p>Team plan, billed yearly per seat.</p></section>
<section id="solo"><h3>Solo</h3><p>Solo plan, billed monthly.</p></section>
<table><tr><td>Seats</td><td>10</td></tr><tr><td>Seats</td><td>25</td></tr></table>
<img id="chart" src="chart.svg" alt=""></main>`
	onPricing := quote("billed yearly per seat", "Team plan,", ".")

	for _, tt := range []struct {
		name      string
		anchor    review.Anchor
		before    string
		next      string // the file in the next version; "-" for none
		want      string
		wantQuote string
	}{
		{name: "nothing changed", anchor: onPricing, next: pricing, want: review.Bound, wantQuote: "billed yearly per seat"},
		{name: "the markup around the words changed", anchor: onPricing,
			next: `<div class="card"><h3>Team</h3><p>Team plan, <strong>billed yearly</strong> <em>per seat</em>.</p></div>`,
			want: review.Bound, wantQuote: "billed yearly per seat"},
		{name: "the words moved to another block", anchor: onPricing,
			next: `<footer><p>Fine print: every plan is billed yearly per seat.</p></footer>`, want: review.Bound, wantQuote: "billed yearly per seat"},
		{name: "a word was added", anchor: onPricing,
			next: `<p>Team plan, billed yearly per active seat.</p>`, want: review.Moved, wantQuote: "billed yearly per active seat"},
		{name: "a typo was fixed", anchor: quote("Our anual plan costs less per month", "", ""),
			next: `<p>Pricing. Our annual plan costs less per month than paying monthly.</p>`, want: review.Moved, wantQuote: "Our annual plan costs less per month"},
		{name: "the sentence was rewritten", anchor: onPricing,
			next: `<p>Team plan: one invoice a year, for everyone on the team.</p>`, want: review.Gone},
		{name: "the words were removed, their neighbours kept", anchor: onPricing, next: `<p>Team plan, .</p>`, want: review.Gone},
		{name: "the section was removed", anchor: onPricing, next: `<h1>Plans</h1><p>Solo plan, billed monthly.</p>`, want: review.Gone},
		{name: "the file is gone", anchor: onPricing, next: "-", want: review.Gone},
		{name: "one of two occurrences, by its context", anchor: quote("Seats", "", "25"), next: pricing, want: review.Bound, wantQuote: "Seats"},
		{name: "a short quote is not looked for by likeness", anchor: quote("Seats", "", ""), next: `<td>Seat</td><td>Sears</td>`, want: review.Gone},
		{name: "a short quote between its neighbours", anchor: quote("10", "Seats", "Seats 25"), next: `<td>Seats</td><td>100</td><td>Seats</td><td>25</td>`, want: review.Gone},
		{name: "words a script wrote stay unknown", anchor: quote("Loaded from the API", "", ""), before: review.Unknown, next: pricing, want: review.Unknown},
		{name: "words a script wrote, now in the file", anchor: quote("billed yearly", "", ""), before: review.Unknown, next: pricing, want: review.Bound, wantQuote: "billed yearly"},
		{name: "upper and lower case", anchor: quote("Billed Yearly Per Seat", "", ""), next: pricing, want: review.Moved, wantQuote: "billed yearly per seat."},

		{name: "an element by its id", anchor: review.Anchor{Kind: review.AnchorElement, Element: &review.Element{Tag: "section", ID: "team", Text: "old words"}},
			next: pricing, want: review.Bound},
		{name: "an element by its tag and words", anchor: review.Anchor{Kind: review.AnchorElement, Element: &review.Element{Tag: "h3", Text: "Solo"}},
			next: pricing, want: review.Bound},
		{name: "an element whose id went to another tag", anchor: review.Anchor{Kind: review.AnchorElement, Element: &review.Element{Tag: "div", ID: "team"}},
			next: pricing, want: review.Gone},
		{name: "an element that is gone", anchor: review.Anchor{Kind: review.AnchorElement, Element: &review.Element{Tag: "h3", Text: "Enterprise"}},
			next: pricing, want: review.Gone},
		{name: "an element with its words inside its children", anchor: review.Anchor{Kind: review.AnchorElement, Element: &review.Element{Tag: "tr", Text: "Seats10"}},
			next: pricing, want: review.Bound},
		{name: "an element a script drew", anchor: review.Anchor{Kind: review.AnchorElement, Element: &review.Element{Tag: "li", Text: "Row 1"}},
			before: review.Unknown, next: pricing, want: review.Unknown},
		{name: "a point follows its element", anchor: review.Anchor{Kind: review.AnchorPoint, Element: &review.Element{Tag: "img", ID: "chart"}, Point: &review.Point{X: .4, Y: .2}},
			next: pricing, want: review.Bound},
		{name: "a point whose element is gone", anchor: review.Anchor{Kind: review.AnchorPoint, Element: &review.Element{Tag: "canvas", ID: "chart"}, Point: &review.Point{X: .4, Y: .2}},
			next: pricing, want: review.Gone},
		{name: "the whole page", anchor: review.Anchor{Kind: review.AnchorPage}, next: `<p>anything</p>`, want: review.Bound},
		{name: "the whole page of a file that is gone", anchor: review.Anchor{Kind: review.AnchorPage}, next: "-", want: review.Gone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var doc *review.Document
			if tt.next != "-" {
				doc = review.ParseDocument([]byte(tt.next))
			}
			state, found := review.Place(doc, tt.anchor, tt.before)
			if state != tt.want {
				t.Fatalf("Place = %s, want %s (found %+v)", state, tt.want, found.Quote)
			}
			if tt.wantQuote != "" && (found.Quote == nil || found.Quote.Exact != tt.wantQuote) {
				t.Errorf("Place found the quote %+v, want %q", found.Quote, tt.wantQuote)
			}
			if tt.wantQuote == "" && tt.anchor.Quote != nil && (found.Quote == nil || *found.Quote != *tt.anchor.Quote) {
				t.Errorf("Place left the quote %+v where it found nothing, want it as it was", found.Quote)
			}
		})
	}

	t.Run("a file that is no page of text", func(t *testing.T) {
		for _, a := range []review.Anchor{onPricing, {Kind: review.AnchorElement, Element: &review.Element{Tag: "p"}}} {
			if state, _ := review.Place(&review.Document{}, a, review.Bound); state != review.Unknown {
				t.Errorf("Place of a %s anchor in a file without text = %s, want unknown", a.Kind, state)
			}
		}
		if state, _ := review.Place(&review.Document{}, review.Anchor{Kind: review.AnchorPage}, ""); state != review.Bound {
			t.Errorf("Place of a page anchor in a file without text = %s, want bound", state)
		}
	})

	t.Run("plain text", func(t *testing.T) {
		doc := review.TextDocument([]byte("Release notes\n\nThe export   now runs nightly.\n"))
		if state, found := review.Place(doc, quote("export now runs nightly", "", ""), ""); state != review.Bound || found.Quote.Prefix != "Release notes The" {
			t.Errorf("Place in a text file = %s with the quote %+v", state, found.Quote)
		}
	})
}

// The floor keeps a repeated cell of a table from standing for words that
// were rewritten: nothing below it is called the same text.
func TestPlaceFloor(t *testing.T) {
	const table = `<table><tr><td>North</td><td>Revenue in the region grew by twelve percent this quarter</td></tr>
<tr><td>South</td><td>Revenue in the region fell by three percent this quarter</td></tr>
<tr><td>West</td><td>Costs in the region fell by three percent this quarter</td></tr></table>`
	doc := review.ParseDocument([]byte(table))
	state, found := review.Place(doc, quote("Revenue in the region grew by eleven percent this quarter", "", ""), "")
	if state != review.Moved || found.Quote.Exact != "Revenue in the region grew by twelve percent this quarter" {
		t.Errorf("a figure that changed = %s %+v; want moved to the cell that grew", state, found.Quote)
	}
	state, found = review.Place(doc, quote("Headcount is flat across the regions this quarter", "", ""), "")
	if state != review.Gone {
		t.Errorf("words that share little with any cell = %s %+v, want gone", state, found.Quote)
	}
}

func TestParseDocumentBounds(t *testing.T) {
	const textBytes = review.MaxElementText * 4
	for _, tt := range []struct {
		name         string
		src          string
		wantReadable bool
		maxKept      int
	}{
		{"nested without end", strings.Repeat("<div>", 100000) + "text", false, 0},
		{"nested within the limit", strings.Repeat("<div>", 1000) + strings.Repeat("word ", 100000), true, 1000 * 2 * textBytes},
		{"many elements", strings.Repeat("<i></i>", 300000), false, 0},
		{"one long text", "<div><div><div>" + strings.Repeat("x", 1<<20), true, 3 * 2 * textBytes},
	} {
		t.Run(tt.name, func(t *testing.T) {
			doc := review.ParseDocument([]byte(tt.src))
			if doc.Readable != tt.wantReadable {
				t.Errorf("ParseDocument(%d bytes).Readable = %v, want %v", len(tt.src), doc.Readable, tt.wantReadable)
			}
			if got := doc.Kept(); got > tt.maxKept {
				t.Errorf("ParseDocument(%d bytes) keeps %d bytes of element text, want at most %d", len(tt.src), got, tt.maxKept)
			}
		})
	}
}

func TestParseDocumentText(t *testing.T) {
	doc := review.ParseDocument([]byte(`<body><p>Team <b>plan</b></p><script>var x = "<p>no</p>"</script></body>`))
	if !doc.Readable || doc.Text != "Team plan" {
		t.Errorf("ParseDocument: readable %v, text %q; want the page's text", doc.Readable, doc.Text)
	}
	if state, _ := review.Place(doc, review.Anchor{Kind: review.AnchorElement, Element: &review.Element{Tag: "p", Text: "no"}}, ""); state != review.Gone {
		t.Errorf("an element inside a script was found: %s", state)
	}
	// Tags left open, closed twice or never opened read as a browser would
	// roughly have them, and never fail.
	for _, src := range []string{"<p>one<p>two</div></p></p>", "</p></body>", "<ul><li>a<li>b</ul>", "<b><i>x</b></i>", strings.Repeat("<div>", 1000) + "deep"} {
		if doc := review.ParseDocument([]byte(src)); !doc.Readable {
			t.Errorf("ParseDocument(%q) is not readable", src[:min(len(src), 40)])
		}
	}
}
