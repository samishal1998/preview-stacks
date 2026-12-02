package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/samishal1998/preview-stacks/packages/pstack/internal/terminal"
	"github.com/samishal1998/preview-stacks/packages/pstack/internal/version"
)

const sshUsage = "usage: pstack ssh <hostname> | --stack <deployment> (--app <service> | --container <name>)   [--shell sh]"

// sshCmd is `pstack ssh`: argv and the exit code. Which container, and the socket, are
// internal/terminal's.
func sshCmd(args *Parsed, ios IO) *Exit {
	host := args.Sub
	switch {
	case args.Arg != "", (host == "") == (args.Stack == ""), host != "" && args.App != "",
		host == "" && args.App == "" && args.Container == "":
		return fail(sshUsage)
	case args.Shell != "" && !terminal.IsShell(args.Shell):
		return fail("--shell must be one of: " + strings.Join(terminal.Shells, ", "))
	}
	base, token, ex := apiBaseAnyRole(ios.Env)
	if ex != nil {
		return ex
	}
	get := func(path string, out any) error {
		status, body, err := apiCall("GET", base+path, token, nil, nil)
		if err != nil {
			return err
		}
		if status < 200 || status > 299 {
			return errors.New(apiError(status, body))
		}
		return json.Unmarshal(body, out)
	}
	dep, container, err := terminal.Resolve(get, terminal.Target{Host: host, Stack: args.Stack, App: args.App, Container: args.Container})
	if err != nil {
		return &Exit{Code: ExitFailed, Msg: err.Error()}
	}
	code, err := terminal.Attach(context.Background(), base, token, "pstack/"+version.Get(), dep, container, args.Shell, ios.Stdin, ios.Stdout, ios.Stderr)
	if err != nil {
		return &Exit{Code: ExitFailed, Msg: err.Error()}
	}
	if code != 0 {
		return &Exit{Code: code} // the remote shell's own status, with nothing of ours to add
	}
	return nil
}
