// The CONTROL STACK's own runtime — traefik, pstack, the optional advanced UI — as an operator's
// page shows it.
//
// The point of this view is the two numbers nothing surfaced before: RESTART COUNT and OOM-KILLED.
// A Traefik that restarts loses its in-memory ACME challenge tokens, so certificates quietly stop
// issuing while every container reports healthy — an incident that was diagnosed from a default
// certificate's notBefore timestamp because the restart itself was visible nowhere.
//
// One mutation lives here too, and one refusal: RestartControlService restarts any control
// container EXCEPT pstack's own. Recreating the container performing the operation kills the
// operation, and if the new image is broken, the thing that could have repaired the host died with
// it — the rule the control template's header states, enforced by name instead of by distance.
//
// And two reads of what the control stack runs, never of a setting. LokiPushURL: whether a deploy
// injects a loki logging block comes from the running loki container's label, so `pstack up` on the
// host and the API always agree, and nothing needs syncing when `pstack logging` switches. GrafanaOn:
// whether the API answers Grafana sign-in and names Grafana in /api/health comes from a grafana
// container being there, so no setting can claim a Grafana this host does not run.
package inspect

import (
	"errors"
	"sort"
	"strings"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/exec"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/initctl"
)

// ControlProject is initctl's — the project `pstack init` actually creates — re-exported, never a
// second literal: this label is the restart's entire trust boundary, and a drifted copy would leave
// `pstack-control` an unclaimed namespace any deployment could squat.
const ControlProject = initctl.ControlProject

// selfService is the one service the API must never restart: its own.
const selfService = "pstack"

// ControlContainer is ContainerInfo plus the two fields that only matter for the control stack.
type ControlContainer struct {
	ContainerInfo
	// OOMKilled is docker's own flag: the LAST exit was the kernel's, not the process's. Paired
	// with RestartCount it answers "why did traefik restart at noon" without an SSH session.
	OOMKilled bool `json:"oomKilled"`
	// MemLimitBytes is the container's limit, nil when unlimited — the denominator OOMKilled needs.
	// Docker itself says 0 for "no limit"; that is normalized to nil here so the wire carries ONE
	// encoding of the fact (rule 2: a tri-state is a pointer, and its nil must mean something).
	MemLimitBytes *int64 `json:"memLimitBytes"`
}

// ControlView is what GET /api/control/runtime answers.
type ControlView struct {
	Containers []ControlContainer `json:"containers"`
	// Reachable: false means docker did not answer — every field above is "unknown", never "empty".
	Reachable bool `json:"reachable"`
}

// ControlRuntime lists the control stack's containers. Same probes DeploymentRuntime uses, scoped
// by the pinned project label.
func ControlRuntime(r exec.Runner) ControlView {
	out := ControlView{Containers: []ControlContainer{}}
	ids, ok := idsByLabel(r, "com.docker.compose.project="+ControlProject)
	if !ok {
		return out
	}
	out.Reachable = true
	for _, raw := range inspectIDs(r, ids) {
		c := ControlContainer{ContainerInfo: toContainer(raw, "")}
		if raw.State != nil && raw.State.OOMKilled != nil {
			c.OOMKilled = *raw.State.OOMKilled
		}
		if raw.HostConfig != nil && raw.HostConfig.Memory != nil && *raw.HostConfig.Memory > 0 {
			c.MemLimitBytes = raw.HostConfig.Memory
		}
		out.Containers = append(out.Containers, c)
	}
	sort.SliceStable(out.Containers, func(i, j int) bool {
		a, b := "", ""
		if out.Containers[i].Service != nil {
			a = *out.Containers[i].Service
		}
		if out.Containers[j].Service != nil {
			b = *out.Containers[j].Service
		}
		if a != b {
			return a < b
		}
		return out.Containers[i].Name < out.Containers[j].Name
	})
	return out
}

// ControlUI is "hearth" when the control stack's advanced-ui container carries the hearth label,
// else "". Read from the running container: the service name is the same in both container modes.
func ControlUI(r exec.Runner) string {
	ids, _ := idsByLabel(r, "com.docker.compose.project="+ControlProject)
	for _, raw := range inspectIDs(r, ids) {
		if raw.Config != nil && raw.Config.Labels["com.docker.compose.service"] == "advanced-ui" {
			return raw.Config.Labels[initctl.UILabel]
		}
	}
	return ""
}

// LokiPushURL is the URL deploys put in every injected logging block. It is the
// `pstack.logging.push-url` label that `pstack init --logging loki` renders onto the control stack's
// loki service, read from the container the way DetectChallenge reads Traefik's flags. "" means
// logging is off: docker did not answer, or no control container is the loki service with the label.
//
// `-a` (idsByLabel) is deliberate: a Loki that is restarting must not flip deploys between injected
// and not. `pstack logging off` re-runs init, whose `up --remove-orphans` removes the container, so
// it stops being found.
func LokiPushURL(r exec.Runner) string {
	// nil when docker did not answer, and inspectIDs of nil asks nothing.
	ids, _ := idsByLabel(r, "com.docker.compose.project="+ControlProject)
	for _, raw := range inspectIDs(r, ids) {
		if raw.Config == nil || raw.Config.Labels["com.docker.compose.service"] != "loki" {
			continue
		}
		if push := raw.Config.Labels[initctl.PushURLLabel]; push != "" {
			return push
		}
	}
	return ""
}

// LokiQueryIP is the control loki container's address on the control stack's `logs` network, where
// pstack reads the query API. An address, never the name `loki`: pstack also sits on preview-ingress
// and preview-shared, where any preview service named `loki` answers to that name.
// reachable=false: docker did not answer. found=false: no loki container (logging off). ip "":
// found, but not running or not on the network.
func LokiQueryIP(r exec.Runner) (ip string, found, reachable bool) {
	ids, ok := idsByLabel(r, "com.docker.compose.project="+ControlProject)
	if !ok {
		return "", false, false
	}
	for _, raw := range inspectIDs(r, ids) {
		// The name too: labels are a preview's to set, and docker gives a name to one container only.
		if raw.Config == nil || raw.Config.Labels["com.docker.compose.service"] != "loki" || raw.Name != "/"+ControlProject+"-loki-1" {
			continue
		}
		if raw.NetworkSettings != nil {
			if n := raw.NetworkSettings.Networks[ControlProject+"_logs"]; n != nil {
				return n.IPAddress, true, true
			}
		}
		return "", true, true
	}
	return "", false, true
}

// GrafanaOn reports whether the control project has a `grafana` container. `-a`, as LokiPushURL: a
// Grafana that is restarting is still this host's, and `pstack logging off` removes the container.
func GrafanaOn(r exec.Runner) bool {
	on, _ := GrafanaOnChecked(r)
	return on
}

// GrafanaOnChecked is GrafanaOn plus an ok flag, false when docker did not answer, so a caller that
// polls on a timer (server.go's reindexLoop) can keep its last known value instead of flipping to
// off on one missed `docker ps`.
func GrafanaOnChecked(r exec.Runner) (on bool, ok bool) {
	// nil when docker did not answer, and inspectIDs of nil asks nothing.
	ids, ok := idsByLabel(r, "com.docker.compose.project="+ControlProject)
	if !ok {
		return false, false
	}
	for _, raw := range inspectIDs(r, ids) {
		if raw.Config != nil && raw.Config.Labels["com.docker.compose.service"] == "grafana" {
			return true, true
		}
	}
	return false, true
}

// The three ways RestartControlService refuses, for the route to map onto statuses.
var (
	ErrRestartSelf = errors.New(`refusing to restart "pstack": it is the container answering this request. Recreating it kills the operation in flight, and if its image is broken, the thing that could repair this host dies with it. Restart it from the host: docker compose -p pstack-control restart pstack`)
	ErrNoDocker    = errors.New("docker did not answer")
	ErrNoService   = errors.New("no such control service")
)

// RestartControlService restarts one control-stack container by its compose service name and
// returns the container's name. `pstack` is refused — see the package comment.
func RestartControlService(r exec.Runner, service string) (string, error) {
	if service == selfService {
		return "", ErrRestartSelf
	}
	view := ControlRuntime(r)
	if !view.Reachable {
		return "", ErrNoDocker
	}
	for _, c := range view.Containers {
		if c.Service != nil && *c.Service == service {
			res := r.Run("docker restart "+shq(c.ID), exec.RunOptions{Label: "docker restart"})
			if !res.OK {
				return "", errors.New("docker restart failed: " + strings.TrimSpace(res.Stderr))
			}
			return c.Name, nil
		}
	}
	return "", ErrNoService
}
