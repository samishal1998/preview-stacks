package redact

import (
	"regexp"
	"strings"
	"testing"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jsonx"
)

// Ported from test/stack.test.ts 'redaction — what a browser may see' and the redactText
// assertion in test/features.test.ts 'swarmInfo and the API routes; the join token is admin-only text'.

func TestRedaction(t *testing.T) {
	t.Run("secret-looking names are masked, topology names are shown", func(t *testing.T) {
		// negative control: drop `(?i)_?PORT$` from safe — PORT reads as secret.
		for _, k := range []string{"DATABASE_URL", "PSTACK_TOKEN", "API_AUTH_KEY", "STRIPE_SECRET", "DSN", "SESSION_KEY"} {
			if !IsSecretName(k) {
				t.Errorf("IsSecretName(%q) = false, want true", k)
			}
		}
		for _, k := range []string{"PR", "PR_NUMBER", "PREVIEW_DOMAIN", "PORT", "IMAGE_TAG", "GIT_SHA", "LOG_LEVEL"} {
			if IsSecretName(k) {
				t.Errorf("IsSecretName(%q) = true, want false", k)
			}
		}
	})

	t.Run("deny by default — an unrecognised name is treated as secret", func(t *testing.T) {
		// negative control: make the fall-through `return false`.
		// The asymmetry that drives this: wrongly masking a domain is an annoyance, wrongly revealing
		// a connection string in a browser tab is a breach.
		if !IsSecretName("SOMETHING_NOBODY_ANTICIPATED") {
			t.Fatal("unrecognised name should be secret")
		}
	})

	t.Run("a secret name wins over a safe-looking suffix", func(t *testing.T) {
		// negative control: check the safe list before the secret list.
		// `_IMAGE` is on the safe list, but this is a pull secret.
		if !IsSecretName("REGISTRY_IMAGE_PULL_SECRET") {
			t.Fatal("REGISTRY_IMAGE_PULL_SECRET should be secret")
		}
		// `_?IMAGE$` is end-anchored, so the name above never reached the safe list; this one does
		// (`_?HOST$`) and is still secret because AUTH is checked first.
		if !IsSecretName("AUTH_HOST") {
			t.Fatal("AUTH_HOST should be secret — the secret list is checked first")
		}
	})

	t.Run("mask reveals no prefix of the real value", func(t *testing.T) {
		// negative control: return value[:4] + "••••" from Mask.
		// A deliberately fake-looking fixture: a realistic `sk_live_…` shape trips secret scanners on
		// every commit, and the property under test (no prefix survives) does not need realism.
		m := Mask("NOT-A-REAL-TOKEN-0123456789")
		if strings.Contains(m, "NOT-A-REAL") {
			t.Fatalf("mask leaked a prefix: %q", m)
		}
		if !regexp.MustCompile(`^•+$`).MatchString(m) {
			t.Fatalf("mask is not all bullets: %q", m)
		}
		if m != strings.Repeat("•", 12) {
			t.Fatalf("mask should cap at 12 bullets, got %q", m)
		}
		if Mask("") != "(empty)" {
			t.Fatalf("Mask(\"\") = %q", Mask(""))
		}
	})

	t.Run("only DECLARED vars are rendered, never the ambient environment", func(t *testing.T) {
		// negative control: range over env instead of declaredEnv — PSTACK_TOKEN appears.
		// The whole point: Stack.env holds every secret the process has.
		env := map[string]string{"PR": "7", "DATABASE_URL": "postgres://u:p@h/db", "PSTACK_TOKEN": "supersecrettoken"}
		out := DisplayDeclared([]string{"PR", "DATABASE_URL"}, env)
		keys := []string{}
		for _, v := range out {
			keys = append(keys, v.Key)
		}
		if strings.Join(keys, ",") != "PR,DATABASE_URL" {
			t.Fatalf("keys = %v", keys)
		}
		j := string(jsonx.Must(out))
		if strings.Contains(j, "supersecrettoken") || strings.Contains(j, "postgres://u:p@h/db") {
			t.Fatalf("secret leaked: %s", j)
		}
		if out[0].Value != "7" {
			t.Fatalf("PR value = %q", out[0].Value)
		}
		if out[1].Length != len("postgres://u:p@h/db") { // shape without content
			t.Fatalf("length = %d", out[1].Length)
		}
		// The wire shape the UI reads — four camelCase fields in this order.
		want := `[{"key":"PR","value":"7","visibility":"shown","length":1},{"key":"DATABASE_URL","value":"••••••••••••","visibility":"masked","length":19}]`
		if j != want {
			t.Fatalf("json = %s\nwant   %s", j, want)
		}
		if DisplayDeclared(nil, env) == nil {
			t.Fatal("DisplayDeclared must never return nil")
		}
	})

	t.Run("redactText strips URL passwords and secret assignments from output", func(t *testing.T) {
		// negative control: drop the urlPassword replacement — hunter2 survives.
		in := "connecting to postgres://admin:hunter2@db.internal/app with API_TOKEN=abc123xyz"
		r := RedactText(in)
		if strings.Contains(r, "hunter2") || strings.Contains(r, "abc123xyz") {
			t.Fatalf("leak: %q", r)
		}
		if !strings.Contains(r, "postgres://admin:••••@db.internal/app") {
			t.Fatalf("shape lost: %q", r)
		}
		if want := "connecting to postgres://admin:••••@db.internal/app with API_TOKEN=••••••"; r != want {
			t.Fatalf("got  %q\nwant %q", r, want)
		}
	})

	t.Run("redactText masks known secret values wherever they appear", func(t *testing.T) {
		// negative control: filter extras with `< 8` instead of `>= 8`.
		r := RedactText("token is supersecrettoken here", "supersecrettoken")
		if strings.Contains(r, "supersecrettoken") {
			t.Fatalf("leak: %q", r)
		}
		if r != "token is •••••• here" {
			t.Fatalf("got %q", r)
		}
		// Short extras are ignored so a 3-character "secret" does not shred every ordinary word.
		if got := RedactText("the cat sat", "cat"); got != "the cat sat" {
			t.Fatalf("short secret should be ignored: %q", got)
		}
		// Longest first: a secret containing another is replaced whole, not partially.
		if got := RedactText("x=abcdefgh-ijklmnop", "abcdefgh", "abcdefgh-ijklmnop"); got != "x=••••••" {
			t.Fatalf("longest-first: %q", got)
		}
	})

	t.Run("redactText strips a swarm join token", func(t *testing.T) {
		// negative control: drop the swarmToken replacement.
		if got := RedactText("joined with SWMTKN-1-abc-def now"); got != "joined with SWMTKN-•••••• now" {
			t.Fatalf("got %q", got)
		}
	})

	t.Run("a loki push URL keeps its user and loses its password", func(t *testing.T) {
		// negative control: drop the urlPassword replacement — the push password survives.
		// Four bullets, the shape every URL password already gets (pinned above), not the design doc's eight.
		// compose.generated.yml is JSON, so the URL sits between quotes with its key before it.
		generated := `{"loki-url":"https://pstack:0123456789abcdef0123456789abcdef@loki.preview.example.com/loki/api/v1/push","loki-retries":"2"}`
		if got := RedactText(generated); got != `{"loki-url":"https://pstack:••••@loki.preview.example.com/loki/api/v1/push","loki-retries":"2"}` {
			t.Fatalf("json form: %q", got)
		}
	})
}

// A deliberately fake-looking 32-character value, as in TestRedaction's mask fixture.
const cutSecret = "NOT-A-REAL-SECRET-0123456789abcd"

func TestRedactCut(t *testing.T) {
	t.Run("a host secret straddling the cut leaves no prefix", func(t *testing.T) {
		// negative control: drop the prefix loop in RedactCut — NOT-A-REAL survives.
		filler := strings.Repeat("x", 290)
		in := filler + cutSecret[:10] + "…"
		// The fixture is what it claims: the whole-value scrub does not catch it.
		if got := RedactText(in, cutSecret); got != in {
			t.Fatalf("RedactText changed: %q", got)
		}
		if got := RedactCut(in, cutSecret); got != filler+"••••••…" {
			t.Fatalf("got %q", got)
		}
		// The longest prefix wins, whatever order the secrets come in.
		if got := RedactCut("psql NOT-A-REAL-SECRET…", "NOT-A-REAL-other-value", cutSecret); got != "psql ••••••…" {
			t.Fatalf("two secrets: %q", got)
		}
	})

	t.Run("a URL password straddling the cut is masked", func(t *testing.T) {
		// negative control: drop the cutURLPassword replacement — hunter2 survives.
		if got := RedactCut("dial postgres://admin:hunter2hun…"); got != "dial postgres://admin:••••…" {
			t.Fatalf("got %q", got)
		}
		// A three-character prefix is under the floor; the URL shape still catches it.
		if got := RedactCut("dial postgres://admin:NOT…", cutSecret); got != "dial postgres://admin:••••…" {
			t.Fatalf("short prefix in a URL: %q", got)
		}
		// A secret prefix inside a URL password: the part before it is the password too.
		if got := RedactCut("psql postgres://app:pre-fixNOT-A-REAL…", cutSecret); got != "psql postgres://app:••••…" {
			t.Fatalf("secret prefix inside a URL password: %q", got)
		}
	})

	t.Run("text that was not cut, or carries no prefix, is RedactText's", func(t *testing.T) {
		// negative control: drop the `…` suffix check in RedactCut — the uncut tail is masked.
		for in, want := range map[string]string{
			"token is " + cutSecret + " here":            "token is •••••• here",
			"ends with NOT-A-REAL":                       "ends with NOT-A-REAL",
			"a full value at the cut " + cutSecret + "…": "a full value at the cut ••••••…",
			"three characters NOT…":                      "three characters NOT…",
			"waiting for the database…":                  "waiting for the database…",
			"GET http://localhost:8080/health/ready…":    "GET http://localhost:8080/health/ready…",
			"Waiting for http://localhost:3000…":         "Waiting for http://localhost:3000…",
			"dial postgres://admin:hunter2@db/app…":      "dial postgres://admin:••••@db/app…",
		} {
			if got := RedactCut(in, cutSecret); got != want {
				t.Errorf("RedactCut(%q) = %q, want %q", in, got, want)
			}
		}
		// A secret under RedactText's 8-character floor is ignored here too.
		if got := RedactCut("the catal…", "catalog"); got != "the catal…" {
			t.Fatalf("short secret: %q", got)
		}
	})
}
