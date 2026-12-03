// Package terminal is a shell inside a preview container, over a WebSocket.
//
// ── THIS IS THE MOST DANGEROUS ROUTE IN THE PRODUCT ──────────────────────────────────────────────
//
// `docker exec` accepts ANY container name the daemon knows — Traefik, another PR's stack, and the
// pstack control container itself, whose filesystem holds pstack.db. So the name is never trusted:
// the handler asks the deployment what containers it actually owns and matches the request against
// THAT list; anything not in it is a 404. Quoting is not the defence — ExecArgv is an argv, there
// is no shell to quote for.
//
// ── TWO MODES, CHOSEN IN THE HANDSHAKE ───────────────────────────────────────────────────────────
//
// A client offers WebSocket subprotocols; the answer is the mode, known before the first frame and
// out of the container's reach.
//
//	offer                     answer        mode
//	(none: the three UIs)     (none)        line: `docker exec -i`, pipes, no pty
//	pstack.line               pstack.line   line
//	pstack.tty, pstack.line   pstack.tty    a pty: `docker exec -it` on a pty this process opened
//	                          pstack.line   …or line, when no pty could be opened (pty_other.go)
//
// Line mode: every client frame is stdin through CrToNl; an empty BINARY frame closes the shell's
// stdin. Pty mode: BINARY is stdin verbatim, TEXT is control (ResizeFrame) and is never typed.
// Server frames are the same in both: TEXT is pstack speaking, BINARY is the container.
//
// ponytail: the UIs offer nothing and stay in line mode. Upgrade path: offer pstack.tty and send
// keys as BINARY.
package terminal

import (
	"encoding/json"
	"time"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/auth"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/store"
)

// Shells worth offering. An argv element, never a shell string — but an allowlist is cheap and it
// keeps a typo from becoming a confusing "exec format error" from the daemon.
var Shells = []string{"sh", "bash", "ash", "zsh", "fish"}

// IsShell reports whether v names an offered shell.
func IsShell(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	for _, sh := range Shells {
		if sh == s {
			return true
		}
	}
	return false
}

// The subprotocols a client offers and the server answers with.
const ProtoTTY, ProtoLine = "pstack.tty", "pstack.line"

// ExecArgv is the command that opens the shell — an argv ARRAY, exec'd directly with no shell in
// between, so a container id cannot be re-split or expanded no matter what it holds. tty is "" for
// line mode; otherwise the session's marker, set in the shell's environment so ReapArgv finds it.
func ExecArgv(containerID, shell, tty string) []string {
	if tty == "" {
		return []string{"docker", "exec", "-i", containerID, shell}
	}
	return []string{"docker", "exec", "-it", "-e", "PSTACK_TERMINAL=" + tty, containerID, shell}
}

// ReapArgv hangs up what a dropped pty session left in the container: killing `docker exec -it`
// leaves its shell running there (`-i` does not: its stdin closes).
// ponytail: best-effort, needs sh, tr, grep and /proc in the image; without them the shell stays
// until the container stops. Upgrade path: the Engine API's exec inspect gives the pid.
func ReapArgv(containerID, marker string) []string {
	return []string{"docker", "exec", containerID, "sh", "-c",
		`for p in /proc/[0-9]*; do tr '\0' '\n' <$p/environ 2>/dev/null | grep -qx "PSTACK_TERMINAL=$1" && kill -HUP "${p#/proc/}"; done; true`,
		"sh", marker}
}

// resize is the one control message, client to server, a TEXT frame in pty mode.
type resize struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
}

// ResizeFrame is the TEXT frame that tells the server the client's window changed.
func ResizeFrame(cols, rows uint16) []byte {
	b, _ := json.Marshal(resize{"resize", int(cols), int(rows)})
	return b
}

// ParseResize reads a ResizeFrame; anything else, or a side outside 1..1000, is ok=false.
func ParseResize(b []byte) (cols, rows uint16, ok bool) {
	var m resize
	if json.Unmarshal(b, &m) != nil || m.Type != "resize" || m.Cols < 1 || m.Cols > 1000 || m.Rows < 1 || m.Rows > 1000 {
		return 0, 0, false
	}
	return uint16(m.Cols), uint16(m.Rows), true
}

// ActorOf is who did it, in one string, for the audit row.
func ActorOf(who auth.Principal) string {
	switch who.Kind {
	case auth.KindRoot:
		return "root (PSTACK_TOKEN)"
	case auth.KindShare:
		return "share-link (" + who.Deployment + ")"
	}
	return who.User.Username
}

// Session is one audit row.
type Session struct {
	ID         int64  `json:"id"`
	Actor      string `json:"actor"`
	Deployment string `json:"deployment"`
	Container  string `json:"container"`
	Shell      string `json:"shell"`
	StartedAt  int64  `json:"startedAt"`
	EndedAt    *int64 `json:"endedAt"`
}

// Audit is the terminal_sessions table.
type Audit struct{ Store *store.Store }

// NewAudit wraps a store.
func NewAudit(s *store.Store) *Audit { return &Audit{Store: s} }

// OpenArgs describe a session at open.
type OpenArgs struct {
	Actor, Deployment, Container, ContainerID, Shell string
}

// Open writes the row at OPEN, not at close: a session that ends because the process died or
// pstack itself was killed must still have left a trace.
func (a *Audit) Open(o OpenArgs) (int64, error) {
	var id int64
	err := a.Store.DB.QueryRow(
		"INSERT INTO terminal_sessions (actor, deployment, container, container_id, shell, started_at) VALUES (?, ?, ?, ?, ?, ?) RETURNING id",
		o.Actor, o.Deployment, o.Container, o.ContainerID, o.Shell, time.Now().UnixMilli()).Scan(&id)
	return id, err
}

// Close stamps ended_at once.
func (a *Audit) Close(id int64) error {
	_, err := a.Store.DB.Exec("UPDATE terminal_sessions SET ended_at = ? WHERE id = ? AND ended_at IS NULL", time.Now().UnixMilli(), id)
	return err
}

// Recent lists the newest first; limit clamped to 1..500.
func (a *Audit) Recent(limit int64) ([]Session, error) {
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	rows, err := a.Store.DB.Query("SELECT id, actor, deployment, container, shell, started_at, ended_at FROM terminal_sessions ORDER BY started_at DESC LIMIT ?", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.ID, &s.Actor, &s.Deployment, &s.Container, &s.Shell, &s.StartedAt, &s.EndedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
