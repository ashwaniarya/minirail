package build

import (
	"fmt"
	"strings"

	"minirail/internal/apps"
)

// localRegistry is not a real registry. Tagging images with it makes Docker
// try to pull from that host (on a Mac that is often AirPlay on port 5000).
const localRegistry = "localhost:5000"

// ImageRef is the tag used for an app image.
// An empty registry, or the local placeholder, stays on this machine as
// minirail/<app>:<sha>. Any other registry is pushed and pulled by that name.
func ImageRef(registry, appName, sha string) string {
	if registry != "" && registry != localRegistry {
		return fmt.Sprintf("%s/%s:%s", registry, appName, sha)
	}
	return fmt.Sprintf("minirail/%s:%s", appName, sha)
}

// DeployedImageRef is the image behind one deployed version of an app. A pulled image
// is pinned by digest, so a moved tag cannot change it when the app is only recreated.
func DeployedImageRef(registry string, app apps.App, version string) string {
	if app.Image == "" {
		return ImageRef(registry, app.Name, version)
	}
	name, _, _ := strings.Cut(app.Image, "@")
	return name + "@" + version
}
