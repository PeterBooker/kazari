package account

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/PeterBooker/kazari/internal/artifact"
	"github.com/PeterBooker/kazari/internal/audit"
	"github.com/PeterBooker/kazari/internal/auth"
	"github.com/PeterBooker/kazari/internal/oauth"
	"github.com/PeterBooker/kazari/internal/passkey"
	"github.com/PeterBooker/kazari/internal/signin"
	"github.com/PeterBooker/kazari/internal/units"
	"github.com/PeterBooker/kazari/internal/user"
	"github.com/PeterBooker/kazari/internal/views"
)

// securityActions are the account events the page lists, theirs and an admin's alike: nobody is told by email, so this is where they show.
var securityActions = []string{
	signin.ActionSignIn, audit.PasswordSet, "recovery.", "passkey.", "key.", oauth.ActionGrant, oauth.ActionRevoke, audit.SessionRevoke,
	"invite.", audit.UserCreate, audit.UserUpdate,
}

const (
	securityEvents = 10
	maxOwnPages    = 50
)

type keyRow struct {
	user.APIKey
	Live  bool
	Admin bool // holds the admin scope: rotated on the admin API alone
}

type appRow struct {
	ID        int64
	Client    string
	ClientID  string
	Scopes    []string
	KeyPrefix string
	Refreshed time.Time
	Lapses    time.Time
}

type pageRow struct {
	Slug, Name, URL string
	Visibility      string
	UpdatedAt       time.Time
	OpenThreads     int
	Views           int64
}

// Scopes is nil until sent, when every box starts ticked.
type keyForm struct {
	Label, Slugs, Days string
	Scopes             []string
}

type accountPageData struct {
	base
	Flash string
	User  *user.User
	// AdminURL is "" when the dashboard is off.
	MCPURL, AdminURL string
	// Scopes: what the session may give a key.
	Scopes []scopeBox
	// KeySession is a sign-in with an API key, named by KeyPrefix, which bounds the keys issued from here.
	Local      bool
	KeySession bool
	KeyPrefix  string
	MinLength  int
	MaxKeyDays int // 0 = no limit, or one under a day
	// MaxKeyLife words the longest a key lives; "" = no limit.
	MaxKeyLife    string
	RecoveryCodes int
	// PasskeysOn shows the passkey section: Passkeys, Ceremony in its form, PasskeyName typed into it.
	PasskeysOn  bool
	Passkeys    []user.Passkey
	Ceremony    *passkey.Ceremony
	PasskeyName string
	// Confirm lets password-confirmed forms take a passkey instead; nil when none.
	Confirm *passkey.Ceremony
	SignIns []audit.Event
	Events  []audit.Event
	Keys    []keyRow // live
	OldKeys []keyRow // revoked or expired
	Apps    []appRow
	Pages   []pageRow
	// Comments: the pages have comments to show; OpenThreads counts them across the person's pages.
	Comments    bool
	OpenThreads int
	// ViewDays is the range of the pages' views, 0 without them; MyViews counts them across the person's pages.
	ViewDays int
	MyViews  views.Totals
	// Err names what is wrong with a field; Seconds is the wait for Err["current"] == "wait".
	Err     map[string]string
	Seconds int
	Key     keyForm
}

// disconnects reports whether a session opened with the API key sessionKey, "" for none,
// may disconnect a: such a session ends only an app its key approved, which revoking the
// key ends too.
func disconnects(sessionKey string, a appRow) bool {
	return sessionKey == "" || a.KeyPrefix == sessionKey
}

func (d accountPageData) MayDisconnect(a appRow) bool { return disconnects(d.KeyPrefix, a) }

// keptApps: the listed apps the session may not disconnect were approved with another key, with a sign-in, or both.
type keptApps struct{ ByKey, BySignIn bool }

func (d accountPageData) Kept() keptApps {
	var k keptApps
	for _, a := range d.Apps {
		switch {
		case disconnects(d.KeyPrefix, a):
		case a.KeyPrefix != "":
			k.ByKey = true
		default:
			k.BySignIn = true
		}
	}
	return k
}

func (s *server) accountPage(w http.ResponseWriter, r *http.Request, v visit) {
	d := accountPageData{Flash: s.sess.Flash(w, r)}
	s.renderAccount(w, r, http.StatusOK, v, d)
}

func (s *server) renderAccount(w http.ResponseWriter, r *http.Request, status int, v visit, d accountPageData) {
	ctx := r.Context()
	d.base = s.baseFor(v)
	d.User = v.user
	d.Local = s.o.LocalAccounts
	d.KeySession, d.KeyPrefix = v.sess.KeyPrefix != "", v.sess.KeyPrefix
	d.MinLength = s.d.Users.MinPasswordLength()
	d.MaxKeyDays = int(s.o.MaxKeyTTL / (24 * time.Hour))
	if s.o.MaxKeyTTL > 0 {
		d.MaxKeyLife = keyLife(s.o.MaxKeyTTL)
	}
	d.MCPURL, d.AdminURL = s.o.MCPURL, s.o.AdminURL
	d.Scopes = scopeBoxes(principal(r).Scopes, d.Key.Scopes)

	var err error
	if d.Local {
		acc, err := s.d.Users.Account(ctx, v.user.Handle)
		if err != nil {
			s.fail(w, r, "load account", err)
			return
		}
		d.RecoveryCodes = acc.RecoveryCodes
	}
	if d.Local && s.d.Passkeys != nil {
		d.PasskeysOn = true
		if d.Passkeys, err = s.d.Users.Passkeys(ctx, v.user.Handle); err != nil {
			s.fail(w, r, "list passkeys", err)
			return
		}
		if len(d.Passkeys) < user.MaxPasskeys {
			c, err := s.d.Passkeys.Registration(ctx, v.user)
			if err != nil {
				s.fail(w, r, "begin passkey registration", err)
				return
			}
			d.Ceremony = &c
		}
		c, ok, err := s.d.Passkeys.Confirmation(ctx, v.user)
		if err != nil {
			s.fail(w, r, "begin passkey confirmation", err)
			return
		}
		if ok {
			d.Confirm = &c
		}
	}
	keys, err := s.keys(ctx, v.user.Handle)
	if err != nil {
		s.fail(w, r, "list keys", err)
		return
	}
	for _, k := range keys {
		if k.Live {
			d.Keys = append(d.Keys, k)
		} else {
			d.OldKeys = append(d.OldKeys, k)
		}
	}
	if d.Apps, err = s.apps(ctx, v.user.Handle); err != nil {
		s.fail(w, r, "list grants", err)
		return
	}
	if s.d.Audit != nil {
		signIns, err := s.d.Audit.List(ctx, audit.Query{Subject: v.user.Handle, Actions: []string{signin.ActionSignIn}, Limit: 2})
		if err != nil {
			s.fail(w, r, "list sign-ins", err)
			return
		}
		events, err := s.d.Audit.List(ctx, audit.Query{Subject: v.user.Handle, Actions: securityActions, Limit: securityEvents})
		if err != nil {
			s.fail(w, r, "list events", err)
			return
		}
		d.SignIns, d.Events = signIns.Events, events.Events
	}
	if s.d.Artifacts != nil {
		page, err := s.d.Artifacts.List(ctx, artifact.Actor{Handle: v.user.Handle},
			artifact.ListQuery{Owner: v.user.Handle, Limit: maxOwnPages})
		if err != nil {
			s.fail(w, r, "list pages", err)
			return
		}
		counts, err := s.openThreads(ctx, principal(r), page.Items)
		if err != nil {
			s.fail(w, r, "count comments", err)
			return
		}
		d.Comments = counts != nil
		sums, mine, err := s.pageSums(ctx, artifact.ActorOf(principal(r)), page.Items)
		if err != nil {
			s.fail(w, r, "count views", err)
			return
		}
		if mine != nil {
			d.ViewDays, d.MyViews = s.d.Views.DefaultRange(), *mine
		}
		for _, a := range page.Items {
			vis := string(a.Visibility)
			if a.UnpublishedAt != nil {
				vis = string(artifact.Unpublished)
			}
			d.Pages = append(d.Pages, pageRow{Slug: a.Slug, Name: a.Name, URL: s.d.Links.ArtifactURL(a.Slug), Visibility: vis, UpdatedAt: a.UpdatedAt,
				OpenThreads: counts[a.Slug], Views: sums[a.Slug].Views})
			d.OpenThreads += counts[a.Slug]
		}
	}
	s.render(w, r, status, "account", d)
}

func (s *server) keys(ctx context.Context, handle string) ([]keyRow, error) {
	keys, err := s.d.Users.ListKeys(ctx, handle)
	if err != nil {
		return nil, err
	}
	now := s.now()
	rows := make([]keyRow, 0, len(keys))
	for _, k := range keys {
		rows = append(rows, keyRow{
			APIKey: k,
			Live:   k.RevokedAt == nil && (k.ExpiresAt == nil || now.Before(*k.ExpiresAt)),
			Admin:  slices.Contains(k.Scopes, auth.ScopeAdmin),
		})
	}
	return rows, nil
}

func (s *server) apps(ctx context.Context, handle string) ([]appRow, error) {
	grants, err := s.d.Grants.ListGrants(ctx, handle)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	rows := make([]appRow, 0, len(grants))
	for _, g := range grants {
		name, ok := names[g.ClientID]
		if !ok {
			// A client that is gone leaves its id to show; any other
			// failure is not a reason to show an app under the wrong name.
			c, err := s.d.Grants.GetClient(ctx, g.ClientID)
			switch {
			case err == nil:
				name = c.Name
			case !errors.Is(err, oauth.ErrNotFound):
				return nil, err
			}
			names[g.ClientID] = name
		}
		rows = append(rows, appRow{
			ID: g.FamilyID, Client: name, ClientID: g.ClientID, Scopes: g.Scopes, KeyPrefix: g.KeyPrefix,
			Refreshed: g.CreatedAt, Lapses: g.ExpiresAt,
		})
	}
	return rows, nil
}

// changePassword requires confirmation and ends the person's sessions in other browsers.
func (s *server) changePassword(w http.ResponseWriter, r *http.Request, v visit) {
	f := r.PostForm
	refuse := func(status int, d accountPageData) { s.renderAccount(w, r, status, v, d) }
	if f.Get("new") != f.Get("confirm") {
		refuse(http.StatusUnprocessableEntity, accountPageData{Err: map[string]string{"confirm": "mismatch"}})
		return
	}
	if s.refused(w, r, v, "current", accountPageData{}) {
		return
	}
	err := s.d.Users.ChangePasswordConfirmed(r.Context(), v.user.Handle, f.Get("new"), v.sess.SessionID)
	switch {
	case errors.Is(err, user.ErrWeakPassword):
		refuse(http.StatusUnprocessableEntity, accountPageData{Err: map[string]string{"new": "weak"}})
		return
	case errors.Is(err, user.ErrBusy):
		s.busy(w, r)
		return
	case err != nil:
		s.fail(w, r, "change password", err)
		return
	}
	s.done(w, r, "password-changed")
}

func (s *server) endSessions(w http.ResponseWriter, r *http.Request, v visit) {
	if err := s.d.Grants.EndSessions(r.Context(), v.user.Handle, v.sess.SessionID); err != nil {
		s.fail(w, r, "end sessions", err)
		return
	}
	s.done(w, r, "sessions-ended")
}

type confirmPage struct {
	base
	Kind string // "key" or "app"
	Key  *keyRow
	// Own is the key this session was opened with: revoking it signs out.
	Own bool
	// Issued are the live keys issued with Key; Apps those approved with it. Both end with it.
	Issued []keyRow
	Apps   []appRow
	App    *appRow
	Err    string
	// Local and PasskeysOn are accountPageData's, for the ways to sign in a refusal names.
	Local, PasskeysOn bool
}

// ownApp: another person's grant, like a missing one, is not found.
func (s *server) ownApp(w http.ResponseWriter, r *http.Request, v visit) (*appRow, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.message(w, r, http.StatusNotFound, "not-found")
		return nil, false
	}
	apps, err := s.apps(r.Context(), v.user.Handle)
	if err != nil {
		s.fail(w, r, "list grants", err)
		return nil, false
	}
	for i := range apps {
		if apps[i].ID != id {
			continue
		}
		if !disconnects(v.sess.KeyPrefix, apps[i]) {
			s.render(w, r, http.StatusForbidden, "confirm", confirmPage{base: s.baseFor(v), Kind: "app", App: &apps[i], Err: "key-session",
				Local: s.o.LocalAccounts, PasskeysOn: s.o.LocalAccounts && s.d.Passkeys != nil})
			return nil, false
		}
		return &apps[i], true
	}
	s.message(w, r, http.StatusNotFound, "not-found")
	return nil, false
}

func (s *server) revokeAppPage(w http.ResponseWriter, r *http.Request, v visit) {
	app, ok := s.ownApp(w, r, v)
	if !ok {
		return
	}
	s.render(w, r, http.StatusOK, "confirm", confirmPage{base: s.baseFor(v), Kind: "app", App: app})
}

func (s *server) revokeApp(w http.ResponseWriter, r *http.Request, v visit) {
	app, ok := s.ownApp(w, r, v)
	if !ok {
		return
	}
	if err := s.d.Grants.RevokeGrant(r.Context(), app.ID); err != nil && !errors.Is(err, oauth.ErrNotFound) {
		s.fail(w, r, "revoke grant", err)
		return
	}
	s.done(w, r, "app-revoked")
}

func keyLife(d time.Duration) string {
	count := func(n time.Duration, unit string) string {
		if n == 1 {
			return "1 " + unit
		}
		return strconv.FormatInt(int64(n), 10) + " " + unit + "s"
	}
	switch {
	case d%(24*time.Hour) == 0:
		return count(d/(24*time.Hour), "day")
	case d%time.Hour == 0:
		return count(d/time.Hour, "hour")
	case d%time.Minute == 0:
		return count(d/time.Minute, "minute")
	}
	return units.Duration(d).String()
}
