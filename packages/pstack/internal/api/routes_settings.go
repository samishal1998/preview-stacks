// The host settings an operator may change at RUNTIME: `GET /api/settings` and
// `PUT /api/settings/<key>`. internal/settings owns the keys, the validation and the precedence;
// this file is the HTTP surface and the two things that happen the moment a value changes.
//
// ── THE READ SAYS WHERE THE VALUE CAME FROM ─────────────────────────────────────────────────────
//
// Every row carries `source`: "db" (someone set it here), "env" (PSTACK_MAX_JOBS) or "default"
// (what the binary ships with). Without it a box saying 4 is unexplainable — an operator who typed
// 8 into it and still sees 4 has no way to tell a rejected write from a stale page from a value
// their environment is overriding, and "why did my change not stick" is unanswerable.
//
// The SOURCE is computed here, per key, from settings.Usable — the same predicate the readers use
// for "is this stored row usable", so the two cannot disagree. Comparing the resolved value with the
// stored text instead would lie about a hand-edited "008", which Atoi accepts and string equality
// does not. The pressure keys have no environment layer: `db` or `default`.
//
// ── A WRITE APPLIES NOW, AND LOWERING THE CAP CANCELS NOTHING ───────────────────────────────────
//
// PUT max_jobs calls jobs.Registry.SetMaxRunning, so the new cap is in force for the next dispatch
// without restarting the container — the whole point of the feature. Jobs already RUNNING run to
// completion, so the response says so in words: an operator who types 1 while four jobs run must
// not read the 200 as "three were just cancelled".
//
// ── THE PERMISSION IS PER KEY, AND LIVES IN permissions.go ──────────────────────────────────────
//
// max_jobs is operational (MAINTAINER, with host configuration); default_role is user management by
// another name (ADMIN, with the promotion paths); the five pressure keys are ADMIN. The rows are
// exact paths, so a key nobody listed is root's by the table's default-deny — and the chain 404s
// it, because routes.go dispatches on the seven literals only. `minRole` in the read is taken FROM that table rather than
// written down again here: a second copy is the drift permissions.go's header exists to prevent.
package api

import (
	"net/http"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/js"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/jsonx"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/settings"
)

// storedSetting is the raw row for one key, or "" when there is none (and when the read failed,
// which resolves the same way settings' own reader does).
func (s *Server) storedSetting(key string) string {
	var v string
	if err := s.store.DB.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&v); err != nil {
		return ""
	}
	return v
}

// settingRow is one setting as the read returns it: the resolved value, where it came from, and the
// least role that may change it.
func (s *Server) settingRow(key string) jsonx.Object {
	source := "default"
	if settings.Usable(key, s.storedSetting(key)) {
		source = "db"
	} else if key == settings.KeyMaxJobs && s.opts.MaxJobs >= 1 {
		source = "env"
	}
	var value any
	switch key {
	case settings.KeyMaxJobs:
		value = s.settings.MaxJobs()
	case settings.KeyDefaultRole:
		value = s.settings.DefaultRole()
	case settings.KeyPressureDiskPct:
		value = s.settings.PressureDiskPct()
	case settings.KeyPressureMemPct:
		value = s.settings.PressureMemPct()
	case settings.KeyPressureCPULoad:
		value = s.settings.PressureCPULoad()
	case settings.KeyPressureSleepIdleMin:
		value = s.settings.PressureSleepIdleMin()
	case settings.KeyImagePruneAfterH:
		value = s.settings.ImagePruneAfterH()
	}
	// Straight from the gate's own table, so this cannot say maintainer while the route refuses
	// anyone below admin.
	p, _ := requiredRole(http.MethodPut, "/api/settings/"+key)
	return jsonx.O("key", key, "value", value, "source", source, "minRole", string(p.min))
}

// getSettings is GET /api/settings: every key, resolved, with its source, in a fixed order.
func (s *Server) getSettings(w http.ResponseWriter) error {
	// The environment's contribution, named once: it is what `source: "env"` refers to. NULL, not
	// 0, when nothing usable was set — `PSTACK_MAX_JOBS=0` is read as unset (TuningFromEnv's `??`
	// semantics), so a literal 0 here could not be told apart from "never set" and would contradict
	// the row's own `source: "default"`.
	var envMaxJobs any
	if s.opts.MaxJobs >= 1 {
		envMaxJobs = s.opts.MaxJobs
	}
	writeJSON(w, 200, jsonx.O(
		"settings", []jsonx.Object{
			s.settingRow(settings.KeyMaxJobs), s.settingRow(settings.KeyDefaultRole),
			s.settingRow(settings.KeyPressureDiskPct), s.settingRow(settings.KeyPressureMemPct),
			s.settingRow(settings.KeyPressureCPULoad), s.settingRow(settings.KeyPressureSleepIdleMin),
			s.settingRow(settings.KeyImagePruneAfterH),
		},
		"env", jsonx.O("PSTACK_MAX_JOBS", envMaxJobs),
		"precedence", "database > environment > built-in default",
	))
	return nil
}

// putSettingStored runs after a max_jobs write is stored and before it is applied. It exists for
// the test that lands a second PUT in that gap.
var putSettingStored = func() {}

// putSetting is PUT /api/settings/<key>, for the keys the chain dispatches. The value is
// validated by internal/settings — an unknown key or a bad value is its *Error, which fail() maps
// to 400.
func (s *Server) putSetting(w http.ResponseWriter, r *http.Request, key string) error {
	if r.Method != http.MethodPut {
		writeError(w, 405, "use PUT")
		return nil
	}
	body := bodyObject(r)
	if body == nil {
		writeError(w, 400, "body must be { value }")
		return nil
	}
	raw, present := body.Get("value")
	if !present {
		writeError(w, 400, "body must be { value }")
		return nil
	}
	// The body is read before the lock: a client that stalls it must not hold every write behind it.
	//
	// writeMu, like every other check-then-act in this package. `Set` is a single upsert, so the
	// TABLE is safe on its own — the pair below is not: the lock makes each store and its read of
	// the stored cap one step, so two PUTs of max_jobs cannot read each other's value. It does not
	// order the applies, which run outside it: the loop below re-reads the stored cap after each
	// apply and applies again until they agree, so the live cap ends at the stored one.
	//
	// NOT deferred, and that is the point. `SetMaxRunning` pumps, `pump` emits `job.started`, and
	// `events.Emit` calls its listeners SYNCHRONOUSLY and in order (never `go fn(e)`) — so the
	// notify dispatcher, and a SQLite read inside it, would run under this mutex. Raising the cap
	// from 1 to 50 would do up to fifty of those reads holding the server's global write lock.
	// Rule 14 is about exactly this, and every other site in this package already avoids it:
	// putDeployment and specRoutes hold writeMu inside a closure and emit after it returns. Here
	// the unlock is explicit and every path below returns after it.
	s.writeMu.Lock()
	// js.ToString is rule 7: a JSON number arrives as float64 and `8.0` must store as "8". Anything
	// that is not a string or a number becomes "" and is refused by the validator, which names the
	// key it refused.
	if err := s.settings.Set(key, js.ToString(raw)); err != nil {
		s.writeMu.Unlock()
		return err
	}
	out := append(s.settingRow(key), jsonx.KV{K: "stored", V: true})
	resolved := s.settings.MaxJobs()
	s.writeMu.Unlock() // the store is consistent from here; what follows reaches the bus.
	if key == settings.KeyMaxJobs {
		// WITHOUT A RESTART. The registry pumps after raising, so a job that has been waiting for a
		// slot starts on this request.
		putSettingStored()
		// Apply, then re-read: a PUT that stored after ours may have applied before us, and ours
		// would then undo it. The last applier always applies the stored value.
		for {
			s.jobs.SetMaxRunning(resolved)
			n := s.settings.MaxJobs()
			if n == resolved {
				break
			}
			resolved = n
		}
		out = append(out, jsonx.KV{K: "note", V: "In force now — no restart. Jobs already running " +
			"run to completion, so lowering the cap cancelled nothing; it applies to the next job " +
			"that starts."})
	}
	writeJSON(w, 200, out)
	return nil
}
