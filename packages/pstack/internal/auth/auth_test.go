package auth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jsonx"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/omap"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/sso"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/store"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/testfacts"
)

func open(t *testing.T) *Auth {
	t.Helper()
	s, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return New(s)
}

func usernames(t *testing.T, a *Auth) []string {
	t.Helper()
	users, err := a.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, u := range users {
		out = append(out, u.Username)
	}
	return out
}

// Port of the two direct-Auth tests in test/stack.test.ts.
func TestAuth(t *testing.T) {
	t.Run("PSTACK_ADMIN_USER env bootstraps the first admin, and only the first", func(t *testing.T) {
		// negative control: drop the `n > 0` guard in Bootstrap → mallory is created
		a := open(t)
		u, err := a.Bootstrap("sami", "correct-horse")
		if err != nil || u == nil {
			t.Fatalf("first bootstrap: %v %v", u, err)
		}
		// Inert once accounts exist — a leaked compose file carrying the env pair cannot mint admins.
		u, err = a.Bootstrap("mallory", "evil-password")
		if err != nil || u != nil {
			t.Fatalf("second bootstrap: %v %v", u, err)
		}
		if got := usernames(t, a); strings.Join(got, ",") != "sami" {
			t.Fatalf("users %v", got)
		}
	})

	t.Run("the last user cannot be deleted", func(t *testing.T) {
		// negative control: change `n <= 1` to `n < 1` → the first DeleteUser succeeds
		// An instance with accounts and no way to log in is only recoverable by editing the database
		// over SSH, and nothing in the UI can explain that state.
		a := open(t)
		u, err := a.CreateUser("sami", "correct-horse", CreateOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.DeleteUser(u.ID); !IsError(err) {
			t.Fatalf("deleting the last user: %v", err)
		}
		if _, err := a.CreateUser("backup", "another-pass", CreateOpts{}); err != nil {
			t.Fatal(err)
		}
		if ok, err := a.DeleteUser(u.ID); !ok || err != nil {
			t.Fatalf("delete: %v %v", ok, err)
		}
		if got := usernames(t, a); strings.Join(got, ",") != "backup" {
			t.Fatalf("users %v", got)
		}
	})

	t.Run("createUser validates, refuses duplicates with the exact message, and login is one error for both halves", func(t *testing.T) {
		// negative control: change the username regex to allow uppercase → the "Sami" case passes
		a := open(t)
		if _, err := a.CreateUser("Sami", "correct-horse", CreateOpts{}); err == nil || err.Error() != "username must match /^[a-z0-9][a-z0-9._-]{1,31}$/ — lowercase, 2–32 chars, letters/digits/._-" {
			t.Fatalf("username: %v", err)
		}
		if _, err := a.CreateUser("sami", "short", CreateOpts{}); err == nil || err.Error() != "password must be at least 8 characters" {
			t.Fatalf("password: %v", err)
		}
		u, err := a.CreateUser("sami", "correct-horse", CreateOpts{Email: "sami@example.com"})
		if err != nil {
			t.Fatal(err)
		}
		if u.Role != "admin" || u.Email == nil || *u.Email != "sami@example.com" {
			t.Fatalf("row %+v", u)
		}
		if _, err := a.CreateUser("sami", "correct-horse", CreateOpts{}); err == nil || err.Error() != `user "sami" already exists` {
			t.Fatalf("duplicate: %v", err)
		}
		if _, _, err := a.Login("sami", "wrong-password"); err == nil || err.Error() != "invalid username or password" {
			t.Fatalf("wrong password: %v", err)
		}
		if _, _, err := a.Login("nobody", "correct-horse"); err == nil || err.Error() != "invalid username or password" {
			t.Fatalf("wrong user: %v", err)
		}
		session, got, err := a.Login("sami", "correct-horse")
		if err != nil || got.ID != u.ID || !strings.HasPrefix(session, "pstack_ses_") || len(session) != len("pstack_ses_")+64 {
			t.Fatalf("login: %q %+v %v", session, got, err)
		}
		su, _ := a.SessionUser(session)
		if su == nil || su.ID != u.ID {
			t.Fatalf("session user %+v", su)
		}
		// The JSON shape: email is null-not-absent for a local account.
		local, _ := a.CreateUser("local", "correct-horse", CreateOpts{})
		if b := string(jsonx.Must(local)); !strings.Contains(b, `"email":null`) || !strings.HasPrefix(b, `{"id":`) {
			t.Fatalf("json %s", b)
		}
	})

	t.Run("setPassword revokes every session and token in the same transaction", func(t *testing.T) {
		// negative control: drop the DELETE FROM sessions → the old session still resolves
		a := open(t)
		u, _ := a.CreateUser("sami", "correct-horse", CreateOpts{})
		session, _, _ := a.Login("sami", "correct-horse")
		token, id, err := a.CreateToken(u.ID, " ci-deploy ")
		if err != nil || !strings.HasPrefix(token, "pstack_pat_") {
			t.Fatalf("token %q %v", token, err)
		}
		if tu, _ := a.TokenUser(token); tu == nil || tu.ID != u.ID {
			t.Fatal("token did not resolve")
		}
		list, _ := a.ListTokens(u.ID)
		if len(list) != 1 || list[0].ID != id || list[0].Name != "ci-deploy" || list[0].LastUsedAt == nil {
			t.Fatalf("tokens %+v", list)
		}
		if ok, err := a.SetPassword(u.ID, "new-password-1"); !ok || err != nil {
			t.Fatalf("setPassword %v %v", ok, err)
		}
		if su, _ := a.SessionUser(session); su != nil {
			t.Fatal("session survived a password change")
		}
		if tu, _ := a.TokenUser(token); tu != nil {
			t.Fatal("token survived a password change")
		}
		if _, _, err := a.Login("sami", "new-password-1"); err != nil {
			t.Fatal(err)
		}
		if ok, _ := a.SetPassword(999, "new-password-1"); ok {
			t.Fatal("unknown user changed")
		}
		if _, _, err := a.CreateToken(u.ID, "  "); err == nil || err.Error() != "a token needs a name — it is the only handle left later" {
			t.Fatalf("empty name: %v", err)
		}
	})

	t.Run("sso providers: empty secret keeps the stored one PER KEY, first save refuses it, read re-validates", func(t *testing.T) {
		// negative control: drop the `secret == ""` refusal in SetSsoProvider → the first save with no secret succeeds
		a := open(t)
		cfg, _ := sso.ParseConfig(mustParse(t, `{"mode":"oauth2","provider":"github","clientId":"cid"}`))
		if err := a.SetSsoProvider("work", cfg, ""); err == nil || err.Error() != "clientSecret is required" {
			t.Fatalf("first save: %v", err)
		}
		if err := a.SetSsoProvider("work", cfg, "shh"); err != nil {
			t.Fatal(err)
		}
		if err := a.SetSsoProvider("work", cfg, ""); err != nil {
			t.Fatal(err)
		}
		row, err := a.SsoProvider("work")
		if err != nil || row == nil || row.Key != "work" || row.ClientSecret != "shh" || row.Config.Label != "GitHub" {
			t.Fatalf("read: %+v %v", row, err)
		}
		// An empty secret keeps THAT key's secret — a second provider's first save still refuses,
		// and saving it never leaks the first one's secret across.
		cfg2, _ := sso.ParseConfig(mustParse(t, `{"mode":"oauth2","provider":"gitlab","clientId":"cid2"}`))
		if err := a.SetSsoProvider("acme", cfg2, ""); err == nil || err.Error() != "clientSecret is required" {
			t.Fatalf("second provider first save: %v", err)
		}
		if err := a.SetSsoProvider("acme", cfg2, "sst"); err != nil {
			t.Fatal(err)
		}
		list, err := a.ListSsoProviders()
		if err != nil || len(list) != 2 || list[0].Key != "acme" || list[1].Key != "work" || list[0].ClientSecret != "sst" || list[1].ClientSecret != "shh" {
			t.Fatalf("list: %+v %v", list, err)
		}
		// The key is a slug, refused before anything is written.
		if err := a.SetSsoProvider("Not A Slug", cfg, "x"); err == nil || !strings.Contains(err.Error(), "provider key must match") {
			t.Fatalf("bad key: %v", err)
		}
		// The stored JSON is the full normalised shape in the TypeScript's key order.
		var raw string
		a.store.DB.QueryRow("SELECT config FROM sso_providers WHERE key = 'work'").Scan(&raw)
		// `defaultRole` is EMPTY because this config named none: the row stores inherit, and the host
		// default is read when an account is provisioned. See TestSsoDefaultRoleIsLeastPrivilege.
		if !strings.HasPrefix(raw, `{"mode":"oauth2","enabled":true,"clientId":"cid","allowedEmailDomains":[],"allowedUsernames":[],"requiredGroups":[],"defaultRole":"","label":"GitHub","discoveryUrl":"","provider":"github",`) {
			t.Fatalf("stored %s", raw)
		}
		// A hand-edited row that no longer validates reads as "no provider" — and is skipped by the
		// list rather than handed out as a half-shape.
		a.store.DB.Exec("UPDATE sso_providers SET config = '{\"mode\":\"saml\"}' WHERE key = 'work'")
		if row, err := a.SsoProvider("work"); row != nil || err != nil {
			t.Fatalf("invalid row: %+v %v", row, err)
		}
		if list, _ := a.ListSsoProviders(); len(list) != 1 || list[0].Key != "acme" {
			t.Fatalf("list with an invalid row: %+v", list)
		}
		// Delete is per key.
		if ok, _ := a.DeleteSsoProvider("work"); !ok {
			t.Fatal("delete")
		}
		if ok, _ := a.DeleteSsoProvider("work"); ok {
			t.Fatal("deleted twice")
		}
		if row, _ := a.SsoProvider("work"); row != nil {
			t.Fatal("deleted row still read")
		}
		if list, _ := a.ListSsoProviders(); len(list) != 1 || list[0].Key != "acme" {
			t.Fatalf("acme should survive work's delete: %+v", list)
		}
	})
}

func mustParse(t *testing.T, s string) any {
	t.Helper()
	v, err := omap.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// ── provisioning: port of test/sso.test.ts 'sso: provisioning' ───────────────────────────────────

func identity(over func(*sso.Identity)) *sso.Identity {
	// Groups is non-nil the way MapClaims builds it — empty means "nothing asked", never "no groups".
	id := &sso.Identity{Subject: "s-1", Username: "Octo Cat", Email: "octo@example.com", Name: "The Octocat", EmailVerified: jsonx.Bool(true), Groups: []string{}}
	if over != nil {
		over(id)
	}
	return id
}

func TestProvisioning(t *testing.T) {
	t.Run("first login creates, second login finds the same user, a changed email does not duplicate", func(t *testing.T) {
		// negative control: skip the sso_links lookup → the second login is 'created' and a second row appears
		a := open(t)
		first, err := a.SsoSignIn("github", identity(nil), SsoSignInOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if first.How != Created || first.User.Username != "octo-cat" || *first.User.Email != "octo@example.com" {
			t.Fatalf("first %+v", first)
		}
		second, _ := a.SsoSignIn("github", identity(nil), SsoSignInOpts{})
		if second.How != Linked || second.User.ID != first.User.ID || second.Session == first.Session {
			t.Fatalf("second %+v", second)
		}
		// The person changed their address upstream. Same subject ⇒ same account, with the new email.
		third, _ := a.SsoSignIn("github", identity(func(i *sso.Identity) { i.Email = "new@example.com" }), SsoSignInOpts{})
		if third.How != Linked || third.User.ID != first.User.ID || *third.User.Email != "new@example.com" {
			t.Fatalf("third %+v", third)
		}
		if len(usernames(t, a)) != 1 {
			t.Fatal("duplicated")
		}
		// A different subject at the same provider is a different person, even at the same address.
		other, _ := a.SsoSignIn("github", identity(func(i *sso.Identity) { i.Subject = "s-2"; i.Email = "new@example.com" }), SsoSignInOpts{})
		if other.How != Created || other.User.ID == first.User.ID {
			t.Fatalf("other %+v", other)
		}
		// The username was taken, so it was suffixed rather than linked to whoever holds it.
		if other.User.Username != "octo-cat-2" {
			t.Fatalf("username %q", other.User.Username)
		}
		if len(usernames(t, a)) != 2 {
			t.Fatal("count")
		}
		links, _ := a.SsoLinks(first.User.ID)
		if len(links) != 1 || links[0].ProviderKey != "github" || links[0].Subject != "s-1" || links[0].LastLoginAt == nil {
			t.Fatalf("links %+v", links)
		}
	})

	t.Run("an existing local account is adopted only on a VERIFIED email", func(t *testing.T) {
		// negative control: accept EmailVerified == nil in the adoption branch → the unverified login adopts alice
		a := open(t)
		local, _ := a.CreateUser("alice", "password123", CreateOpts{Email: "alice@example.com"})
		// The provider never said the address was verified: adopting here would be account takeover.
		unverified, err := a.SsoSignIn("okta", identity(func(i *sso.Identity) { i.Subject = "x1"; i.Email = "alice@example.com"; i.EmailVerified = nil }), SsoSignInOpts{})
		if err != nil || unverified.How != Created || unverified.User.ID == local.ID {
			t.Fatalf("unverified %+v %v", unverified, err)
		}
		verified, _ := a.SsoSignIn("okta", identity(func(i *sso.Identity) { i.Subject = "x2"; i.Email = "alice@example.com" }), SsoSignInOpts{})
		if verified.How != Created { // two accounts now share the address ⇒ ambiguous, so no adoption
			t.Fatalf("ambiguous %+v", verified)
		}

		clean := open(t)
		bob, _ := clean.CreateUser("bob", "password123", CreateOpts{Email: "bob@example.com"})
		adopted, _ := clean.SsoSignIn("okta", identity(func(i *sso.Identity) { i.Subject = "y1"; i.Email = "bob@example.com" }), SsoSignInOpts{})
		if adopted.How != Adopted || adopted.User.ID != bob.ID || len(usernames(t, clean)) != 1 {
			t.Fatalf("adopted %+v", adopted)
		}
		// And it is a link from then on — the email is no longer consulted.
		again, _ := clean.SsoSignIn("okta", identity(func(i *sso.Identity) { i.Subject = "y1"; i.Email = "moved@example.com" }), SsoSignInOpts{})
		if again.How != Linked {
			t.Fatalf("again %+v", again)
		}
	})

	t.Run("the email allow-list refuses before anything is created", func(t *testing.T) {
		// negative control: move the EmailAllowed check after provisioning → a user row exists
		a := open(t)
		_, err := a.SsoSignIn("okta", identity(func(i *sso.Identity) { i.Email = "x@outside.test" }), SsoSignInOpts{AllowedEmailDomains: []string{"example.com"}})
		if !sso.IsError(err) || !strings.Contains(err.Error(), "not in an allowed email domain") {
			t.Fatalf("outside: %v", err)
		}
		// And a provider that returned no address at all is refused too, not waved through.
		_, err = a.SsoSignIn("okta", identity(func(i *sso.Identity) { i.Email = "" }), SsoSignInOpts{AllowedEmailDomains: []string{"example.com"}})
		if !sso.IsError(err) || !strings.Contains(err.Error(), "no email address") {
			t.Fatalf("no email: %v", err)
		}
		if len(usernames(t, a)) != 0 {
			t.Fatal("something was created")
		}
	})

	t.Run("the username allow-list refuses before anything is created, and fails closed on no username", func(t *testing.T) {
		// negative control: drop the UsernameAllowed gate in SsoSignIn → "mallory" is created
		a := open(t)
		_, err := a.SsoSignIn("github", identity(func(i *sso.Identity) { i.Username = "mallory" }), SsoSignInOpts{AllowedUsernames: []string{"octo*"}})
		if !sso.IsError(err) || !strings.Contains(err.Error(), "mallory is not an allowed username") {
			t.Fatalf("outside: %v", err)
		}
		// A provider that supplies no username at all is refused too — the same direction the email
		// list fails in, and the message says which half is missing.
		_, err = a.SsoSignIn("github", identity(func(i *sso.Identity) { i.Username = "" }), SsoSignInOpts{AllowedUsernames: []string{"*"}})
		if !sso.IsError(err) || !strings.Contains(err.Error(), "no username") {
			t.Fatalf("no username: %v", err)
		}
		if len(usernames(t, a)) != 0 {
			t.Fatal("something was created")
		}
		// The glob is the rule, and it is matched case-insensitively.
		in, err := a.SsoSignIn("github", identity(func(i *sso.Identity) { i.Username = "OctoCat" }), SsoSignInOpts{AllowedUsernames: []string{"octo*"}})
		if err != nil || in.How != Created {
			t.Fatalf("allowed: %+v %v", in, err)
		}
	})

	t.Run("a group rule refuses membership and an UNANSWERED fetch differently, and never blocks local login", func(t *testing.T) {
		// negative control: drop the `opts.GroupsErr != nil` branch → an unanswered fetch is not a refusal at all and the login succeeds
		a := open(t)
		// The escape hatch first: a local account exists, and whatever SSO does it can still sign in.
		local, err := a.CreateUser("opsvictim", "password123", CreateOpts{})
		if err != nil {
			t.Fatal(err)
		}
		rule := SsoSignInOpts{RequiredGroups: []string{"acme"}}
		// Not a member: fixed by adding someone to the group.
		_, err = a.SsoSignIn("github", identity(func(i *sso.Identity) { i.Groups = []string{"other-org"} }), rule)
		if !sso.IsError(err) || !strings.Contains(err.Error(), "not in a group this host allows") {
			t.Fatalf("member: %v", err)
		}
		// Could not be determined: a revoked scope, a rate limit, an outage. A DIFFERENT sentence,
		// because it is a different repair — and it carries the provider's own words.
		broken := rule
		broken.GroupsErr = errors.New("https://api.github.com/user/orgs answered 403")
		_, err = a.SsoSignIn("github", identity(func(i *sso.Identity) { i.Groups = []string{"acme"} }), broken)
		if !sso.IsError(err) || !strings.Contains(err.Error(), "could not be determined") || !strings.Contains(err.Error(), "answered 403") {
			t.Fatalf("unknown: %v", err)
		}
		// Neither refusal provisioned anything…
		if got := usernames(t, a); len(got) != 1 || got[0] != "opsvictim" {
			t.Fatalf("created %v", got)
		}
		// …and THE POINT: a group rule that is refusing every SSO login has not locked the host.
		// Password login is a different path and stays open.
		session, user, err := a.Login("opsvictim", "password123")
		if err != nil || session == "" || user.ID != local.ID {
			t.Fatalf("local login: %+v %v", user, err)
		}
		// A member is let through, matched case-insensitively.
		in, err := a.SsoSignIn("github", identity(func(i *sso.Identity) { i.Groups = []string{"Other", "ACME"} }), rule)
		if err != nil || in.How != Created {
			t.Fatalf("allowed: %+v %v", in, err)
		}
	})

	t.Run("an SSO account has no usable password, and a session behaves like any other", func(t *testing.T) {
		// negative control: provision with an empty password instead of randomSecret → login('') succeeds
		a := open(t)
		in, err := a.SsoSignIn("github", identity(nil), SsoSignInOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if su, _ := a.SessionUser(in.Session); su == nil || su.ID != in.User.ID {
			t.Fatal("session")
		}
		// The row is ordinary — there is no null-password state for anything to treat as "no password
		// needed" — but nobody holds the 32 random bytes behind it.
		for _, pw := range []string{"", "password"} {
			if _, _, err := a.Login(in.User.Username, pw); err == nil || err.Error() != "invalid username or password" {
				t.Fatalf("login %q: %v", pw, err)
			}
		}
	})
}

// ── the golden database and the argon2 facts ─────────────────────────────────────────────────────

func TestGolden(t *testing.T) {
	golden := testfacts.Golden(t)

	t.Run("the fixture database opens unchanged and its four passwords verify", func(t *testing.T) {
		// negative control: hardcode m=65536 in VerifyPassword instead of reading it → dave (m=19456,t=3) fails
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(dir, "db"), 0o700)
		src, err := os.ReadFile(filepath.Join(golden, "host", "db", "pstack.db"))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, "db", "pstack.db"), src, 0o600)
		s, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var v int
		s.DB.QueryRow("PRAGMA user_version").Scan(&v)
		if v != len(store.Migrations) {
			t.Fatalf("fixture user_version %d — the fixture and the migrations list disagree", v)
		}
		var fx struct {
			Admin, Bob, Carol, Dave struct {
				Username, Password, Hash string
			}
			Sessions map[string]string
			Tokens   map[string]struct {
				ID    int64
				Token string
			}
		}
		testfacts.Load(t, "../host/FIXTURE.json", &fx)
		a := New(s)
		for _, u := range []struct{ Username, Password string }{
			{fx.Admin.Username, fx.Admin.Password}, {fx.Bob.Username, fx.Bob.Password}, {fx.Carol.Username, fx.Carol.Password}, {fx.Dave.Username, fx.Dave.Password},
		} {
			if _, got, err := a.Login(u.Username, u.Password); err != nil || got.Username != u.Username {
				t.Fatalf("login %s: %v", u.Username, err)
			}
			if _, _, err := a.Login(u.Username, "wrong"); err == nil {
				t.Fatalf("login %s accepted 'wrong'", u.Username)
			}
		}
		if !VerifyPassword(fx.Dave.Password, fx.Dave.Hash) {
			t.Fatal("dave's m=19456,t=3 hash from FIXTURE.json did not verify")
		}
		// The fixture's live sessions and tokens resolve through the same sha256-hex lookup.
		if su, _ := a.SessionUser(fx.Sessions["bob"]); su == nil || su.Username != "bob" {
			t.Fatal("bob's fixture session did not resolve")
		}
		if tu, _ := a.TokenUser(fx.Tokens["admin"].Token); tu == nil || tu.Username != "admin" {
			t.Fatal("admin's fixture token did not resolve")
		}
	})

	t.Run("golden/facts/argon2.json: every Bun-written hash verifies its password and rejects 'wrong'", func(t *testing.T) {
		// negative control: encode the salt with padded base64 in VerifyPassword → every row fails
		var facts struct {
			Password, WrongPassword string
			Rows                    []struct{ Shape, Hash string }
		}
		testfacts.Load(t, "argon2.json", &facts)
		if len(facts.Rows) != 3 {
			t.Fatalf("%d rows", len(facts.Rows))
		}
		for _, r := range facts.Rows {
			if !VerifyPassword(facts.Password, r.Hash) {
				t.Fatalf("%s: did not verify", r.Shape)
			}
			if VerifyPassword(facts.WrongPassword, r.Hash) {
				t.Fatalf("%s: accepted the wrong password", r.Shape)
			}
		}
		// And what this port writes is the same shape, at the documented default cost.
		h := HashPassword(facts.Password)
		if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=2,p=1$") || strings.Contains(h, "=$") || !VerifyPassword(facts.Password, h) {
			t.Fatalf("own hash %s", h)
		}
	})
}

// TestRoles is the role type and the two lockout guards: the ordering (unknown lowest), what a
// principal may reach, and the fact that a host can never be left with no administrator.
func TestRoles(t *testing.T) {
	t.Run("an unknown role ranks BELOW viewer, never above admin", func(t *testing.T) {
		// negative control: return 4 instead of 0 from Rank's default → every line below fails.
		// users.role is a plain TEXT column with no CHECK, and this project expects a database to be
		// repaired over SSH — so a row hand-edited to "superuser" must lose access, not gain it.
		if Viewer.Rank() >= Developer.Rank() || Developer.Rank() >= Maintainer.Rank() || Maintainer.Rank() >= Admin.Rank() {
			t.Fatal("the four are not ordered")
		}
		for _, weird := range []Role{"superuser", "root", "ADMIN", "", " admin"} {
			if weird.Rank() != 0 || weird.Rank() >= Viewer.Rank() {
				t.Fatalf("%q ranks %d", weird, weird.Rank())
			}
			if ValidRole(string(weird)) {
				t.Fatalf("%q must not validate", weird)
			}
		}
		for _, ok := range []Role{Viewer, Developer, Maintainer, Admin} {
			if !ValidRole(string(ok)) {
				t.Fatalf("%q must validate", ok)
			}
		}
	})

	t.Run("Allows: root always, share never, a user by rank, an unrankable minimum by nobody", func(t *testing.T) {
		// negative control: drop `min.Rank() > 0` from Allows → the "superuser" minimum admits the
		// admin, so a caller naming a role this build does not know would widen the gate instead of
		// closing it.
		root := &Principal{Kind: KindRoot}
		sh := &Principal{Kind: KindShare, Deployment: "pr-1"}
		user := func(role string) *Principal {
			return &Principal{Kind: KindUser, User: &UserRow{ID: 1, Username: "u", Role: role}}
		}
		for _, min := range []Role{Viewer, Developer, Maintainer, Admin} {
			if !root.Allows(min) {
				t.Fatalf("root must meet %s", min)
			}
			if sh.Allows(min) {
				t.Fatalf("a share must never meet %s", min)
			}
		}
		if user("admin").Allows("superuser") || root.Allows("superuser") == false {
			t.Fatal("an unrankable minimum is met by no user, and root still passes everything")
		}
		if !user("developer").Allows(Viewer) || !user("developer").Allows(Developer) {
			t.Fatal("a role must include everything below it")
		}
		if user("developer").Allows(Maintainer) || user("developer").Allows(Admin) {
			t.Fatal("a role must not reach above itself")
		}
		if user("superuser").Allows(Viewer) {
			t.Fatal("an unknown role must reach nothing")
		}
		var nilp *Principal
		if nilp.Allows(Viewer) {
			t.Fatal("no principal is not a principal")
		}
	})

	t.Run("createUser refuses a role that is not one of the four", func(t *testing.T) {
		// negative control: delete the ValidRole check in createUser → "superuser" is stored, and the
		// account is a mystery nobody can explain. It is the ONE choke point: the route, PATCH and
		// the SSO provisioner all insert through it.
		a := open(t)
		if _, err := a.CreateUser("mallory", "correct-horse", CreateOpts{Role: "superuser"}); !IsError(err) || err.Error() != "role must be one of: "+RolesText {
			t.Fatalf("role: %v", err)
		}
		u, err := a.CreateUser("dev", "correct-horse", CreateOpts{Role: "developer"})
		if err != nil || u.Role != "developer" {
			t.Fatalf("%+v %v", u, err)
		}
		// An EMPTY role is still admin at this layer: Bootstrap comes through here, and a viewer
		// first account is an unusable host. The route defaults to viewer, not this function.
		u, err = a.CreateUser("first", "correct-horse", CreateOpts{})
		if err != nil || u.Role != "admin" {
			t.Fatalf("%+v %v", u, err)
		}
	})

	t.Run("the last admin cannot be deleted or demoted", func(t *testing.T) {
		// negative control: drop the lastAdmin check from DeleteUser → the delete succeeds and the
		// host has zero admins; drop it from SetRole → the demotion succeeds. Both leave a host where
		// no account can create an admin and only PSTACK_TOKEN (or SSH) can repair it — and the token
		// may live nowhere a human can reach.
		a := open(t)
		boss, err := a.CreateUser("boss", "correct-horse", CreateOpts{})
		if err != nil {
			t.Fatal(err)
		}
		hand, err := a.CreateUser("hand", "correct-horse", CreateOpts{Role: string(Viewer)})
		if err != nil {
			t.Fatal(err)
		}
		// Two users, one admin: neither the delete nor the demotion may go through.
		if _, err := a.DeleteUser(boss.ID); !IsError(err) || err.Error() != "cannot delete the last admin — promote another account first" {
			t.Fatalf("delete: %v", err)
		}
		for _, to := range []Role{Viewer, Developer, Maintainer} {
			if _, err := a.SetRole(boss.ID, to); !IsError(err) || err.Error() != "cannot demote the last admin — promote another account first" {
				t.Fatalf("demote to %s: %v", to, err)
			}
		}
		// Admin → admin is not a demotion, and the viewer is nobody's last anything.
		if ok, err := a.SetRole(boss.ID, Admin); !ok || err != nil {
			t.Fatalf("re-setting admin: %v %v", ok, err)
		}
		if ok, err := a.SetRole(hand.ID, Developer); !ok || err != nil {
			t.Fatalf("promoting the viewer: %v %v", ok, err)
		}
		// Promote a second admin and the guard steps aside.
		if ok, err := a.SetRole(hand.ID, Admin); !ok || err != nil {
			t.Fatalf("promoting: %v %v", ok, err)
		}
		if ok, err := a.DeleteUser(boss.ID); !ok || err != nil {
			t.Fatalf("delete with two admins: %v %v", ok, err)
		}
		// …and now `hand` is the last one, whoever is asking. Root is not a user and is not counted:
		// PSTACK_TOKEN may live only in a CI secret store, or have been rotated away entirely.
		if _, err := a.DeleteUser(hand.ID); !IsError(err) {
			t.Fatalf("the new last admin: %v", err)
		}
	})

	t.Run("SetRole validates, 404s an unknown id, and takes effect on the next request", func(t *testing.T) {
		// negative control: drop the ValidRole check in SetRole → "superuser" is written over a real
		// role, which is a silent DEMOTION to rank zero.
		a := open(t)
		if _, err := a.CreateUser("boss", "correct-horse", CreateOpts{}); err != nil {
			t.Fatal(err)
		}
		u, err := a.CreateUser("dev", "correct-horse", CreateOpts{Role: string(Developer)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.SetRole(u.ID, "superuser"); !IsError(err) {
			t.Fatalf("bad role: %v", err)
		}
		if ok, err := a.SetRole(999, Viewer); ok || err != nil {
			t.Fatalf("unknown id: %v %v", ok, err)
		}
		session, _, err := a.Login("dev", "correct-horse")
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := a.SetRole(u.ID, Viewer); !ok || err != nil {
			t.Fatalf("demote: %v %v", ok, err)
		}
		// The session is deliberately NOT revoked — the principal lookup reads the role fresh, so the
		// demotion is already in force on the very next request.
		got, err := a.SessionUser(session)
		if err != nil || got == nil || got.Role != string(Viewer) {
			t.Fatalf("session sees %+v %v", got, err)
		}
	})
}

// The SSO default is the LEAST privilege, and this is the test whose absence let the opposite ship.
//
// `sso.ParseConfig` filled an empty `defaultRole` with "admin" — written when admin was the only
// role, and left alone when the other three arrived. Every preset saves with empty
// allowedEmailDomains / allowedUsernames / requiredGroups, so on such a host ANY stranger who
// completed the OAuth flow was provisioned a full administrator. Seventeen SSO tests existed and
// not one asserted the role a provisioned account receives.
//
// WHAT EMPTY MEANS CHANGED, AND WHAT IT MAY RESOLVE TO DID NOT. ParseConfig no longer fills the
// value at all: empty is "inherit the host default", resolved when an account is provisioned rather
// than frozen into the row when it was saved. So this test now pins the CHAIN — parse, resolve,
// provision — and its load-bearing half is unchanged: omission never yields admin, at any step.
//
// It is pinned from THIS package because internal/sso cannot import internal/auth (auth imports
// sso, so the reverse is a cycle) — which is also why the string over there is not type-checked
// against Role. This test is the join.
//
// negative control: put `if cfg.DefaultRole == "" { cfg.DefaultRole = "admin" }` back in
// sso.ParseConfig → the first two checks fail; put "viewer" back → the first fails (the row would
// freeze the answer and stop inheriting); make provision's `role == ""` arm use Admin → the
// provision case fails. All three were run.
func TestSsoDefaultRoleIsLeastPrivilege(t *testing.T) {
	parsed, err := sso.ParseConfig(mustParse(t, `{"mode":"oidc","discoveryUrl":"https://idp.example.com","clientId":"c"}`))
	if err != nil {
		t.Fatal(err)
	}
	// A provider that names no role stores NO role: the host default decides, at provision time.
	if parsed.DefaultRole != "" {
		t.Fatalf("an SSO provider that names no role stored %q; empty means inherit the host default", parsed.DefaultRole)
	}
	// And the one thing omission may never become.
	if parsed.DefaultRole == string(Admin) {
		t.Fatal("an omitted defaultRole resolved to admin")
	}
	// An explicit role still wins — the point is that granting privilege must be deliberate.
	explicit, err := sso.ParseConfig(mustParse(t, `{"mode":"oidc","discoveryUrl":"https://idp.example.com","clientId":"c","defaultRole":"admin"}`))
	if err != nil {
		t.Fatal(err)
	}
	if explicit.DefaultRole != string(Admin) {
		t.Fatalf("an explicit defaultRole was not honoured: %q", explicit.DefaultRole)
	}

	// THE END OF THE CHAIN. Whatever the caller resolves inherit to, a sign-in that reaches this
	// package with nothing at all provisions a VIEWER — the last-resort floor in provision, which is
	// what fires when a caller forgets to resolve. A host that never opened the settings UI is
	// exactly this case.
	a := open(t)
	signed, err := a.SsoSignIn("okta", identity(func(i *sso.Identity) { i.Subject = "inherit-1" }), SsoSignInOpts{DefaultRole: parsed.DefaultRole})
	if err != nil {
		t.Fatal(err)
	}
	if signed.How != Created || signed.User.Role != string(Viewer) {
		t.Fatalf("an inheriting provider on a host with no default provisioned a %q (%s); it must be a %q", signed.User.Role, signed.How, Viewer)
	}
	// …and the resolved default is honoured when the caller DOES pass one — that is the whole point
	// of inherit — while still being a role this package ranks. An unrankable default would store
	// fine and then deny its own accounts everything.
	for _, role := range []Role{Viewer, Developer, Maintainer, Admin} {
		if !ValidRole(string(role)) {
			t.Fatalf("%q is not one of: %s", role, RolesText)
		}
		signed, err := a.SsoSignIn("okta", identity(func(i *sso.Identity) { i.Subject = "inherit-" + string(role) }), SsoSignInOpts{DefaultRole: string(role)})
		if err != nil || signed.User.Role != string(role) {
			t.Fatalf("resolved default %q provisioned %+v (%v)", role, signed.User, err)
		}
	}
}

// The Grafana cookie carries a session's stored hash, not the session, and resolves it through the
// same query as the cookie value — so expiry and revocation reach both on the next request.
func TestSessionHashUser(t *testing.T) {
	// negative control: drop `AND s.expires_at > ?` and its now() argument from SessionHashUser → the
	// expired session still resolves; or pass `session` unhashed in SessionUser → the lookups disagree.
	a := open(t)
	if _, err := a.Bootstrap("sami", "correct-horse"); err != nil {
		t.Fatal(err)
	}
	session, _, err := a.Login("sami", "correct-horse")
	if err != nil {
		t.Fatal(err)
	}
	byCookie, err := a.SessionUser(session)
	if err != nil || byCookie == nil || byCookie.Username != "sami" {
		t.Fatalf("SessionUser: %+v %v", byCookie, err)
	}
	byHash, err := a.SessionHashUser(HashToken(session))
	if err != nil || byHash == nil || byHash.ID != byCookie.ID || byHash.Username != byCookie.Username {
		t.Fatalf("SessionHashUser: %+v %v; SessionUser: %+v", byHash, err, byCookie)
	}
	if _, err := a.store.DB.Exec("UPDATE sessions SET expires_at = ?", now()); err != nil {
		t.Fatal(err)
	}
	if u, err := a.SessionUser(session); u != nil || err != nil {
		t.Fatalf("expired, SessionUser: %+v %v", u, err)
	}
	if u, err := a.SessionHashUser(HashToken(session)); u != nil || err != nil {
		t.Fatalf("expired, SessionHashUser: %+v %v", u, err)
	}
}

func TestLoginCostAndSessionSweep(t *testing.T) {
	t.Run("an unknown username pays the same argon2 derivation a known one does", func(t *testing.T) {
		// negative control: restore `if row == nil || !verifyPassword(...)` in Login — zero calls for the unknown name.
		a := open(t)
		if _, err := a.CreateUser("sami", "correct-horse", CreateOpts{}); err != nil {
			t.Fatal(err)
		}
		calls := 0
		real := verifyPassword
		verifyPassword = func(p, h string) bool { calls++; return real(p, h) }
		defer func() { verifyPassword = real }()
		if _, _, err := a.Login("nobody", "correct-horse"); err == nil || err.Error() != "invalid username or password" {
			t.Fatalf("unknown user: %v", err)
		}
		if calls != 1 {
			t.Fatalf("%d derivations for an unknown username, want 1", calls)
		}
	})
	t.Run("at most cap(loginSlots) derivations run at once, and the rest wait", func(t *testing.T) {
		// negative control: drop the loginSlots acquire in Login — a fifth derivation starts.
		a := open(t)
		n := cap(loginSlots) + 2
		var mu sync.Mutex // guards the three counters
		inFlight, peak, calls := 0, 0, 0
		count := func(d int) {
			mu.Lock()
			defer mu.Unlock()
			inFlight += d
			peak = max(peak, inFlight)
			calls += max(d, 0)
		}
		entered, release := make(chan struct{}, n), make(chan struct{})
		real := verifyPassword
		verifyPassword = func(string, string) bool {
			count(1)
			entered <- struct{}{}
			<-release
			count(-1)
			return false
		}
		defer func() { verifyPassword = real }()
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a.Login("nobody", "x")
			}()
		}
		for range cap(loginSlots) {
			<-entered
		}
		// The bound holds when nothing else arrives. The wait cannot fail a correct Login; it only
		// gives an unbounded one time to show.
		select {
		case <-entered:
			t.Errorf("a derivation started past the bound of %d", cap(loginSlots))
		case <-time.After(200 * time.Millisecond):
		}
		close(release)
		wg.Wait()
		if calls != n {
			t.Fatalf("%d of %d logins ran: a waiting login must run, not be dropped", calls, n)
		}
		if peak != cap(loginSlots) {
			t.Fatalf("peak %d derivations at once, want %d", peak, cap(loginSlots))
		}
	})
	t.Run("minting a session deletes the expired ones", func(t *testing.T) {
		// negative control: drop the DELETE in mintSession — the expired row is still there.
		a := open(t)
		u, err := a.CreateUser("sami", "correct-horse", CreateOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.store.DB.Exec("INSERT INTO sessions (id_hash, user_id, created_at, expires_at) VALUES ('stale', ?, 1, 2)", u.ID); err != nil {
			t.Fatal(err)
		}
		session, _, err := a.Login("sami", "correct-horse")
		if err != nil {
			t.Fatal(err)
		}
		var n int
		if err := a.store.DB.QueryRow("SELECT COUNT(*) FROM sessions WHERE id_hash = 'stale'").Scan(&n); err != nil || n != 0 {
			t.Fatalf("expired row survived: %d %v", n, err)
		}
		if got, err := a.SessionUser(session); err != nil || got == nil || got.ID != u.ID {
			t.Fatalf("new session: %+v %v", got, err)
		}
	})
}

func TestVerifyPasswordRefusesHostileCosts(t *testing.T) {
	// negative control: drop `h.p > maxHashThreads` in parsePHC — p=256 truncates to 0 and argon2 panics.
	const tail = "$c2FsdHNhbHRzYWx0c2E$aGFzaGhhc2hoYXNoaGFzaA"
	for _, params := range []string{"m=65536,t=2,p=256", "m=4194304,t=2,p=1", "m=8,t=1000,p=1"} {
		h := "$argon2id$v=19$" + params + tail
		if VerifyPassword("x", h) || UsableHash(h) {
			t.Errorf("%s accepted", params)
		}
	}
	if !UsableHash(HashPassword("x")) {
		t.Error("a hash this package wrote is unusable")
	}
}
