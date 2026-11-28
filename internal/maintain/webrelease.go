package maintain

import (
	"slices"

	"github.com/stopyellingatme/spinup/internal/deploy"
	"github.com/stopyellingatme/spinup/internal/ui"
)

// WebReleaseTry is the Try line of RefuseWebRelease.
const WebReleaseTry = "run spinup deploy first"

// WebReleaseStep is the plan step of a flow that calls RefuseWebRelease. A plan
// does not read the VM, so it names the check instead of its result.
const WebReleaseStep = "Read the live release and stop if it has a web container (Try: " + WebReleaseTry + ")"

// RefuseWebRelease fails when the live release holds a web image (ADR 0041
// §15.1). Such a release is from before the Node removal. Its Caddyfile sends
// the pages and /version to the web container, and this spinup cannot restart
// that container. pg maintenance and an in-place restore call it after they
// read release.json and before they stop a container. action names the flow,
// for example "upgrade PostgreSQL".
func RefuseWebRelease(rel deploy.Release, action string) error {
	if !slices.ContainsFunc(rel.Images, func(i deploy.Image) bool { return i.Service == "web" }) {
		return nil
	}
	return &ui.Error{
		What: "Cannot " + action,
		Why:  "the live release " + rel.Release + " has a web container. The VM still runs a release from before the Node removal, and this spinup cannot restart its web container",
		Try:  WebReleaseTry,
	}
}
