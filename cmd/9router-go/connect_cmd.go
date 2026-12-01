package main

import (
	"fmt"
	"os"

	"github.com/urfave/cli/v2"

	"9router/proxy/internal/clientconfig"
)

// connectCommand is the `connect` subcommand: point the local CLI tools at a
// 9router server. It logs in, reuses or creates an API key, reads the model
// choices the operator already made on the server, and writes each selected
// client's own config file.
//
// The command owns no behaviour — internal/clientconfig sequences the pieces
// that already exist (URL validation, the redirect policy, the password prompt,
// the nine adapters). What it owns is the flag table and the exit codes.
func connectCommand() *cli.Command {
	return &cli.Command{
		Name:      "connect",
		Usage:     "Point the local CLI tools at a 9router server",
		ArgsUsage: "<server-url>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "tools", Value: "claude", Usage: "comma-separated client ids, or \"all\""},
			&cli.BoolFlag{Name: "save", Usage: "save the dashboard password to <data-dir>/connect.env (plain text, mode 600)"},
			&cli.StringFlag{Name: "key-name", Usage: "API key to reuse or create (default: cli-<hostname>)"},
			&cli.StringFlag{Name: "api-key", Usage: "use this API key and skip the login"},
			&cli.StringFlag{Name: "model", Usage: "model id for the selected clients"},
			&cli.StringFlag{Name: "fable", Usage: "Claude Code fable-tier model"},
			&cli.StringFlag{Name: "opus", Usage: "Claude Code opus-tier model"},
			&cli.StringFlag{Name: "sonnet", Usage: "Claude Code sonnet-tier model"},
			&cli.StringFlag{Name: "haiku", Usage: "Claude Code haiku-tier model"},
			&cli.BoolFlag{Name: "print-env", Usage: "print the shell exports for the selected clients"},
			&cli.BoolFlag{Name: "reset", Usage: "remove what a previous connect wrote instead of connecting"},
			&cli.BoolFlag{Name: "dry-run", Usage: "show what would be written; make no request and write nothing"},
			&cli.BoolFlag{Name: "allow-insecure", Usage: "allow plaintext HTTP to a loopback host only"},
		},
		Action: connectRun,
	}
}

func connectRun(cCtx *cli.Context) error {
	out := cCtx.App.Writer
	if out == nil {
		out = os.Stdout
	}
	report, err := clientconfig.RunConnect(connectArgv(cCtx), clientconfig.ConnectOptions{
		Context:       cCtx.Context,
		Out:           out,
		DryRun:        cCtx.Bool("dry-run"),
		AllowInsecure: cCtx.Bool("allow-insecure"),
	})
	_, _ = fmt.Fprint(out, report.Summary())
	if err != nil {
		return err
	}
	_, _ = fmt.Fprint(out, "   Restart the tools for the change to take effect\n")
	if cCtx.Bool("print-env") {
		_, _ = fmt.Fprintf(out, "   export OPENAI_BASE_URL=%s\n", report.BaseURL)
	}
	_, _ = fmt.Fprintf(out, "   Undo with: 9router connect --reset --tools %s\n", cCtx.String("tools"))
	return nil
}

// connectArgv rebuilds the option list internal/clientconfig parses, so the
// flag table stays in exactly one place — the urfave definition above.
func connectArgv(cCtx *cli.Context) []string {
	var args []string
	if cCtx.Bool("reset") {
		args = append(args, "--reset")
	}
	if cCtx.Bool("save") {
		args = append(args, "--save")
	}
	add := func(name, value string) {
		if value != "" {
			args = append(args, "--"+name, value)
		}
	}
	add("tools", cCtx.String("tools"))
	add("model", cCtx.String("model"))
	add("api-key", cCtx.String("api-key"))
	add("key-name", cCtx.String("key-name"))
	for _, tier := range []string{"fable", "opus", "sonnet", "haiku"} {
		add(tier, cCtx.String(tier))
	}
	if url := cCtx.Args().First(); url != "" {
		args = append(args, url)
	}
	return args
}
