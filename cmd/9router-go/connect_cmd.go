package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v2"

	"9router/proxy/internal/clientconfig"
)

func connectCommand() *cli.Command {
	return &cli.Command{
		Name:      "connect",
		Usage:     "Point the local CLI tools at a 9router server",
		ArgsUsage: "<server-url>",
		// The argv is parsed by internal/clientconfig, not by urfave: that
		// parser accepts the flags on either side of the URL, which is how the
		// command is documented (`connect <url> --allow-insecure`) and how
		// every other CLI is typed. SkipFlagParsing keeps urfave from
		// reordering them into <flags> <url>.
		SkipFlagParsing: true,
		Action:          connectRun,
	}
}

const connectUsage = `   --tools value          comma-separated client ids, or "all" (default: "claude")
   --save                 save the dashboard password to <data-dir>/connect.env (plain text, mode 600)
   --key-name value       API key to reuse or create (default: cli-<hostname>)
   --api-key value        use this API key and skip the login
   --model value          model id for the selected clients
   --fable value          Claude Code fable-tier model
   --opus value           Claude Code opus-tier model
   --sonnet value         Claude Code sonnet-tier model
   --haiku value          Claude Code haiku-tier model
   --print-env            print the shell exports for the selected clients
   --reset                remove what a previous connect wrote instead of connecting
   --dry-run              show what would be written; make no request and write nothing
   --allow-insecure       allow plaintext HTTP to a loopback host only
   --help, -h             show help
`

func connectArgv(cCtx *cli.Context) []string {
	return cCtx.Args().Slice()
}

func connectRun(cCtx *cli.Context) error {
	out := cCtx.App.Writer
	if out == nil {
		out = os.Stdout
	}
	argv := connectArgv(cCtx)
	if hasConnectFlag(argv, "help") || hasConnectFlag(argv, "h") {
		_, _ = fmt.Fprint(out, "9router connect <server-url> [options]\n\n"+connectUsage)
		return nil
	}
	report, err := clientconfig.RunConnect(argv, clientconfig.ConnectOptions{
		Context: cCtx.Context,
		Out:     out,
		DryRun:  hasConnectFlag(argv, "dry-run"),
	})
	_, _ = fmt.Fprint(out, report.Summary())
	if err != nil {
		// main.go maps a returned error to exit 1, which is what a script
		// checks; cli.Exit would print the message a second time.
		return err
	}
	if hasConnectFlag(argv, "reset") {
		return nil
	}
	_, _ = fmt.Fprint(out, "   Restart the tools for the change to take effect\n")
	if hasConnectFlag(argv, "print-env") {
		_, _ = fmt.Fprintf(out, "   export OPENAI_BASE_URL=%s\n", report.BaseURL)
	}
	_, _ = fmt.Fprintf(out, "   Undo with: 9router connect --reset --tools %s\n", connectFlagValue(argv, "tools", "claude"))
	return nil
}

func hasConnectFlag(argv []string, name string) bool {
	for _, a := range argv {
		if a == "--"+name || (len(name) == 1 && a == "-"+name) {
			return true
		}
	}
	return false
}

func connectFlagValue(argv []string, name, fallback string) string {
	for i, a := range argv {
		if a != "--"+name || i+1 >= len(argv) {
			continue
		}
		if v := argv[i+1]; !strings.HasPrefix(v, "-") {
			return v
		}
	}
	return fallback
}
