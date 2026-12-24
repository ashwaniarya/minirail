package build

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"minirail/internal/apps"
)

var (
	urlLoginPattern = regexp.MustCompile(`://[^/\s@]+@`)
	urlQueryPattern = regexp.MustCompile(`(://[^\s?"']+)\?[^\s"']+`)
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

// RecordImageDeploy lists the deploy of a ready-made image with the app's builds. It returns
// the failure as the page shows it, without credentials.
func (b *Builder) RecordImageDeploy(appName, digest string, startedAt time.Time, deployErr error) string {
	record := &BuildRecord{
		AppName:    appName,
		SHA:        digest,
		Status:     StatusSucceeded,
		StartedAt:  startedAt,
		FinishedAt: time.Now(),
	}
	if deployErr != nil {
		record.Status = StatusFailed
		record.Error = trimBuildLog(b.withoutCredentials(deployErr.Error()))
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.builds[buildKey(appName, digest)] = record
	b.pruneBuilds(appName)
	return record.Error
}

// withoutCredentials also cuts URL queries: registries redirect to signed download links.
func (b *Builder) withoutCredentials(text string) string {
	if b.RegistryPass != "" {
		text = strings.ReplaceAll(text, b.RegistryPass, "[hidden]")
	}
	text = urlLoginPattern.ReplaceAllString(text, "://")
	return urlQueryPattern.ReplaceAllString(text, "$1?[hidden]")
}
