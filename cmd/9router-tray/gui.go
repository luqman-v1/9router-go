//go:build windows || tray

package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/getlantern/systray"

	"9router/proxy/internal/tray"
)

//go:embed tray.ico
var trayIcon []byte

type trayBranding struct {
	Title string
}

func loadTrayBranding(port int) trayBranding {
	if port <= 0 {
		return trayBranding{Title: defaultTrayTitle}
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/settings", port))
	if err != nil {
		return trayBranding{Title: defaultTrayTitle}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return trayBranding{Title: defaultTrayTitle}
	}
	var settings struct {
		TrayAppName string `json:"trayAppName"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&settings); err != nil {
		return trayBranding{Title: defaultTrayTitle}
	}
	if strings.TrimSpace(settings.TrayAppName) == "" {
		return trayBranding{Title: defaultTrayTitle}
	}
	return trayBranding{Title: settings.TrayAppName}
}

type menu struct {
	status    *systray.MenuItem
	start     *systray.MenuItem
	stop      *systray.MenuItem
	autostart *systray.MenuItem
}

const defaultTrayTitle = "9Router Go"

func runGUI(actions tray.Actions, port int) error {
	systray.Run(func() {
		systray.SetIcon(trayIcon)
		branding := loadTrayBranding(port)
		systray.SetTitle(branding.Title)
		go runMenu(actions, port, branding.Title)
	}, func() {
		// Quit Tray: release the icon and return. Deliberately empty — C4 says
		// quitting the tray must not touch the gateway, and the daemon has
		// already been released by whoever started it, so there is no handle
		// here to close.
	})
	return nil
}

func runMenu(actions tray.Actions, port int, title string) {
	m := &menu{
		status: systray.AddMenuItem(title, ""),
		start:  systray.AddMenuItem("Start Gateway", ""),
		stop:   systray.AddMenuItem("Stop Gateway", ""),
		// A real checkbox rather than a "✓ " prefix: the prefix is a picture of
		// a checkbox that the OS will not toggle, and users click it expecting
		// the check to move. AddMenuItemCheckbox is checkable on Windows and
		// macOS; on Linux it is the same call, and the checked state still
		// renders through Check/Uncheck.
		autostart: systray.AddMenuItemCheckbox("Enable Auto-start", "", false),
	}
	m.status.Disable()

	open := systray.AddMenuItem("Open Dashboard", "")
	quit := systray.AddMenuItem("Quit Tray", "")

	go func() {
		for range open.ClickedCh {
			openDashboard(port)
		}
	}()
	go func() {
		for range m.start.ClickedCh {
			report(actions.Start())
			refresh(m, actions)
		}
	}()
	go func() {
		for range m.stop.ClickedCh {
			report(actions.Stop())
			refresh(m, actions)
		}
	}()
	go func() {
		for range m.autostart.ClickedCh {
			// Read the installed state again rather than trusting the checkbox:
			// the entry may have changed via the CLI since the last refresh.
			// The checkbox is the user's intent, the service is the truth, and
			// when they disagree the service wins and the box snaps back.
			report(actions.SetAutostart(!actions.AutostartEnabled()))
			refresh(m, actions)
		}
	}()
	go func() {
		for range quit.ClickedCh {
			systray.Quit()
			return
		}
	}()

	refresh(m, actions)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for range ticker.C {
		refresh(m, actions)
	}
}

func refresh(m *menu, actions tray.Actions) {
	snap := actions.Snapshot()
	systray.SetTooltip(snap.Title())
	m.status.SetTitle(snap.Title())

	// Start is offered only from Stopped. Offering it from Unknown is how the
	// user gets ErrAlreadyRunning for a click they did not cause (C5).
	if snap.CanStart() {
		m.start.Show()
		m.start.Enable()
	} else {
		m.start.Hide()
	}

	// Stop is offered only with a verified PID. Whether it will actually run is
	// DecideStop's question, answered on click — the item stays visible so the
	// refusal can be explained rather than the option silently vanishing.
	if snap.CanStop() {
		m.stop.Show()
		m.stop.Enable()
	} else {
		m.stop.Hide()
	}

	// The checkbox reflects what is installed, not what was last clicked: a
	// failed install leaves the box where the service actually is.
	if actions.AutostartEnabled() {
		m.autostart.Check()
	} else {
		m.autostart.Uncheck()
	}
}

func openDashboard(port int) {
	url := fmt.Sprintf("http://127.0.0.1:%d/dashboard", port)
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}
