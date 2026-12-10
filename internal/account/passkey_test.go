package account_test

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/PeterBooker/kazari/internal/account"
	"github.com/PeterBooker/kazari/internal/passkey/passkeytest"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/user"
)

var (
	passkeyOptions = regexp.MustCompile(`data-passkey="(create|get)" data-passkey-options="([^"]+)"`)
	passkeyToken   = regexp.MustCompile(`name="passkey_token" value="([^"]+)"`)
	removeAction   = regexp.MustCompile(`action="(/account/passkeys/[0-9]+/remove)"`)
)

func ceremony(t *testing.T, body, kind string) (options, token string) {
	t.Helper()
	o, tok := passkeyOptions.FindStringSubmatch(body), passkeyToken.FindStringSubmatch(body)
	if o == nil || tok == nil || o[1] != kind {
		t.Fatalf("the page has no %s passkey form:\n%s", kind, body)
	}
	return html.UnescapeString(o[2]), html.UnescapeString(tok[1])
}

func (b *browser) addPasskey(a *passkeytest.Authenticator, current, name string) (*http.Response, string) {
	b.e.t.Helper()
	body := b.page()
	options, token := ceremony(b.e.t, body, "create")
	answer, err := a.Create(options, b.e.apex.URL)
	if err != nil {
		b.e.t.Fatal(err)
	}
	return b.post("/account/passkeys", url.Values{
		"form_token": {formToken.FindStringSubmatch(body)[1]}, "passkey_token": {token}, "passkey": {answer},
		"current": {current}, "name": {name},
	})
}

func (b *browser) signInWithPasskey(a *passkeytest.Authenticator) {
	b.e.t.Helper()
	t := b.e.t
	resp, _ := b.get("/account/")
	resp, body := b.getURL(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sign-in page: status %d", resp.StatusCode)
	}
	options, token := ceremony(t, body, "get")
	answer, err := a.Get(options, b.e.mcp.URL)
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.Parse(resp.Request.URL.String())
	form := url.Values{"host": {signin.HostAccount}, "path": {"/account/"}, "nonce": {q.Query().Get("nonce")},
		"passkey_token": {token}, "passkey": {answer}}
	resp, body = b.postFrom(b.e.mcp.URL, b.e.mcp.URL+signin.PathSignIn, form)
	if resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), b.e.apex.URL+account.CallbackPath+"?code=") {
		t.Fatalf("passkey sign-in: status %d to %q: %s", resp.StatusCode, resp.Header.Get("Location"), body)
	}
	if resp, _ = b.getURL(resp.Header.Get("Location")); resp.StatusCode != http.StatusFound {
		t.Fatalf("callback: status %d", resp.StatusCode)
	}
}

func TestAddPasskeyAndSignIn(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.person("ana", user.RoleMember)
	b := e.browser()
	b.signIn("ana", password)
	body := b.page()
	for _, want := range []string{"You have added no passkey.", `data-passkey="create"`, `action="/account/passkeys"`, "data-passkey-nojs"} {
		if !strings.Contains(body, want) {
			t.Errorf("the account page lacks %q", want)
		}
	}

	var a passkeytest.Authenticator
	resp, body := b.addPasskey(&a, "not the password", "Laptop")
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "No passkey was added.") {
		t.Fatalf("wrong password: status %d: %s", resp.StatusCode, body)
	}
	if got := focus(body); alert(body, "No passkey was added") == "" || !strings.Contains(got, `id="passkey-current"`) {
		t.Errorf("wrong password: the page focuses %q, want an alert that no passkey was added and the focus on the password", got)
	}
	// The form is hidden until the theme's script shows it, and a browser that looks first focuses nothing in it.
	if form := regexp.MustCompile(`<form[^>]*data-passkey="create"[^>]*>`).FindString(body); form == "" || strings.Contains(form, " hidden") {
		t.Errorf("wrong password: the passkey form is %q, want it shown, so its password field can take the focus", form)
	}
	if keys, _ := e.users.Passkeys(context.Background(), "ana"); len(keys) != 0 {
		t.Fatalf("a wrong password added %d passkeys", len(keys))
	}

	a = passkeytest.Authenticator{}
	resp, body = b.addPasskey(&a, password, "Laptop")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add passkey: status %d: %s", resp.StatusCode, body)
	}
	body = b.page()
	for _, want := range []string{"The passkey is added.", "<td data-label=\"Passkey\">Laptop</td>", "Passkey Laptop added"} {
		if !strings.Contains(body, want) {
			t.Errorf("the account page after adding lacks %q", want)
		}
	}

	other := e.browser()
	other.signInWithPasskey(&a)
	if body := other.page(); !strings.Contains(body, "Signed in with a passkey") {
		t.Errorf("the account page does not show the passkey sign-in: %s", body)
	}

	m := removeAction.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no remove form")
	}
	resp, _ = b.post(m[1], url.Values{"form_token": {b.token()}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("remove: status %d", resp.StatusCode)
	}
	if body := b.page(); !strings.Contains(body, "You have added no passkey.") || !strings.Contains(body, "Passkey Laptop removed") {
		t.Errorf("the account page after removing: %s", body)
	}
}

func TestAddPasskeyRefusals(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.person("ana", user.RoleMember)
	e.person("ben", user.RoleMember)
	b := e.browser()
	b.signIn("ana", password)

	body := b.page()
	options, token := ceremony(t, body, "create")
	var a passkeytest.Authenticator
	answer, _ := a.Create(options, "https://q3-report.art.test")
	resp, body := b.post("/account/passkeys", url.Values{"form_token": {b.token()}, "passkey_token": {token}, "passkey": {answer}, "current": {password}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "was not accepted") {
		t.Errorf("passkey made elsewhere: status %d: %s", resp.StatusCode, body)
	}
	if got, want := focus(body), alert(body, "No passkey was added"); got == "" || got != want {
		t.Errorf("passkey made elsewhere: the page focuses %q, want the alert %q", got, want)
	}

	body = b.page()
	options, token = ceremony(t, body, "create")
	answer, _ = (&passkeytest.Authenticator{}).Create(options, e.apex.URL)
	ben := e.browser()
	ben.signIn("ben", password)
	resp, body = ben.post("/account/passkeys", url.Values{"form_token": {ben.token()}, "passkey_token": {token}, "passkey": {answer}, "current": {password}})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "This page was open too long") {
		t.Errorf("another person's ceremony: status %d: %s", resp.StatusCode, body)
	}
	if got, want := focus(body), alert(body, "No passkey was added"); got == "" || got != want {
		t.Errorf("another person's ceremony: the page focuses %q, want the alert %q", got, want)
	}

	var held passkeytest.Authenticator
	if resp, _ := b.addPasskey(&held, password, ""); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add: status %d", resp.StatusCode)
	}
	m := removeAction.FindStringSubmatch(b.page())
	if resp, _ := ben.post(m[1], url.Values{"form_token": {ben.token()}}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("removing another person's passkey: status %d", resp.StatusCode)
	}
}

func TestNoPasskeysWithoutBuiltInAccounts(t *testing.T) {
	e := newEnv(t, envOptions{noLocal: true})
	u, err := e.users.CreateUser(asAdmin, user.CreateUserRequest{Handle: "ana"})
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := e.users.IssueKey(asAdmin, user.IssueKeyRequest{Handle: u.Handle})
	if err != nil {
		t.Fatal(err)
	}
	b := e.browser()
	b.signIn("ana", secret)
	if body := b.page(); strings.Contains(body, "Passkeys") || strings.Contains(body, "data-passkey") {
		t.Error("the account page offers passkeys without built-in accounts")
	}
	if resp, _ := b.post("/account/passkeys", url.Values{"form_token": {b.token()}}); resp.StatusCode != http.StatusNotFound {
		t.Errorf("POST /account/passkeys: status %d", resp.StatusCode)
	}
}

var (
	confirmOptions = regexp.MustCompile(`data-passkey-confirm="([^"]+)"`)
	confirmToken   = regexp.MustCompile(`name="confirm_token" value="([^"]+)"`)
)

func (b *browser) confirmation(a *passkeytest.Authenticator) url.Values {
	b.e.t.Helper()
	body := b.page()
	o, tok := confirmOptions.FindStringSubmatch(body), confirmToken.FindStringSubmatch(body)
	if o == nil || tok == nil {
		b.e.t.Fatalf("the account page offers no passkey confirmation:\n%s", body)
	}
	answer, err := a.Get(html.UnescapeString(o[1]), b.e.apex.URL)
	if err != nil {
		b.e.t.Fatal(err)
	}
	return url.Values{"form_token": {formToken.FindStringSubmatch(body)[1]},
		"confirm_token": {html.UnescapeString(tok[1])}, "confirm_passkey": {answer}}
}

func TestConfirmWithPasskey(t *testing.T) {
	e := newEnv(t, envOptions{})
	e.person("ana", user.RoleMember)
	e.person("ben", user.RoleMember)
	b := e.browser()
	b.signIn("ana", password)
	if body := b.page(); strings.Contains(body, "data-passkey-confirm") || !strings.Contains(body, `id="current" name="current" type="password" autocomplete="current-password" required`) {
		t.Fatal("without a passkey the page offers one to confirm, or the password is optional")
	}
	var a passkeytest.Authenticator
	if resp, body := b.addPasskey(&a, password, "Laptop"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add passkey: status %d: %s", resp.StatusCode, body)
	}
	body := b.page()
	if n := strings.Count(body, "data-passkey-confirm="); n != 3 {
		t.Errorf("%d forms offer a passkey to confirm, want 3", n)
	}
	if strings.Contains(body, `id="current" name="current" type="password" autocomplete="current-password" required`) {
		t.Error("the password stays required beside a passkey")
	}

	resp, body := b.post("/account/recovery-codes", b.confirmation(&a))
	if resp.StatusCode != http.StatusOK || len(recoveryCode.FindAllString(body, -1)) != user.RecoveryCodeCount {
		t.Fatalf("codes confirmed with a passkey: status %d: %s", resp.StatusCode, body)
	}

	f := b.confirmation(&a)
	options, token := ceremony(t, b.page(), "create")
	var phone passkeytest.Authenticator
	answer, _ := phone.Create(options, e.apex.URL)
	f.Set("passkey_token", token)
	f.Set("passkey", answer)
	f.Set("name", "Phone")
	if resp, body := b.post("/account/passkeys", f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("second passkey confirmed with the first: status %d: %s", resp.StatusCode, body)
	}

	const next = "another long password"
	f = b.confirmation(&phone)
	f.Set("new", next)
	f.Set("confirm", next)
	if resp, body := b.post("/account/password", f); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("password confirmed with a passkey: status %d: %s", resp.StatusCode, body)
	}
	if _, err := e.users.CheckPassword(context.Background(), "ana", next); err != nil {
		t.Errorf("the new password: %v", err)
	}

	// Refusals: nothing to confirm with, another person's passkey, an
	// answer sent twice.
	resp, body = b.post("/account/recovery-codes", url.Values{"form_token": {b.token()}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Enter your current password, or confirm with a passkey. No codes were made.") {
		t.Errorf("no password and no passkey: status %d: %s", resp.StatusCode, body)
	}
	ben := e.browser()
	ben.signIn("ben", password)
	var bens passkeytest.Authenticator
	if resp, _ := ben.addPasskey(&bens, password, ""); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("ben's passkey: status %d", resp.StatusCode)
	}
	f = b.confirmation(&a)
	body = b.page()
	challenge := passkeytest.Challenge(html.UnescapeString(confirmOptions.FindStringSubmatch(body)[1]))
	forged, _ := bens.Sign(bens.Passkeys[0], challenge, e.apex.URL)
	f.Set("confirm_token", html.UnescapeString(confirmToken.FindStringSubmatch(body)[1]))
	f.Set("confirm_passkey", forged)
	resp, body = b.post("/account/recovery-codes", f)
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "That passkey was not accepted. No codes were made.") {
		t.Errorf("another person's passkey: status %d: %s", resp.StatusCode, body)
	}
	f = b.confirmation(&a)
	if resp, _ := b.post("/account/recovery-codes", f); resp.StatusCode != http.StatusOK {
		t.Fatalf("codes: status %d", resp.StatusCode)
	}
	f.Set("form_token", b.token())
	f.Set("once", b.once)
	resp, body = b.post("/account/recovery-codes", f)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "This page was open too long. No codes were made. Confirm again.") {
		t.Errorf("confirmation sent twice: status %d: %s", resp.StatusCode, body)
	}
}
