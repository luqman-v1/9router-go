package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/urfave/cli/v2"
	"go.uber.org/fx"

	"9router/proxy/internal/app"
	"9router/proxy/internal/daemon"
	proxylog "9router/proxy/internal/log"
	"9router/proxy/internal/shutdown"
	"9router/proxy/internal/updater"
)

// Windows shows the icon linked from rsrc_windows_amd64.syso. Regenerate it when
// the logo changes.
//
//go:generate go run github.com/tc-hib/go-winres@v0.3.3 simply --arch amd64 --manifest none --icon ../../web/public/icons/icon-512.png

func binaryName() string {
	if base := filepath.Base(os.Args[0]); strings.HasPrefix(base, "opencode-go") {
		return "opencode-go"
	}
	return "9router-go"
}

func guideMisplacedRootFlag(_ *cli.Context, err error, isSubcommand bool) error {
	if !isSubcommand {
		return err
	}
	msg := err.Error()
	const prefix = "flag provided but not defined: -"
	if !strings.HasPrefix(msg, prefix) {
		return err
	}
	name := strings.TrimPrefix(msg, prefix)
	// Only flags that genuinely exist at the root are worth rewriting; a real
	// typo keeps urfave's message and its suggestions.
	if !rootFlagNames[name] {
		return err
	}
	return fmt.Errorf("%s is a global flag — put it before the sub-command: %s --%s=... %s",
		name, binaryName(), name, "<command>")
}

var rootFlagNames = map[string]bool{
	"rtk":                 true,
	"caveman":             true,
	"ponytail":            true,
	"adhd":                true,
	"auto-update":         true,
	"no-injection-guard":  true,
	daemon.BackgroundName: true,
}

func main() {
	self := binaryName()
	app := newApp(self)
	if err := app.Run(os.Args); err != nil {
		log.Fatal(err)
	}
}

func installUsageGuidance(commands []*cli.Command) {
	for _, c := range commands {
		if c.OnUsageError == nil {
			c.OnUsageError = guideMisplacedRootFlag
		}
		installUsageGuidance(c.Subcommands)
	}
}

func newApp(self string) *cli.App {
	app := buildApp(self)
	installUsageGuidance(app.Commands)
	return app
}
func buildApp(self string) *cli.App {
	return &cli.App{
		Name:  self,
		Usage: "AI API proxy gateway with token saver features",
		// A root flag placed after the sub-command is the single most common
		// mistake here: `9router-go start --rtk=false` is a typo for
		// `9router-go --rtk=false start`, and the stock message names a flag
		// that exists, which reads as though the binary lost it.
		OnUsageError: guideMisplacedRootFlag,
		Flags: []cli.Flag{
			&cli.BoolFlag{
				Name:  "rtk",
				Value: os.Getenv("RTK_ENABLED") != "false",
				Usage: "enable RTK input compression (env: RTK_ENABLED)",
			},
			&cli.BoolFlag{
				Name:  "caveman",
				Value: os.Getenv("CAVEMAN_ENABLED") == "true",
				Usage: "enable Caveman terse output style (env: CAVEMAN_ENABLED)",
			},
			&cli.BoolFlag{
				Name:  "ponytail",
				Value: os.Getenv("PONYTAIL_ENABLED") == "true",
				Usage: "enable Ponytail lazy dev code style (env: PONYTAIL_ENABLED)",
			},
			&cli.BoolFlag{
				Name:  "adhd",
				Value: os.Getenv("ADHD_ENABLED") == "true",
				Usage: "enable I have ADHD action-first output style (env: ADHD_ENABLED)",
			},
			&cli.BoolFlag{
				Name:  "auto-update",
				Value: os.Getenv("AUTO_UPDATE") == "true",
				Usage: "automatically download and install updates if available (env: AUTO_UPDATE)",
			},
			&cli.BoolFlag{
				Name:  "no-injection-guard",
				Value: os.Getenv("INJECTION_GUARD_DISABLED") == "true",
				Usage: "disable the prompt-injection detector (on by default; env: INJECTION_GUARD_DISABLED)",
			},
			&cli.BoolFlag{
				Name:    daemon.BackgroundName,
				Aliases: []string{"d"},
				Usage:   "run as a background daemon: detaches from the terminal and returns (env: 9ROUTER_BACKGROUND)",
			},
		},
		Commands: []*cli.Command{
			dbCommand(),
			connectCommand(),
			{
				Name:  "version",
				Usage: "Display version details and check for updates",
				Action: func(cCtx *cli.Context) error {
					info, err := updater.CheckUpdate(cCtx.Context)
					if err != nil {
						fmt.Printf("9router-go version %s (%s/%s)\nUpdate check failed: %v\n", updater.CurrentVersion, runtime.GOOS, runtime.GOARCH, err)
						return nil
					}
					fmt.Printf("9router-go version %s (%s/%s)\n", info.CurrentVersion, info.OS, info.Arch)
					fmt.Printf("Latest version: %s\n", info.LatestVersion)
					if info.HasUpdate {
						fmt.Printf("\n🚀 NEW UPDATE AVAILABLE! (%s)\nNotes: %s\nRun '9router-go update' to install.\n", info.LatestVersion, info.ReleaseNotes)
					} else {
						fmt.Println("App is up to date.")
					}
					return nil
				},
			},
			{
				Name:  "update",
				Usage: "Check and perform self-update to the latest version",
				Action: func(cCtx *cli.Context) error {
					fmt.Printf("Checking for updates (current: %s)...\n", updater.CurrentVersion)
					info, err := updater.CheckUpdate(cCtx.Context)
					if err != nil {
						return fmt.Errorf("update check failed: %w", err)
					}
					if !info.HasUpdate {
						fmt.Printf("9router-go is already on the latest version (%s).\n", info.CurrentVersion)
						return nil
					}
					fmt.Printf("Downloading update v%s...\n", info.LatestVersion)
					if err := updater.PerformSelfUpdate(info.DownloadURL, info.SHA256); err != nil {
						return fmt.Errorf("update failed: %w", err)
					}
					fmt.Println("✅ 9router-go updated successfully!")
					return nil
				},
			},
			{
				Name:  "mitm",
				Usage: "Manage MITM proxy for CLI tool traffic interception",
				Subcommands: []*cli.Command{
					{
						Name:   "enable",
						Usage:  "Start MITM proxy (DNS redirect + TLS intercept on :443)",
						Action: mitmEnable,
					},
					{
						Name:   "disable",
						Usage:  "Stop MITM proxy and remove DNS entries",
						Action: mitmDisable,
					},
					{
						Name:   "status",
						Usage:  "Show MITM proxy status",
						Action: mitmStatus,
					},
				},
			},
			{
				Name:   "serve",
				Usage:  "Run the gateway in the foreground without the interactive menu",
				Action: runServer,
			},
			{
				Name:   "start",
				Usage:  "Start the gateway in the background and return (same as --background)",
				Action: startDetached,
			},
			{
				Name:   "stop",
				Usage:  "Stop the background gateway",
				Action: stopDetached,
			},
			{
				Name:   "restart",
				Usage:  "Restart the background gateway",
				Action: restartDetached,
			},
			{
				Name:   "status",
				Usage:  "Show whether the background gateway is running",
				Action: statusDetached,
			},
			doctorCommand(),
			benchCommand(),
			{
				Name:  "logs",
				Usage: "Print the tail of the background run log",
				Flags: []cli.Flag{
					&cli.IntFlag{Name: "lines", Aliases: []string{"n"}, Value: 40, Usage: "number of log lines to print"},
				},
				Action: logsDetached,
			},
			{
				Name:  "service",
				Usage: "Manage the gateway service: boot autostart plus start/stop/restart",
				Subcommands: []*cli.Command{
					{
						Name:  "install",
						Usage: "Install autostart (systemd user unit, launchd agent, OpenRC/runit service, cron @reboot, scheduled task, or Windows Run key)",
						Flags: []cli.Flag{
							&cli.StringFlag{Name: "backend", Usage: "force a backend: systemd, launchd, openrc, runit, cron, windows-task, windows-run"},
						},
						Action: serviceInstall,
					},
					{
						Name:   "uninstall",
						Usage:  "Remove the autostart entry",
						Action: serviceUninstall,
					},
					{
						Name:   "start",
						Usage:  "Start the supervised service now (falls back to background daemon)",
						Action: serviceStart,
					},
					{
						Name:   "stop",
						Usage:  "Stop the supervised service now, stays enabled for boot",
						Action: serviceStop,
					},
					{
						Name:   "restart",
						Usage:  "Restart the supervised service now",
						Action: serviceRestart,
					},
					{
						Name:   "status",
						Usage:  "Show the autostart entry in effect",
						Action: serviceStatus,
					},
				},
			},
		},
		Action: foregroundOrBackground,
	}
}

func foregroundOrBackground(cCtx *cli.Context) error {
	if args := cCtx.Args(); args.Len() > 0 {
		return unknownCommandError(args.Slice())
	}
	if cCtx.Bool(daemon.BackgroundName) {
		return startDetached(cCtx)
	}
	// On a terminal, bare `9router-go` offers the interface picker; without one
	// (service unit, container, pipe) it boots the server as before.
	if stdinIsTerminal() {
		return runMenu(cCtx)
	}
	return runServer(cCtx)
}

func unknownCommandError(args []string) error {
	return fmt.Errorf("unknown command %q — see '%s help'", args[0], binaryName())
}

func runServer(cCtx *cli.Context) error {
	if logPath := os.Getenv("LOG_FILE"); logPath != "" {
		// The sink itself owns rotation, retention and the periodic re-check,
		// so the file it hands back stays bounded for the process lifetime.
		if err := proxylog.OpenAppLogFile(logPath); err != nil {
			log.Printf("[config] warning: cannot open LOG_FILE=%s, using stderr: %v", logPath, err)
		}
		defer proxylog.CloseAppLogFile()
	}

	cliParams := app.NewCLIParams(cCtx)

	fxApp := fx.New(
		app.AppModule,
		fx.Replace(cliParams),
		app.DefaultFxLogger(),
	)

	startCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := fxApp.Start(startCtx); err != nil {
		return err
	}

	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)

	// A daemon records its PID so `9router-go stop|status|restart` can find it
	// after the launching terminal is long gone.
	if daemon.IsBackgroundProcess() {
		daemon.RegisterPID()
		defer daemon.UnregisterPID()
	}

	select {
	case <-signals: // ^C or a supervisor's SIGTERM
	case <-shutdown.StopRequested():
		// The dashboard shutdown button and the updater's restart hook both
		// land here. Windows cannot raise SIGTERM on itself, so this request
		// channel is the only portable way to stop this process.
	}

	// A second signal force-quits immediately (e.g. a stream stuck mid-drain).
	go func() {
		<-signals
		fmt.Fprintln(os.Stdout, "\n  Force quitting...")
		os.Exit(1)
	}()

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer stopCancel()
	stopErr := fxApp.Stop(stopCtx)

	// The listener is closed now, so a restart hook can bind the same port.
	shutdown.RunAfterStop()
	return stopErr
}
