package build

import "fmt"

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
