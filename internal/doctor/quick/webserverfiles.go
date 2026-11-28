package quick

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/stopyellingatme/spinup/internal/doctor"
	"github.com/stopyellingatme/spinup/internal/webtool"
)

// The check web-server-files (ADR 0041 section 10). The web app is an
// adapter-static SPA that the Go binary serves, so a SvelteKit server file
// never runs. The check finds these files and the quarantine directory
// web/node-removed/ that the remove-Node codemod writes. The finder is in
// internal/webtool, so spinup build can use it with no doctor check.
//
// The quick run (spinup dev) fails only on the server files under web/src,
// because they break the web app. Vite never reads web/node-removed/, so the
// quick run only warns about it. The user can then run spinup dev to check the
// ported app before the quarantine is deleted. The full run (spinup doctor)
// fails on both.

// ServerFilesTry is the Try line of every failure of the check.
const ServerFilesTry = webtool.ServerFilesTry

func init() {
	doctor.Register(doctor.Check{ID: "web-server-files", Title: "Web server files", Scope: doctor.Local, Quick: true, Run: webServerFiles})
}

func webServerFiles(_ context.Context, c *doctor.Context) doctor.Result {
	if c.Root == "" || !web(c) {
		return skip()
	}
	found, err := webtool.FindServerFiles(filepath.Join(c.Root, "web"))
	if err != nil {
		return fail(fmt.Sprintf("cannot inspect web/ for server files: %v", err), "check the permissions of web/ and repeat spinup doctor")
	}
	quarantine := false
	if c.Quick {
		found, quarantine = webtool.WithoutQuarantine(found)
	}
	if len(found) > 0 {
		return fail(webtool.ServerFilesMessage(found), ServerFilesTry)
	}
	if quarantine {
		return doctor.Result{Status: doctor.Warn, Message: "web/node-removed/ holds the server files of the old app. Vite does not read it. Delete it when the app works", Try: ServerFilesTry}
	}
	return doctor.Result{Status: doctor.OK, Message: "web/ has no server files"}
}

// ServerFiles returns the server files under root/web/src (see webtool.ServerFiles).
func ServerFiles(root string) ([]string, error) {
	return webtool.ServerFiles(root)
}
