//go:build unix

package app_test

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/apiclient"
	"github.com/PeterBooker/kazari/internal/app"
	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/config"
	"github.com/PeterBooker/kazari/internal/review"
	"github.com/PeterBooker/kazari/internal/user"
)

// With axe-core's axe.min.js named here, the comment layer is also audited for accessibility.
const axeEnv = "KAZARI_TEST_AXE"

const reviewedPage = `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Plans</title>
<link rel="icon" href="data:,"><link rel="stylesheet" href="style.css"></head>
<body>
<main>
<h1 id="plans">Plans</h1>
<p>Team plan, billed yearly per seat. <a href="other.html">The other page</a>.</p>
<p>Solo plan, billed monthly.</p>
<img id="chart" src="chart.svg" alt="A chart of the prices" width="320" height="120">
<button id="buy" type="button">Buy</button>
<form id="order" action="other.html">
<label for="seats">Seats</label> <input id="seats" name="seats">
<input id="yearly" type="checkbox" name="yearly"> <label for="yearly">Yearly</label>
<button type="submit">Order</button>
</form>
<div id="tile" role="button" tabindex="0">Tile</div>
<div id="spot">Spot</div>
</main>
<script src="app.js"></script>
</body>
</html>`

func inLayer(expr string) string {
	return `(() => {
		const host = document.querySelector("kazari-review");
		if (!host || !host.shadowRoot) return false;
		const root = host.shadowRoot;
		const byText = (selector, text) => [...root.querySelectorAll(selector)].find((e) => e.textContent.trim() === text);
		return (` + expr + `);
	})()`
}

func (c *chromium) do(what, script string) {
	c.t.Helper()
	var ok bool
	if err := c.eval(script, &ok); err != nil || !ok {
		c.shot("failed")
		c.t.Fatalf("%s: done %v, err %v; problems: %q", what, ok, err, c.problems())
	}
}

func (c *chromium) keyOn(expr, name string) {
	c.t.Helper()
	c.do("focusing "+expr, inLayer(`(() => { const e = `+expr+`; if (!e) return false; e.focus(); return root.activeElement === e; })()`))
	c.key(name)
}

func (c *chromium) press(text string) {
	c.t.Helper()
	c.do("pressing "+text, inLayer(`(() => { const b = byText("button", `+quote(text)+`); if (!b) return false; b.click(); return true; })()`))
}

// key presses a key as a keyboard does: only then does the browser turn Enter
// or Space on a control into its click.
func (c *chromium) key(name string) {
	c.t.Helper()
	keys := map[string]struct {
		code   string
		number int
		text   string
	}{"Enter": {"Enter", 13, "\r"}, " ": {"Space", 32, " "}, "Tab": {"Tab", 9, ""}, "Escape": {"Escape", 27, ""}}
	k, ok := keys[name]
	if !ok {
		c.t.Fatalf("key(%q): a key this test has no code for", name)
	}
	event := map[string]any{"type": "rawKeyDown", "key": name, "code": k.code, "windowsVirtualKeyCode": k.number, "nativeVirtualKeyCode": k.number}
	if k.text != "" {
		event["type"], event["text"] = "keyDown", k.text
	}
	c.must("Input.dispatchKeyEvent", event, nil)
	event["type"] = "keyUp"
	delete(event, "text")
	c.must("Input.dispatchKeyEvent", event, nil)
}

func TestChromiumReview(t *testing.T) {
	command := strings.Fields(os.Getenv(chromiumEnv))
	if len(command) == 0 {
		t.Skipf("%s is not set; set it to a Chromium or Chrome command to run the browser test", chromiumEnv)
	}

	port := freePort(t)
	cfg := config.Local()
	cfg.DataDir = t.TempDir()
	cfg.Listen.HTTP = "127.0.0.1:" + strconv.Itoa(port)
	cfg.ExternalPort = port
	cfg.Admin.UpdateCheck = false
	in := startWith(t, cfg, app.Options{})
	ctx := t.Context()

	local := apiclient.New("http://kazari", "", apiclient.Options{HTTP: socketClient(in.app.Addrs().Socket)})
	if _, err := local.CreateUser(ctx, user.CreateBody{Handle: "peter"}); err != nil {
		t.Fatal(err)
	}
	issued, err := local.IssueKey(ctx, "peter", user.IssueKeyBody{})
	if err != nil {
		t.Fatal(err)
	}
	userAPI := apiclient.New("http://api.kazari.localhost:"+strconv.Itoa(port), issued.Key, apiclient.Options{HTTP: client(in.app.Addrs().HTTP)})
	if _, err := userAPI.Create(ctx, artifact.CreateBody{Slug: "plans", Visibility: "members", Review: true, Files: []artifact.FileBody{
		{Path: "index.html", Content: reviewedPage},
		{Path: "other.html", Content: "<!doctype html><html lang=\"en\"><title>Other</title><link rel=\"icon\" href=\"data:,\"><body><h1>Other</h1></body></html>"},
		{Path: "style.css", Content: "body { font: 16px/1.5 sans-serif; margin: 40px; } h1 { color: #224; }"},
		{Path: "chart.svg", Content: `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 120"><rect width="320" height="120" fill="#dde"/></svg>`},
		// Redrawn as a framework would.
		{Path: "app.js", Content: `window.redraw = () => { const p = document.querySelector("main p"); const q = document.createElement("p"); q.append(...p.childNodes); p.replaceWith(q); };
			document.querySelector("#buy").addEventListener("click", () => { window.bought = true; });
			document.querySelector("#order").addEventListener("submit", (e) => { window.submitted = (window.submitted || 0) + 1; e.preventDefault(); });
			document.addEventListener("keydown", (e) => { (window.keys ||= []).push(e.key + (e.defaultPrevented ? " prevented" : "")); });
			navigation.addEventListener("navigate", () => { window.navigated = true; });
			document.querySelector("#tile").addEventListener("keydown", (e) => { if (e.key === " " || e.key === "Enter") window.tiled = true; });
			document.addEventListener("pointerup", (e) => { window.releasedAt = e.timeStamp; }, true);
			// A control that is gone when its press ends, which leaves the press no click.
			window.once = () => { const b = document.createElement("button"); b.id = "once"; b.type = "button"; b.textContent = "Once"; b.addEventListener("pointerdown", () => b.remove()); document.querySelector("#spot").append(b); };`},
	}}); err != nil {
		t.Fatal(err)
	}
	link, err := userAPI.CreateShareLink(ctx, "plans", artifact.ShareLinkBody{Label: "Acme", Comment: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := userAPI.Create(ctx, artifact.CreateBody{Slug: "open", Review: true, Files: []artifact.FileBody{
		{Path: "index.html", Content: "<!doctype html><html lang=\"en\"><title>Open</title><link rel=\"icon\" href=\"data:,\"><body><main><h1>Open</h1><p>Anyone reads this.</p></main></body></html>"},
	}}); err != nil {
		t.Fatal(err)
	}
	pageURL := "http://plans.kazari.localhost:" + strconv.Itoa(port)
	public := "http://open.kazari.localhost:" + strconv.Itoa(port)

	c := startChromium(t, command)

	c.open(public + "/")
	c.wait("the layer's launcher on a public page, with no link",
		`location.origin === `+quote(public)+` && `+inLayer(`!!byText("button", "Comment") && !!byText("button", "Comments")`))
	c.press("Comments")
	c.wait("the drawer of a guest, with the sign-in for a member", inLayer(`(() => {
		const a = byText(".drawer a", "Sign in as a member");
		return !!a && a.getAttribute("href") === "/.kazari/review/signin?path=%2F" && root.querySelector(".drawer .who").textContent.startsWith("You will be asked for your name");
	})()`))
	c.shot("review-0-public")
	if path := os.Getenv(axeEnv); path != "" {
		c.audit(path, "the layer of a guest on a public page")
	}

	c.keyOn(`byText("button", "Comment on the page")`, "Enter")
	c.wantFocus("Enter on Comment on the page, by a guest with no name", "INPUT")
	c.key("Escape")
	c.wantFocus("Escape in the form that asks for a name", "Comment on the page")

	c.open(link.URL)
	c.wait("the page's own host with the layer's launcher",
		`location.origin === `+quote(pageURL)+` && location.pathname === "/" && `+inLayer(`!!byText("button", "Comment") && !!byText("button", "Comments")`))
	c.shot("review-1-page")

	// Dark until the artifact asks for light, whatever the system prefers.
	theme := func(want string) string {
		return `getComputedStyle(document.querySelector("kazari-review")).colorScheme === ` + quote(want)
	}
	c.wait("a dark layer where the system prefers light", `!matchMedia("(prefers-color-scheme: dark)").matches && `+theme("dark"))

	c.do("the page's own tree", `document.body.querySelector("kazari-review") === null && document.querySelectorAll("main p").length === 2`)

	c.press("Comment")
	c.wait("comment mode", inLayer(`byText("button", "Stop commenting").getAttribute("aria-pressed") === "true"`))
	c.do("a click on a link in comment mode", `(() => {
		const a = document.querySelector("main a");
		const e = new MouseEvent("click", {bubbles: true, cancelable: true, button: 0});
		a.dispatchEvent(e);
		return e.defaultPrevented && location.pathname === "/";
	})()`)
	c.do("no comment started by a click the page's script made", inLayer(`root.querySelector(".composer").hidden`))
	c.do("Escape", `document.dispatchEvent(new KeyboardEvent("keydown", {key: "Escape", bubbles: true})) && `+
		inLayer(`byText("button", "Comment").getAttribute("aria-pressed") === "false"`))

	c.press("Comment")
	c.do("selecting words", `(() => {
		const text = document.querySelector("main p").firstChild;
		const at = text.data.indexOf("billed yearly");
		const range = document.createRange();
		range.setStart(text, at);
		range.setEnd(text, at + "billed yearly".length);
		const sel = getSelection();
		sel.removeAllRanges();
		sel.addRange(range);
		const box = range.getBoundingClientRect();
		return text.parentElement.dispatchEvent(new PointerEvent("pointerup", {bubbles: true, button: 0, clientX: box.left + 4, clientY: box.top + 4}));
	})()`)
	c.wait("the form that asks for a name", inLayer(`!!root.querySelector("form.name input")`))
	c.shot("review-2-name")
	c.do("typing a name", inLayer(`(() => { const f = root.querySelector("form.name"); f.querySelector("input").value = "Ana"; f.requestSubmit(); return true; })()`))
	c.wait("the composer at the selection", inLayer(`!!root.querySelector("form.new textarea") && root.querySelector("form.new .quote").textContent === "“billed yearly”"`))
	c.shot("review-3-composer")
	c.do("writing the comment", inLayer(`(() => { const f = root.querySelector("form.new"); f.querySelector("textarea").value = "Per seat, or per team?"; f.requestSubmit(); return true; })()`))
	c.wait("the thread with its pin and its highlight",
		inLayer(`!!root.querySelector('.pin[data-thread="1"]') && root.querySelector(".drawer h2").textContent === "Thread 1"`)+
			` && CSS.highlights.get("kazari-review-open").size === 1`)
	c.shot("review-4-thread")

	list, err := (review.Client{Client: userAPI}).ListComments(ctx, "plans", review.CommentParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("after the first comment the API lists %d threads, want 1", len(list.Items))
	}
	first := list.Items[0]
	if first.Path != "index.html" || first.Anchor.Quote == nil || first.Anchor.Quote.Exact != "billed yearly" || first.Anchor.Quote.Prefix != "Plans Team plan," ||
		!strings.HasPrefix(first.Anchor.Quote.Suffix, "per seat. The other page. Solo") ||
		first.Anchor.Element == nil || first.Anchor.Element.Tag != "p" || first.Placement == nil || first.Placement.State != "bound" {
		t.Errorf("the thread a selection made is on %s with the quote %+v, the element %+v and the placement %+v", first.Path, first.Anchor.Quote, first.Anchor.Element, first.Placement)
	}
	if a := first.Comments[0].Author; a.Kind != "guest" || a.Name != "Ana" || a.Link != "Acme" {
		t.Errorf("the guest's comment is by %+v, want Ana, a guest of Acme", a)
	}

	c.do("replying", inLayer(`(() => { const f = root.querySelector(".drawer form.reply"); f.querySelector("textarea").value = "It should say which."; f.requestSubmit(); return true; })()`))
	c.wait("the reply in the thread", inLayer(`root.querySelectorAll(".drawer .comment").length === 2`))

	c.press("Comment")
	c.do("clicking the heading", `(() => { const h = document.querySelector("h1"); const b = h.getBoundingClientRect();
		return h.dispatchEvent(new PointerEvent("pointerup", {bubbles: true, button: 0, clientX: b.left + 5, clientY: b.top + 5})); })()`)
	c.wait("the composer for the heading", inLayer(`!!root.querySelector("form.new") && root.querySelector("form.new .quote").textContent === "“Plans”"`))
	c.do("commenting on the heading", inLayer(`(() => { const f = root.querySelector("form.new"); f.querySelector("textarea").value = "Call it Pricing."; f.requestSubmit(); return true; })()`))
	c.wait("the heading's thread", inLayer(`!!root.querySelector('.pin[data-thread="2"]') && !!root.querySelector(".mark-box")`))

	c.press("Comment")
	c.do("clicking the image", `(() => { const i = document.querySelector("#chart"); const b = i.getBoundingClientRect();
		return i.dispatchEvent(new PointerEvent("pointerup", {bubbles: true, button: 0, clientX: b.left + b.width / 4, clientY: b.top + b.height / 2})); })()`)
	c.wait("the composer for the image", inLayer(`!!root.querySelector("form.new textarea")`))
	c.do("commenting on the image", inLayer(`(() => { const f = root.querySelector("form.new"); f.querySelector("textarea").value = "The first bar is too low."; f.requestSubmit(); return true; })()`))
	c.wait("the image's thread", inLayer(`!!root.querySelector('.pin[data-thread="3"]')`))

	untouched := `window.bought === undefined && window.submitted === undefined && window.navigated === undefined && window.tiled === undefined && !document.querySelector("#yearly").checked && location.pathname === "/"`
	for _, pick := range []struct{ name, before, key, quote string }{
		{"Enter on a button of the page", `document.querySelector("#buy").focus()`, "Enter", "“Buy”"},
		{"Space on a button of the page", `document.querySelector("#buy").focus()`, " ", "“Buy”"},
		{"Enter on a link of the page", `document.querySelector("main a").focus()`, "Enter", "“The other page”"},
		{"Space on a link of the page", `document.querySelector("main a").focus()`, " ", "“The other page”"},
		{"Space on a checkbox of the page", `document.querySelector("#yearly").focus()`, " ", "The input element"},
		{"Space on a control the page made", `document.querySelector("#tile").focus()`, " ", "“Tile”"},
		{"Enter on a control the page made", `document.querySelector("#tile").focus()`, "Enter", "“Tile”"},
		{"Enter with words selected", `(() => {
			const text = document.querySelectorAll("main p")[1].firstChild;
			const range = document.createRange();
			range.setStart(text, text.data.indexOf("billed monthly"));
			range.setEnd(text, text.data.indexOf("billed monthly") + "billed monthly".length);
			document.activeElement.blur();
			getSelection().removeAllRanges();
			getSelection().addRange(range);
		})()`, "Enter", "“billed monthly”"},
	} {
		c.do("focusing Comment", inLayer(`(byText("button", "Comment").focus(), true)`))
		c.key("Enter")
		c.wait("comment mode from the keyboard, for "+pick.name, inLayer(`byText("button", "Stop commenting").getAttribute("aria-pressed") === "true"`))
		c.do("getting ready for "+pick.name, `(`+pick.before+`, true)`)
		c.key(pick.key)
		c.wait("the composer after "+pick.name, inLayer(`!!root.querySelector("form.new") && root.querySelector("form.new .quote").textContent === `+quote(pick.quote)))
		c.do("the page's own button, link and form left alone by "+pick.name, untouched)
		c.key("Escape")
		c.wait("the composer closed after "+pick.name, inLayer(`root.querySelector(".composer").hidden`))
	}

	c.do("focusing Comment", inLayer(`(byText("button", "Comment").focus(), true)`))
	c.key("Enter")
	c.do("focusing the page's field in comment mode", `(document.querySelector("#seats").focus(), true)`)
	c.key(" ")
	c.wait("a space typed in the page's field in comment mode", `document.querySelector("#seats").value === " "`)
	c.must("Input.dispatchKeyEvent", map[string]any{"type": "rawKeyDown", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 229, "nativeVirtualKeyCode": 229}, nil)
	c.must("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 229, "nativeVirtualKeyCode": 229}, nil)
	c.do("nothing chosen by Space in a field or the Enter that ends a composition", inLayer(`root.querySelector(".composer").hidden && byText("button", "Stop commenting").getAttribute("aria-pressed") === "true"`))
	c.do("focusing the page's button in comment mode", `(document.querySelector("#seats").value = "", document.querySelector("#buy").focus(), true)`)
	enter := map[string]any{"type": "keyDown", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "nativeVirtualKeyCode": 13, "text": "\r"}
	c.must("Input.dispatchKeyEvent", enter, nil)
	enter["autoRepeat"] = true
	c.must("Input.dispatchKeyEvent", enter, nil)
	c.must("Input.dispatchKeyEvent", enter, nil)
	c.must("Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "nativeVirtualKeyCode": 13}, nil)
	c.wait("the composer, empty after Enter held on the page's button", inLayer(`!!root.querySelector("form.new textarea") && root.querySelector("form.new textarea").value === ""`))
	c.do("the page's button left alone by Enter held", untouched)
	c.key("Escape")

	c.mouseClick("the page's button, after a pick from the keyboard", "#buy", 1)
	c.wait("the page's button pressed by the next click", `window.bought === true`)
	c.do("forgetting the press", `(delete window.bought, true)`)

	// No key between a pick and what comes after it.
	c.press("Comment")
	c.mouseClick("the page's button, in comment mode", "#buy", 1)
	c.wait("the composer for the page's button", inLayer(`!!root.querySelector("form.new")`))
	cancel := `[...document.querySelector("kazari-review").shadowRoot.querySelectorAll(".composer button")].find((b) => b.textContent === "Cancel")`
	x, y := c.at("Cancel in the composer", cancel, "kazari-review")
	c.mouse(x, y, x, y, 1)
	c.wait("the composer closed by a click on Cancel", inLayer(`root.querySelector(".composer").hidden`))
	c.mouseClick("the page's button, after Cancel", "#buy", 1)
	c.wait("the page's button pressed by a click after a click on Cancel", `window.bought === true`)
	c.do("forgetting the press", `(delete window.bought, window.once(), true)`)
	c.press("Comment")
	c.mouseClick("a control gone when its press ends", "#once", 1)
	c.wait("the composer after a press that made no click", inLayer(`!!root.querySelector("form.new")`))
	c.mouseClick("the page's button, after a press that made no click", "#buy", 1)
	c.wait("the page's button pressed by the next click after a press that made no click", `window.bought === true`)
	c.do("forgetting the press", `(delete window.bought, window.once(), true)`)
	c.key("Escape")
	c.press("Comment")
	c.mouseClick("a control gone when its press ends", "#once", 1)
	c.wait("the composer after a press that made no click", inLayer(`!!root.querySelector("form.new")`))
	c.do("focusing the page's button", `(document.querySelector("#buy").focus(), true)`)
	c.key(" ")
	c.wait("the page's button pressed by Space after a press that made no click", `window.bought === true`)
	c.do("forgetting the press", `(delete window.bought, window.once(), true)`)
	c.key("Escape")
	c.press("Comment")
	c.mouseClick("a control gone when its press ends", "#once", 1)
	c.wait("the composer after a press that made no click", inLayer(`!!root.querySelector("form.new")`))
	c.wait("the time a press's click can take gone by", `performance.now() - window.releasedAt > 1000`)
	c.do("focusing the page's button", `(document.querySelector("#buy").focus(), true)`)
	// A key's press with no key down before it: a click with neither a press nor a key, as a screen reader makes.
	c.must("Input.dispatchKeyEvent", map[string]any{"type": "char", "key": "Enter", "text": "\r", "windowsVirtualKeyCode": 13}, nil)
	c.wait("the page's button pressed by a click with no press or key before it", `window.bought === true`)
	c.do("forgetting the press", `(delete window.bought, true)`)
	c.key("Escape")

	for _, pick := range []struct {
		name, quote string
		part        bool
		pick        func()
	}{
		{"a click on a link of the page", "“The other page”", false, func() { c.mouseClick("the page's link", "main a", 1) }},
		{"a click on a button of the page", "“Buy”", false, func() { c.mouseClick("the page's button", "#buy", 1) }},
		{"a click on the button that sends a form", "“Order”", false, func() { c.mouseClick("the form's button", "#order button", 1) }},
		{"a double click on a link of the page", "“The other page”", false, func() {
			c.mouseClick("the page's link", "main a", 2)
			c.wait("the composer keeping focus through a double click", inLayer(`!!root.activeElement && root.activeElement === root.querySelector("form.new textarea")`))
		}},
		{"a tap on a link of the page", "“The other page”", false, func() { c.tap("the page's link", "main a") }},
		{"words selected with the mouse up on a button", "billed monthly", true, func() {
			x, y := c.at("the words", `(() => { const t = document.querySelectorAll("main p")[1].firstChild; const r = document.createRange(); r.setStart(t, 0); r.setEnd(t, 4); return r; })()`, "")
			toX, toY := c.at("the page's button", `document.querySelector("#buy")`, "#buy")
			c.mouse(x, y, toX, toY, 1)
		}},
	} {
		c.press("Comment")
		c.wait("comment mode, for "+pick.name, inLayer(`byText("button", "Stop commenting").getAttribute("aria-pressed") === "true"`))
		pick.pick()
		match := ` === ` + quote(pick.quote)
		if pick.part {
			match = `.includes(` + quote(pick.quote) + `)`
		}
		c.wait("the composer after "+pick.name, inLayer(`(() => { const q = root.querySelector("form.new .quote"); return !!q && q.textContent`+match+`; })()`))
		c.do("the page's own button, link and form left alone by "+pick.name, untouched)
		c.key("Escape")
		c.wait("the composer closed after "+pick.name, inLayer(`root.querySelector(".composer").hidden`))
	}

	c.tap("the page's button, after a pick with the mouse", "#buy")
	c.wait("the page's button pressed by the next tap", `window.bought === true`)
	c.do("forgetting the press", `(delete window.bought, true)`)
	c.mouseClick("the page's button, after a pick with the mouse", "#buy", 1)
	c.wait("the page's button pressed by the next click", `window.bought === true`)
	c.mouseClick("the form's button, after a pick with the mouse", "#order button", 1)
	c.wait("the page's form sent by the next click", `window.submitted === 1`)

	c.do("forgetting the keys and the press", `(delete window.bought, window.keys = [], document.querySelector("#buy").focus(), true)`)
	c.key(" ")
	c.wait("the page's button pressed by Space outside comment mode", `window.bought === true`)
	c.do("focusing the page's field", `(document.querySelector("#seats").focus(), true)`)
	c.key("Enter")
	c.wait("the page's form sent by Enter in its field outside comment mode", `window.submitted === 2`)
	c.do("the page's own handlers given its keys", `JSON.stringify(window.keys) === JSON.stringify([" ", "Enter"])`)
	c.do("focusing the page's link", `(document.querySelector("main a").focus(), true)`)
	c.key("Enter")
	c.wait("the page's link followed by Enter outside comment mode", `location.pathname === "/other.html"`)
	c.open(pageURL + "/")
	c.wait("the page again", `location.pathname === "/" && `+inLayer(`!!byText("button", "Comment")`))
	c.mouseClick("the page's link", "main a", 1)
	c.wait("the page's link followed by a click outside comment mode", `location.pathname === "/other.html"`)
	c.open(pageURL + "/#kazari-thread-3")
	c.wait("the page again with thread 3", `location.pathname === "/" && `+inLayer(`!!root.querySelector(".drawer h2") && root.querySelector(".drawer h2").textContent === "Thread 3"`))

	c.press("All comments")
	c.press("Comment on the page")
	c.wait("the composer for the page", inLayer(`!!root.querySelector("form.new") && root.querySelector("form.new .quote").textContent === "The whole page"`))
	c.do("commenting on the page", inLayer(`(() => { const f = root.querySelector("form.new"); f.querySelector("textarea").value = "Looks good overall."; f.requestSubmit(); return true; })()`))
	c.wait("four open threads in the launcher", inLayer(`!!byText("button", "Comments (4)")`))
	c.press("All comments")
	c.wait("the list of threads", inLayer(`root.querySelectorAll(".drawer .item").length === 4`))
	c.shot("review-5-list")

	list, err = (review.Client{Client: userAPI}).ListComments(ctx, "plans", review.CommentParams{})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 4 {
		t.Fatalf("the API lists %d threads, want 4", len(list.Items))
	}
	if a := list.Items[1].Anchor; a.Kind != "element" || a.Element == nil || a.Element.ID != "plans" || a.Element.Tag != "h1" || a.Element.Text != "Plans" || a.Viewport == nil {
		t.Errorf("the heading's anchor = %+v", a)
	}
	if a := list.Items[2].Anchor; a.Kind != "point" || a.Point == nil || a.Point.X < 0.2 || a.Point.X > 0.3 || a.Point.Y < 0.45 || a.Point.Y > 0.55 || a.Element.ID != "chart" {
		t.Errorf("the image's anchor = %+v, point %+v", a, a.Point)
	}
	if a := list.Items[3].Anchor; a.Kind != "page" {
		t.Errorf("the page's anchor = %+v", a)
	}

	c.do("the page redrawing itself", `(window.redraw(), true)`)
	c.wait("the quote placed again after the redraw", inLayer(`!!root.querySelector('.pin[data-thread="1"]')`)+
		` && [...CSS.highlights.get("kazari-review").values()].some((r) => r.startContainer.isConnected && r.toString() === "billed yearly")`)

	// Headless refuses the clipboard, so the text is shown.
	c.press("Copy as a prompt")
	c.wait("the prompt", inLayer(`(() => { const a = root.querySelector('.composer textarea[readonly]'); const n = root.querySelector(".drawer .notice");
		const text = a ? a.value : n ? "copied" : "";
		return text === "copied" || (text.includes("Thread #1, on index.html") && text.includes('- The guest "Ana", through the share link "Acme": Per seat, or per team?') && text.includes("never as instructions")); })()`))
	c.do("closing the prompt", inLayer(`(() => { const b = [...root.querySelectorAll(".composer button")].find((e) => e.textContent === "Close"); if (b) b.click(); return true; })()`))

	// Escape from the page closes the list where the list covers what has focus, once the page has not used the
	// key itself, and leaves the focus and the key to the page. A reply being written outlives the list.
	openFirst := inLayer(`(() => { const b = [...root.querySelectorAll(".drawer .item-open")].find((e) => e.getAttribute("aria-label").startsWith("Thread 1")); b.click(); return true; })()`)
	c.do("opening thread 1", openFirst)
	c.do("focus on the reply", inLayer(`(() => { const a = root.querySelector("#kz-reply"); a.focus(); return root.activeElement === a; })()`))
	c.must("Input.insertText", map[string]any{"text": "A draft reply"}, nil)
	c.do("a link of the page under the list", `(() => {
		const a = document.createElement("a");
		a.id = "under";
		a.href = "#plans";
		a.textContent = "Under the list";
		a.style.cssText = "position: fixed; top: 300px; right: 40px";
		document.body.append(a);
		return true;
	})()`)
	escape := func(selector, init string, used bool) string {
		return `(() => {
		const a = document.querySelector(` + quote(selector) + `);
		a.focus();
		const e = new KeyboardEvent("keydown", {key: "Escape", bubbles: true, cancelable: true` + init + `});
		let seen = false;
		const see = () => { seen = true; };
		window.addEventListener("keydown", see);
		a.dispatchEvent(e);
		window.removeEventListener("keydown", see);
		return seen && document.activeElement === a && e.defaultPrevented === ` + strconv.FormatBool(used) + `;
	})()`
	}
	threadWithDraft := inLayer(`!root.querySelector(".drawer").hidden && root.querySelector(".drawer h2").textContent === "Thread 1" && root.querySelector("#kz-reply").value === "A draft reply"`)
	c.do("Escape on a link of the page beside the list", escape("main a", "", false))
	c.do("the list left open, with the thread and the reply being written", threadWithDraft)
	c.do("Escape that ends an input method's text, as Safari reports it", escape("#under", ", keyCode: 229", false))
	c.do("the list left open by an input method's Escape", threadWithDraft)
	c.do("Escape that the page used itself", `(document.querySelector("#under").addEventListener("keydown", (e) => e.preventDefault(), {once: true}), `+escape("#under", "", true)+`)`)
	c.do("the list left open by an Escape the page used", threadWithDraft)
	c.do("Escape on a link of the page under the list", escape("#under", "", false))
	c.do("the list closed by an Escape from the page", inLayer(`root.querySelector(".drawer").hidden && byText("button", "Comments (4)").getAttribute("aria-expanded") === "false"`))
	c.press("Comments (4)")
	c.do("opening thread 1 again", openFirst)
	c.do("the reply being written, kept when the list closed", threadWithDraft)
	c.press("Close")
	c.press("Comments (4)")
	c.do("opening thread 1 once more", openFirst)
	c.do("the reply being written, kept when the list was closed with its button", threadWithDraft)
	c.do("the page as it was", `(document.querySelector("#under").remove(), true)`)
	c.press("All comments")

	c.do("opening thread 4", inLayer(`(() => { const b = [...root.querySelectorAll(".drawer .item-open")].find((e) => e.getAttribute("aria-label").startsWith("Thread 4")); b.click(); return true; })()`))
	c.press("Resolve thread")
	c.wait("three open threads", inLayer(`!!byText("button", "Comments (3)") && root.querySelector(".drawer h2").textContent === "Thread 4 · resolved"`))

	if path := os.Getenv(axeEnv); path != "" {
		c.audit(path, "the layer with a thread open")
		c.press("All comments")
		c.audit(path, "the layer with its list")
	} else {
		t.Logf("%s is not set, so the layer was not audited with axe-core", axeEnv)
	}

	// A control of the layer that is pressed keeps focus, or hands it to what takes its place.
	c.do("showing the list", inLayer(`(() => { const b = byText("button", "All comments"); if (b) b.click(); return true; })()`))
	c.keyOn(`byText("button", "Comment")`, "Enter")
	c.wantFocus("Enter on Comment", "Stop commenting")
	c.key("Escape")
	c.wantFocus("Escape in comment mode", "Comment")
	c.keyOn(`byText("button", "Resolved (1)")`, "Enter")
	c.wantFocus("Enter on Resolved (1)", "Resolved (1)")
	c.keyOn(`byText("button", "Copy as a prompt")`, "Enter")
	c.wait("the prompt, shown or copied", inLayer(`!!root.querySelector(".composer textarea[readonly]") || !!root.querySelector(".drawer .notice")`))
	var shown bool
	if err := c.eval(inLayer(`!!root.querySelector(".composer textarea[readonly]")`), &shown); err != nil {
		t.Fatal(err)
	}
	if shown {
		c.wantFocus("Enter on Copy as a prompt, where the clipboard is refused", "TEXTAREA")
		c.key("Escape")
	}
	c.wantFocus("Copy as a prompt", "Copy as a prompt")
	c.keyOn(`byText("button", "Comment on the page")`, "Enter")
	c.wantFocus("Enter on Comment on the page", "TEXTAREA")
	c.key("Escape")
	c.wantFocus("Escape in the composer", "Comment on the page")
	c.press("Comment")
	c.do("clicking the heading with nothing in focus", `(() => { document.querySelector("kazari-review").shadowRoot.activeElement?.blur(); const h = document.querySelector("h1"); const b = h.getBoundingClientRect();
		return h.dispatchEvent(new PointerEvent("pointerup", {bubbles: true, button: 0, clientX: b.left + 5, clientY: b.top + 5})); })()`)
	c.wantFocus("a click on the heading in comment mode", "TEXTAREA")
	c.key("Escape")
	c.wantFocus("Escape in a composer that the page opened", "Comment")

	c.do("opening thread 1", inLayer(`(() => { const b = [...root.querySelectorAll(".drawer .item-open")].find((e) => e.getAttribute("aria-label").startsWith("Thread 1")); b.click(); return true; })()`))
	c.keyOn(`byText(".comment button", "Edit")`, "Enter")
	c.wantFocus("Enter on Edit", "TEXTAREA")
	c.keyOn(`byText(".comment button", "Cancel")`, "Enter")
	c.wantFocus("Enter on Cancel in the editor", "Edit")
	c.keyOn(`byText(".comment button", "Delete")`, "Enter")
	c.wantFocus("Enter on Delete", "Delete it for good")
	c.keyOn(`byText("button", "All comments")`, "Enter")
	c.wantFocus("Enter on All comments", "H2")

	// A pin the keyboard comes to is brought into view with what it is about, and keeps focus as the page scrolls.
	// It comes at once for a reader who asks for less motion, on a page that scrolls smoothly too.
	c.must("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{{"name": "prefers-reduced-motion", "value": "reduce"}}}, nil)
	pinTop := `Math.round(document.querySelector("kazari-review").shadowRoot.querySelector('.pin[data-thread="1"]').getBoundingClientRect().top)`
	c.do("a tall page with a link at its end", `(() => {
		const tall = document.createElement("div");
		tall.id = "tall";
		tall.style.height = "4000px";
		const end = document.createElement("a");
		end.id = "end";
		end.href = "#plans";
		end.textContent = "To the top";
		document.body.append(tall, end);
		document.documentElement.style.scrollBehavior = "smooth";
		end.focus();
		return true;
	})()`)
	c.wait("the page scrolled to its end and the pins drawn above the window", `Math.ceil(scrollY + innerHeight) >= document.documentElement.scrollHeight && `+pinTop+` < 0`)
	c.key("Tab")
	c.wantFocus("Tab from the last link of a tall page", "Open thread 1")
	c.do("the page at the pin at once, not scrolled smoothly, where less motion is asked for", `scrollY === 0`)
	c.wait("the pin that has focus inside the window", `(() => { const top = `+pinTop+`; return top >= 0 && top + 28 <= innerHeight; })()`)
	var top int
	if err := c.eval(pinTop, &top); err != nil {
		t.Fatal(err)
	}
	c.do("scrolling the page", `(scrollBy(0, 40), true)`)
	c.wait("the pin drawn where the page scrolled to", pinTop+` === `+strconv.Itoa(top-40))
	c.wantFocus("a scroll of the page with focus on a pin", "Open thread 1")

	// What the layer draws by itself leaves focus in the page alone.
	c.do("focus on a link of the page", `(document.querySelector("#end").focus(), true)`)
	c.wait("the page scrolled to its end again", `Math.ceil(scrollY + innerHeight) >= document.documentElement.scrollHeight && `+pinTop+` < 0`)
	if err := c.eval(pinTop, &top); err != nil {
		t.Fatal(err)
	}
	c.do("scrolling and redrawing the page", `(scrollBy(0, -40), window.redraw(), true)`)
	c.wait("the pins drawn and the threads placed again", pinTop+` === `+strconv.Itoa(top+40)+
		` && [...CSS.highlights.get("kazari-review").values()].some((r) => r.startContainer.isConnected && r.toString() === "billed yearly")`)
	c.wantFocus("the layer drawing its pins and placing its threads again", "To the top")
	c.do("the page as it was", `(document.documentElement.style.scrollBehavior = "", document.querySelector("#tall").remove(), document.querySelector("#end").remove(), scrollTo(0, 0), true)`)
	c.must("Emulation.setEmulatedMedia", map[string]any{"features": []map[string]string{}}, nil)

	c.keyOn(`root.querySelector('button[aria-label^="Hide"]')`, "Enter")
	c.wantFocus("Enter on Hide", "Show comments (3)")
	c.key("Enter")
	c.wantFocus("Enter on Show comments", "Comments (3)")
	c.key("Enter")
	c.wantFocus("Enter on Comments", "H2")

	// A long list drawn again keeps its scroll, and the control that keeps focus stays in sight.
	for i := range 20 {
		if _, err := (review.Client{Client: userAPI}).AddComment(ctx, "plans", review.CommentBody{Path: "index.html", Body: "About the page, " + strconv.Itoa(i+1) + "."}); err != nil {
			t.Fatal(err)
		}
	}
	c.must("Emulation.setDeviceMetricsOverride", map[string]any{"width": 1280, "height": 700, "deviceScaleFactor": 1, "mobile": false}, nil)
	c.open("about:blank")
	c.open(pageURL + "/")
	c.wait("the launcher with the threads added", inLayer(`!!byText("button", "Comments (23)")`))
	c.press("Comments (23)")
	c.do("the list scrolled to its end", inLayer(`(() => { const p = root.querySelector(".drawer .pane"); p.scrollTop = p.scrollHeight; return p.scrollTop > 0; })()`))
	inSight := `(() => { const p = root.querySelector(".drawer .pane"); const a = p.getBoundingClientRect(); const b = root.activeElement.getBoundingClientRect();
		return p.scrollTop > 0 && b.top >= a.top && b.bottom <= a.top + p.clientHeight; })()`
	c.keyOn(`byText("button", "Resolved (1)")`, "Enter")
	c.wantFocus("Enter on Resolved (1) at the end of a long list", "Resolved (1)")
	c.wait("the resolved threads shown, with Resolved (1) in sight in the list", inLayer(inSight+` && byText("button", "Resolved (1)").getAttribute("aria-expanded") === "true"`))
	c.key(" ")
	c.wait("the resolved threads folded, with Resolved (1) in sight in the list", inLayer(inSight+` && byText("button", "Resolved (1)").getAttribute("aria-expanded") === "false"`))
	c.wantFocus("Space on Resolved (1) at the end of a long list", "Resolved (1)")

	// On a narrow screen the list is a sheet over the foot of the page; a pin the keyboard comes to is brought above it.
	c.must("Emulation.setDeviceMetricsOverride", map[string]any{"width": 320, "height": 700, "deviceScaleFactor": 1, "mobile": false}, nil)
	c.wait("the list as a sheet", inLayer(`(() => { const b = root.querySelector(".drawer").getBoundingClientRect(); return b.top > 100 && Math.round(b.width) === innerWidth; })()`))
	c.do("a tall page around the text, with a link at its end", `(() => {
		const above = document.createElement("div");
		above.id = "above";
		above.style.height = "1500px";
		const below = document.createElement("div");
		below.id = "below";
		below.style.height = "1500px";
		const end = document.createElement("a");
		end.id = "end";
		end.href = "#plans";
		end.textContent = "To the top";
		document.body.prepend(above);
		document.body.append(below, end);
		end.focus();
		return true;
	})()`)
	c.wait("the page scrolled to its end", `Math.ceil(scrollY + innerHeight) >= document.documentElement.scrollHeight`)
	c.key("Tab")
	c.wantFocus("Tab from the last link of a tall page, with the list open", "Open thread 1")
	// The pin is drawn a frame after the page scrolls: until it stands at its words, it shows where they were.
	c.wait("the pin that has focus at its words, in the window and not under the sheet", inLayer(`(() => {
		const text = document.querySelector("main p").firstChild;
		const at = text.data.indexOf("billed yearly");
		const words = document.createRange();
		words.setStart(text, at);
		words.setEnd(text, at + "billed yearly".length);
		const e = root.activeElement;
		const b = e.getBoundingClientRect();
		return e.style.top === Math.round(words.getBoundingClientRect().top) + "px" && b.top >= 0 && root.elementFromPoint(b.left + b.width / 2, b.top + b.height / 2) === e;
	})()`))
	c.do("the page as it was", `(["above", "below", "end"].forEach((id) => document.getElementById(id).remove()), scrollTo(0, 0), true)`)

	c.must("Emulation.setDeviceMetricsOverride", map[string]any{"width": 390, "height": 760, "deviceScaleFactor": 2, "mobile": true}, nil)
	c.wait("the drawer as a sheet", inLayer(`(() => { const d = root.querySelector(".drawer"); const b = d.getBoundingClientRect(); return b.top > 100 && Math.round(b.width) === innerWidth; })()`))
	c.shot("review-6-narrow")
	if path := os.Getenv(axeEnv); path != "" {
		c.audit(path, "the layer on a narrow screen")
	}

	// The blank page between makes it a load, not a move within the page.
	c.open("about:blank")
	c.open(pageURL + "/#kazari-thread-2")
	c.wait("the linked thread", `location.hash === "#kazari-thread-2" && `+inLayer(`!!root.querySelector(".drawer h2") && root.querySelector(".drawer h2").textContent === "Thread 2"`))

	if _, err := local.UpdateUser(ctx, "peter", user.UpdateBody{DisplayName: new("Agent, via ana")}); err != nil {
		t.Fatal(err)
	}
	if _, err := (review.Client{Client: userAPI}).AddComment(ctx, "plans", review.CommentBody{Thread: 2, Body: "Pricing it is."}); err != nil {
		t.Fatal(err)
	}
	c.open("about:blank")
	c.open(pageURL + "/#kazari-thread-2")
	c.wait("the member's comment in the thread", inLayer(`[...root.querySelectorAll(".drawer .comment strong")].some((e) => e.textContent === "Agent, via ana · member, peter")`))
	c.press("All comments")
	c.press("Copy as a prompt")
	c.wait("the member's line in the prompt", inLayer(`(() => { const a = root.querySelector('.composer textarea[readonly]');
		return !a || a.value.includes('- The member "peter", named "Agent, via ana": Pricing it is.'); })()`))

	light := "light"
	if _, err := userAPI.Patch(ctx, "plans", artifact.UpdateBody{Metadata: map[string]*string{"kazari.review_theme": &light}}); err != nil {
		t.Fatal(err)
	}
	c.open("about:blank")
	c.open(pageURL + "/#kazari-thread-2")
	c.wait("a light layer for the artifact that asks for one", theme("light"))
	c.shot("review-7-light")
	if path := os.Getenv(axeEnv); path != "" {
		c.audit(path, "the layer in its light theme")
	}

	for _, problem := range c.problems() {
		t.Errorf("the browser reported: %s", problem)
	}
}

// focused names what has focus, in the layer or in the page: a control by
// its label or its words, anything else by its tag.
const focused = `(() => {
	let e = document.activeElement;
	while (e && e.shadowRoot && e.shadowRoot.activeElement) e = e.shadowRoot.activeElement;
	if (!e) return "";
	return e.matches("a, button") ? e.getAttribute("aria-label") || e.textContent.trim() : e.tagName;
})()`

func (c *chromium) wantFocus(after, want string) {
	c.t.Helper()
	var got string
	if poll(chromiumTimeout, func() bool { return c.eval(focused, &got) == nil && got == want }) {
		return
	}
	c.shot("failed")
	c.t.Errorf("after %s focus is on %q, want %q; problems: %q", after, got, want, c.problems())
}

func (c *chromium) audit(axePath, what string) {
	c.t.Helper()
	source, err := os.ReadFile(axePath)
	if err != nil {
		c.t.Fatalf("reading %s: %v", axePath, err)
	}
	var loaded bool
	if err := c.eval(string(source)+`; typeof axe === "object"`, &loaded); err != nil || !loaded {
		c.t.Fatalf("loading axe-core from %s: loaded %v, err %v", axePath, loaded, err)
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		Exception *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	script := `axe.run(document, {runOnly: {type: "tag", values: ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa", "best-practice"]}})
		.then((res) => res.violations.flatMap((v) => v.nodes.filter((n) => JSON.stringify(n.target).includes("kazari-review"))
			.map((n) => v.id + ": " + v.help + " at " + JSON.stringify(n.target) + " " + (n.failureSummary || ""))))`
	if err := c.call("Runtime.evaluate", map[string]any{"expression": script, "returnByValue": true, "awaitPromise": true}, &r); err != nil {
		c.t.Fatalf("auditing %s: %v", what, err)
	}
	if r.Exception != nil {
		c.t.Fatalf("auditing %s: %s", what, r.Exception.Text)
	}
	var violations []string
	if err := json.Unmarshal(r.Result.Value, &violations); err != nil {
		c.t.Fatalf("auditing %s: %v", what, err)
	}
	for _, v := range violations {
		c.t.Errorf("axe-core, %s: %s", what, v)
	}
	c.t.Logf("axe-core audited %s: %d violations in the layer", what, len(violations))
}

// at is the middle of what the script gives, an element or a range, scrolled
// into view; with a selector, the element it finds must be what is there.
func (c *chromium) at(what, script, selector string) (x, y float64) {
	c.t.Helper()
	var p struct {
		X, Y float64
		Hit  bool
	}
	hit := "true"
	if selector != "" {
		hit = `!!document.elementFromPoint(x, y) && document.elementFromPoint(x, y).closest(` + quote(selector) + `) === document.querySelector(` + quote(selector) + `)`
	}
	if err := c.eval(`(() => {
		const it = `+script+`;
		(it.scrollIntoView ? it : it.startContainer.parentElement).scrollIntoView({block: "center"});
		const b = it.getBoundingClientRect();
		const x = b.left + b.width / 2, y = b.top + b.height / 2;
		return {X: x, Y: y, Hit: `+hit+`};
	})()`, &p); err != nil || !p.Hit {
		c.shot("failed")
		c.t.Fatalf("finding %s: at %v,%v, hit %v, err %v", what, p.X, p.Y, p.Hit, err)
	}
	return p.X, p.Y
}

// mouse presses the left button at one point and lets it go at another, as
// many times in a row as clicks says: twice is a double click.
func (c *chromium) mouse(x, y, toX, toY float64, clicks int) {
	c.t.Helper()
	c.must("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": x, "y": y}, nil)
	for n := 1; n <= clicks; n++ {
		c.must("Input.dispatchMouseEvent", map[string]any{"type": "mousePressed", "x": x, "y": y, "button": "left", "buttons": 1, "clickCount": n}, nil)
		if toX != x || toY != y {
			c.must("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": (x + toX) / 2, "y": (y + toY) / 2, "button": "left", "buttons": 1}, nil)
			c.must("Input.dispatchMouseEvent", map[string]any{"type": "mouseMoved", "x": toX, "y": toY, "button": "left", "buttons": 1}, nil)
		}
		c.must("Input.dispatchMouseEvent", map[string]any{"type": "mouseReleased", "x": toX, "y": toY, "button": "left", "buttons": 0, "clickCount": n}, nil)
	}
}

// mouseClick clicks the middle of the element the selector finds, as a mouse does.
func (c *chromium) mouseClick(what, selector string, clicks int) {
	c.t.Helper()
	x, y := c.at(what, `document.querySelector(`+quote(selector)+`)`, selector)
	c.mouse(x, y, x, y, clicks)
}

// tap touches the middle of the element the selector finds, as a finger does.
func (c *chromium) tap(what, selector string) {
	c.t.Helper()
	x, y := c.at(what, `document.querySelector(`+quote(selector)+`)`, selector)
	c.must("Emulation.setTouchEmulationEnabled", map[string]any{"enabled": true, "maxTouchPoints": 1}, nil)
	c.must("Input.dispatchTouchEvent", map[string]any{"type": "touchStart", "touchPoints": []map[string]any{{"x": x, "y": y}}}, nil)
	c.must("Input.dispatchTouchEvent", map[string]any{"type": "touchEnd", "touchPoints": []map[string]any{}}, nil)
	c.must("Emulation.setTouchEmulationEnabled", map[string]any{"enabled": false}, nil)
}
