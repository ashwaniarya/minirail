package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"minirail/internal/apps"
	"minirail/internal/pg"
)

const (
	LabelManagedBy = "minirail.managed"
	LabelApp       = "minirail.app"
	LabelType      = "minirail.type"
	LabelSHA       = "minirail.sha"
	LabelPostgres  = "minirail.postgres"
	// NetworkName is the platform network. Caddy and Postgres live on it;
	// each project gets its own network (appNetwork) so projects cannot reach each other.
	NetworkName      = "minirail"
	appNetworkPrefix = "minirail-net-"
	// DefaultCPULimit is one CPU. 0.1 starves a real app on a small VPS.
	// APP_CPU_LIMIT overrides it (Docker's --cpus value, for example "0.5" or "2").
	DefaultCPULimit = "1"
	// DefaultMemoryLimit is the per-app memory cap. APP_MEMORY_LIMIT overrides it ("512m", "1g").
	DefaultMemoryLimit  = "512m"
	minMemoryLimitBytes = 64 << 20
	pidsLimit           = "512"
	// StopTimeout is how long an app may take to shut down before it is killed. A worker can be
	// a database writing its last checkpoint; a web app gets less, its visitors wait meanwhile.
	StopTimeout    = 60 * time.Second
	webStopTimeout = 10 * time.Second
)

var (
	memoryLimitPattern  = regexp.MustCompile(`^([1-9][0-9]*)([kmgKMG])$`)
	pulledDigestPattern = regexp.MustCompile(`(?m)^Digest: (sha256:[0-9a-f]{64})\s*$`)
)

// ValidateMemoryLimit accepts an empty value (default) or digits plus k, m or g, at least 64m.
func ValidateMemoryLimit(limit string) error {
	if limit == "" {
		return nil
	}
	match := memoryLimitPattern.FindStringSubmatch(limit)
	if match == nil {
		return fmt.Errorf("invalid APP_MEMORY_LIMIT %q: use digits plus k, m or g, for example 512m or 1g", limit)
	}
	amount, err := strconv.ParseUint(match[1], 10, 32)
	if err != nil {
		return fmt.Errorf("invalid APP_MEMORY_LIMIT %q: %w", limit, err)
	}
	unitBytes := map[string]uint64{"k": 1 << 10, "m": 1 << 20, "g": 1 << 30}[strings.ToLower(match[2])]
	if amount*unitBytes < minMemoryLimitBytes {
		return fmt.Errorf("invalid APP_MEMORY_LIMIT %q: minimum is 64m", limit)
	}
	return nil
}

// CLI manages Docker containers using the docker CLI.
type CLI struct {
	Registry          string
	RegistryUser      string
	RegistryPass      string
	PostgresURL       string
	UsePublishedPorts bool
	// CPULimit is the Docker --cpus value for each app container.
	CPULimit string
	// MemoryLimit is the Docker --memory value for each app container.
	MemoryLimit string
}

// NewCLI creates a Docker CLI manager.
func NewCLI(registry, registryUser, registryPass, pgURL string, usePublishedPorts bool) (*CLI, error) {
	ctx := context.Background()
	if err := ensureNetwork(ctx, NetworkName); err != nil {
		return nil, err
	}

	cli := &CLI{
		Registry:          registry,
		RegistryUser:      registryUser,
		RegistryPass:      registryPass,
		PostgresURL:       pgURL,
		UsePublishedPorts: usePublishedPorts,
	}
	cli.reconnectPlatform(ctx)
	return cli, nil
}

// appNetwork keeps solo apps on minirail-net-<app>. Project networks carry an
// underscore, which app names cannot hold, so app "x" and project "x" never share one.
func appNetwork(app apps.App) string {
	if app.Project != "" {
		return appNetworkPrefix + "project_" + app.Project
	}
	return appNetworkPrefix + app.Name
}

var dockerExec = func(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	if extraEnv != nil {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	return cmd.CombinedOutput()
}

func runDocker(ctx context.Context, args ...string) (string, error) {
	output, err := dockerExec(ctx, nil, args...)
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", strings.Join(args[:2], " "), err, output)
	}
	return strings.TrimSpace(string(output)), nil
}

func ensureNetwork(ctx context.Context, network string) error {
	if _, err := runDocker(ctx, "network", "inspect", network); err == nil {
		return nil
	}
	_, err := runDocker(ctx, "network", "create", network)
	return err
}

// platformContainer finds the Caddy or Postgres container by its compose
// service name, so the local and VPS stacks need no extra configuration.
func platformContainer(ctx context.Context, service string) string {
	listing, _ := runDocker(ctx, "ps",
		"--filter", "network="+NetworkName,
		"--filter", "label=com.docker.compose.service="+service,
		"--format", fmt.Sprintf(`{{.Names}}\t{{.Label "%s"}}`, LabelManagedBy),
	)
	return pickPlatformContainer(listing)
}

// pickPlatformContainer skips app containers: an image can carry a forged
// compose label, but only minirail sets the managed label at run time.
func pickPlatformContainer(listing string) string {
	for _, line := range strings.Split(listing, "\n") {
		name, managed, _ := strings.Cut(line, "\t")
		if name != "" && managed != "true" {
			return name
		}
	}
	return ""
}

func hasPlatformDatabase(env map[string]string) bool {
	parsed, err := url.Parse(env["DATABASE_URL"])
	return err == nil && parsed.Hostname() == pg.AppNetworkHost
}

func networkConnect(ctx context.Context, network, container string, options ...string) error {
	args := append([]string{"network", "connect"}, options...)
	_, err := runDocker(ctx, append(args, network, container)...)
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return err
	}
	return nil
}

// connectPlatform joins Caddy to a project network, and Postgres only when an
// app in the project has a platform database.
func connectPlatform(ctx context.Context, network string, needsPostgres bool) error {
	caddy := platformContainer(ctx, "caddy")
	if caddy == "" {
		return fmt.Errorf("no caddy container on network %s", NetworkName)
	}
	if err := networkConnect(ctx, network, caddy); err != nil {
		return err
	}
	postgres := platformContainer(ctx, "postgres")
	if !needsPostgres {
		if postgres != "" {
			runDocker(ctx, "network", "disconnect", network, postgres) // Ignore error if not connected
		}
		return nil
	}
	if postgres == "" {
		return fmt.Errorf("no postgres container on network %s", NetworkName)
	}
	return networkConnect(ctx, network, postgres, "--alias", pg.AppNetworkHost)
}

// otherAppsOnNetwork reports whether containers of apps other than appName sit
// on the network, and whether any of them has a platform database.
func otherAppsOnNetwork(ctx context.Context, network, appName string) (othersRemain, othersNeedPostgres bool, err error) {
	listing, err := runDocker(ctx, "ps", "-a",
		"--filter", "network="+network,
		"--filter", fmt.Sprintf("label=%s=true", LabelManagedBy),
		"--format", fmt.Sprintf(`{{.Label "%s"}}\t{{.Label "%s"}}`, LabelApp, LabelPostgres),
	)
	if err != nil {
		return false, false, err
	}
	for _, line := range strings.Split(listing, "\n") {
		otherApp, postgres, _ := strings.Cut(line, "\t")
		if otherApp == "" || otherApp == appName {
			continue
		}
		othersRemain = true
		othersNeedPostgres = othersNeedPostgres || postgres == "true"
	}
	return othersRemain, othersNeedPostgres, nil
}

// projectNetworks picks the project networks out of a docker ps .Networks
// value, skipping the platform network that pre-project containers sit on.
func projectNetworks(networks string) []string {
	var found []string
	for _, network := range strings.Split(networks, ",") {
		if strings.HasPrefix(network, appNetworkPrefix) {
			found = append(found, network)
		}
	}
	return found
}

// reconnectPlatform restores project network links at startup. Recreating the
// Caddy or Postgres container (compose up) drops every link made by hand.
func (c *CLI) reconnectPlatform(ctx context.Context) {
	listing, _ := runDocker(ctx, "ps", "-a",
		"--filter", fmt.Sprintf("label=%s=true", LabelManagedBy),
		"--format", fmt.Sprintf(`{{.Networks}}\t{{.Label "%s"}}`, LabelPostgres),
	)
	needsPostgres := map[string]bool{}
	for _, line := range strings.Split(listing, "\n") {
		networks, postgres, _ := strings.Cut(line, "\t")
		for _, network := range projectNetworks(networks) {
			needsPostgres[network] = needsPostgres[network] || postgres == "true"
		}
	}
	for network, postgres := range needsPostgres {
		connectPlatform(ctx, network, postgres) // best effort at startup
	}
}

// writeEnvFile writes env in docker --env-file format to a 0600 temp file so
// values stay out of the docker argv. Multi-line values cannot be expressed
// in that format; containerRunArgs passes those by name instead.
func writeEnvFile(env map[string]string) (string, error) {
	file, err := os.CreateTemp("", "minirail-env-*")
	if err != nil {
		return "", fmt.Errorf("create env file: %w", err)
	}
	defer file.Close()
	for key, value := range env {
		if strings.Contains(value, "\n") {
			continue
		}
		if _, err := fmt.Fprintf(file, "%s=%s\n", key, value); err != nil {
			os.Remove(file.Name())
			return "", fmt.Errorf("write env file: %w", err)
		}
	}
	return file.Name(), nil
}

// reservedClientEnvKey reports names that would steer the docker client itself
// when exported into its environment for a multi-line value.
func reservedClientEnvKey(key string) bool {
	switch key {
	case "PATH", "HOME", "USER", "SHELL", "TMPDIR", "XDG_CONFIG_HOME", "SSH_AUTH_SOCK", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy":
		return true
	}
	for _, prefix := range []string{"DOCKER_", "LD_", "DYLD_", "BUILDKIT_", "COMPOSE_", "CONTAINER_"} {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// CreateContainer creates and starts a container for the app.
func (c *CLI) CreateContainer(ctx context.Context, app apps.App, imageRef, deployedSHA string, env map[string]string) (string, error) {
	containerName := containerName(app.Name, app.Type)

	for key, value := range env {
		if strings.Contains(value, "\n") && reservedClientEnvKey(key) {
			return "", fmt.Errorf("env key %s is reserved and cannot hold a multi-line value", key)
		}
	}

	// shortcut: per-app locks; peers in one project can race on shared network setup, add a per-project lock if deploys collide
	network := appNetwork(app)
	if err := ensureNetwork(ctx, network); err != nil {
		return "", err
	}
	_, othersNeedPostgres, err := otherAppsOnNetwork(ctx, network, app.Name)
	if err != nil {
		return "", err
	}
	if err := connectPlatform(ctx, network, hasPlatformDatabase(env) || othersNeedPostgres); err != nil {
		return "", err
	}

	envFile, err := writeEnvFile(env)
	if err != nil {
		return "", err
	}
	defer os.Remove(envFile)

	// Create under a temporary name first: it validates image, env and flags
	// while the live container keeps serving.
	pendingName := containerName + "-pending"
	args := c.containerRunArgs(app, imageRef, deployedSHA, env, envFile)
	args = append([]string{"create"}, args[2:]...)
	args[slices.Index(args, "--name")+1] = pendingName

	var multilineEnv []string
	for key, value := range env {
		if strings.Contains(value, "\n") {
			multilineEnv = append(multilineEnv, key+"="+value)
		}
	}
	runDocker(ctx, "rm", "-f", pendingName) // leftover from an interrupted deploy
	output, err := dockerExec(ctx, multilineEnv, args...)
	if err != nil {
		runDocker(ctx, "rm", "-f", pendingName)
		return "", fmt.Errorf("docker create: %w: %s", err, output)
	}
	containerID := strings.TrimSpace(string(output))

	previousNetworks, _ := runDocker(ctx, "ps", "-a",
		"--filter", fmt.Sprintf("label=%s=true", LabelManagedBy),
		"--filter", fmt.Sprintf("label=%s=%s", LabelApp, app.Name),
		"--format", "{{.Networks}}",
	)
	// From here the app is down until the start below, so neither the caller's
	// shorter deadline nor a closed browser tab may interrupt the swap.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), StopTimeout+30*time.Second)
	defer cancel()
	c.RemoveContainer(ctx, containerName, app.Type) // absent on first deploy
	if _, err := runDocker(ctx, "rename", pendingName, containerName); err != nil {
		return "", err
	}
	if _, err := runDocker(ctx, "start", containerName); err != nil {
		return "", err
	}
	for _, previous := range projectNetworks(strings.ReplaceAll(previousNetworks, "\n", ",")) {
		if previous != network {
			releaseNetwork(ctx, previous, app.Name) // best effort: the new container already serves
		}
	}
	return containerID, nil
}

// RemoveContainer lets a container shut down cleanly, then removes it.
func (c *CLI) RemoveContainer(ctx context.Context, containerID string, appType apps.Type) error {
	timeout := StopTimeout
	if appType == apps.Web {
		timeout = webStopTimeout
	}
	runDocker(ctx, "stop", "-t", strconv.Itoa(int(timeout.Seconds())), containerID) // rm -f below reports what matters
	_, err := runDocker(ctx, "rm", "-f", containerID)
	return err
}

// ContainerSnapshot is the dashboard view of one app container.
type ContainerSnapshot struct {
	Name     string
	Status   string
	Restarts int
}

// ListAppContainerSnapshots returns name, status, and restart count for an app.
func (c *CLI) ListAppContainerSnapshots(ctx context.Context, appName string) ([]ContainerSnapshot, error) {
	ids, err := c.ListAppContainers(ctx, appName)
	if err != nil {
		return nil, err
	}

	snapshots := make([]ContainerSnapshot, 0, len(ids))
	for _, id := range ids {
		cmd := exec.CommandContext(ctx, "docker", "inspect",
			"--format", "{{.Name}}\t{{.State.Status}}\t{{.RestartCount}}", id)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("docker inspect: %w: %s", err, output)
		}
		parts := strings.Split(strings.TrimSpace(string(output)), "\t")
		if len(parts) != 3 {
			continue
		}
		restarts := 0
		fmt.Sscanf(parts[2], "%d", &restarts)
		snapshots = append(snapshots, ContainerSnapshot{
			Name:     strings.TrimPrefix(parts[0], "/"),
			Status:   parts[1],
			Restarts: restarts,
		})
	}
	return snapshots, nil
}

// ListAppContainers lists all containers for a specific app.
func (c *CLI) ListAppContainers(ctx context.Context, appName string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "docker", "ps", "-a",
		"--filter", fmt.Sprintf("label=%s=true", LabelManagedBy),
		"--filter", fmt.Sprintf("label=%s=%s", LabelApp, appName),
		"--format", "{{.ID}}",
	)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w: %s", err, output)
	}

	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return []string{}, nil
	}

	return lines, nil
}

// GetContainerLogs returns logs from a container.
func (c *CLI) GetContainerLogs(ctx context.Context, containerID string, follow bool) ([]byte, error) {
	args := []string{"logs"}
	if follow {
		args = append(args, "-f")
	}
	args = append(args, "--tail", "200", containerID)

	cmd := exec.CommandContext(ctx, "docker", args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker logs: %w", err)
	}

	return output, nil
}

// DeleteAllAppContainers removes all containers for an app, and each of its
// networks that no other app's container still uses.
func (c *CLI) DeleteAllAppContainers(ctx context.Context, appName string) error {
	listing, err := runDocker(ctx, "ps", "-a",
		"--filter", fmt.Sprintf("label=%s=true", LabelManagedBy),
		"--filter", fmt.Sprintf("label=%s=%s", LabelApp, appName),
		"--format", fmt.Sprintf(`{{.ID}}\t{{.Networks}}\t{{.Label "%s"}}`, LabelType),
	)
	if err != nil {
		return err
	}

	// The app's own network can outlive a move to another project.
	networks := []string{appNetwork(apps.App{Name: appName})}
	for _, line := range strings.Split(listing, "\n") {
		containerID, networksAndType, _ := strings.Cut(line, "\t")
		if containerID == "" {
			continue
		}
		attached, appType, _ := strings.Cut(networksAndType, "\t")
		if err := c.RemoveContainer(ctx, containerID, apps.Type(appType)); err != nil {
			return err
		}
		for _, network := range projectNetworks(attached) {
			if !slices.Contains(networks, network) {
				networks = append(networks, network)
			}
		}
	}

	for _, network := range networks {
		if err := releaseNetwork(ctx, network, appName); err != nil {
			return err
		}
	}

	return nil
}

// releaseNetwork is called once appName has left the network: remaining apps
// keep the platform links they need, and an emptied network is removed.
func releaseNetwork(ctx context.Context, network, appName string) error {
	othersRemain, othersNeedPostgres, err := otherAppsOnNetwork(ctx, network, appName)
	if err != nil {
		return err
	}
	if othersRemain {
		return connectPlatform(ctx, network, othersNeedPostgres)
	}
	for _, service := range []string{"caddy", "postgres"} {
		if container := platformContainer(ctx, service); container != "" {
			runDocker(ctx, "network", "disconnect", "-f", network, container) // Ignore error if not connected
		}
	}
	// An app created before per-app networks has none to remove.
	if _, err := runDocker(ctx, "network", "rm", network); err != nil && !strings.Contains(strings.ToLower(err.Error()), "no such network") && !strings.Contains(err.Error(), "not found") {
		return err
	}
	return nil
}

// GetContainerIP returns the IP address of a container in its app network.
func (c *CLI) GetContainerIP(ctx context.Context, containerID string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", "inspect",
		"--format", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}",
		containerID,
	)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker inspect: %w: %s", err, output)
	}

	ip := strings.TrimSpace(string(output))
	if ip == "" || ip == "<no value>" {
		return "", fmt.Errorf("container %s has no network address", containerID)
	}

	return ip, nil
}

// RestartContainer restarts a running container.
func (c *CLI) RestartContainer(ctx context.Context, containerID string) error {
	cmd := exec.CommandContext(ctx, "docker", "restart", containerID)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker restart: %w: %s", err, output)
	}
	return nil
}

func containerName(appName string, appType apps.Type) string {
	return fmt.Sprintf("minirail-%s-%s", appName, appType)
}

// containerRunArgs builds the docker run argv for one app container.
func (c *CLI) containerRunArgs(app apps.App, imageRef, deployedSHA string, env map[string]string, envFile string) []string {
	name := containerName(app.Name, app.Type)
	cpu := c.CPULimit
	if cpu == "" {
		cpu = DefaultCPULimit
	}
	memory := app.Memory
	if memory == "" {
		memory = c.MemoryLimit
	}
	if memory == "" {
		memory = DefaultMemoryLimit
	}
	args := []string{
		"run", "-d",
		"--name", name,
		"--network", appNetwork(app),
		"--restart", "unless-stopped",
		"--memory", memory,
		"--cpus", cpu,
		"--cap-drop=ALL",
		// Common images chown data dirs and drop to an unprivileged user at start.
		"--cap-add=NET_BIND_SERVICE",
		"--cap-add=CHOWN",
		"--cap-add=SETUID",
		"--cap-add=SETGID",
		"--cap-add=DAC_OVERRIDE",
		"--cap-add=FOWNER",
		"--security-opt", "no-new-privileges",
		"--pids-limit", pidsLimit,
		"--log-opt", "max-size=10m",
		"--log-opt", "max-file=3",
		"--label", fmt.Sprintf("%s=true", LabelManagedBy),
		"--label", fmt.Sprintf("%s=%s", LabelApp, app.Name),
		"--label", fmt.Sprintf("%s=%s", LabelType, app.Type),
		"--label", fmt.Sprintf("%s=%s", LabelSHA, deployedSHA),
		"--label", fmt.Sprintf("%s=%t", LabelPostgres, hasPlatformDatabase(env)),
	}
	for _, volume := range app.Volumes {
		name, mountPath, _ := strings.Cut(volume, ":")
		args = append(args, "-v", apps.VolumeName(app.Name, name)+":"+mountPath)
	}
	if app.Type == apps.Web {
		args = append(args, "-e", fmt.Sprintf("PORT=%d", app.Port))
	}
	if envFile != "" {
		args = append(args, "--env-file", envFile)
	}
	for key, value := range env {
		if strings.Contains(value, "\n") {
			args = append(args, "-e", key)
		}
	}
	// Published ports are only the broken-bridge fallback.
	// The default path is the container name on the app network.
	if app.Type == apps.Web && c.UsePublishedPorts {
		args = append(args, "-p", fmt.Sprintf("127.0.0.1::%d", app.Port))
	}
	return append(args, imageRef)
}

// ParseImageSHA extracts the SHA from an image reference.
func ParseImageSHA(imageRef string) string {
	parts := strings.Split(imageRef, ":")
	if len(parts) < 2 {
		return ""
	}
	return parts[len(parts)-1]
}

// PullImage pulls a Docker image and returns the digest it resolved to.
func (c *CLI) PullImage(ctx context.Context, imageRef string) (string, error) {
	// A public image must not depend on the private registry being up.
	if c.RegistryUser != "" && c.RegistryPass != "" && strings.HasPrefix(imageRef, c.Registry+"/") {
		loginCmd := exec.CommandContext(ctx, "docker", "login", "-u", c.RegistryUser, "--password-stdin", c.Registry)
		loginCmd.Stdin = bytes.NewReader([]byte(c.RegistryPass))
		if output, err := loginCmd.CombinedOutput(); err != nil {
			return "", fmt.Errorf("docker login: %w: %s", err, output)
		}
	}

	output, err := runDocker(ctx, "pull", imageRef)
	if err != nil {
		return "", err
	}
	match := pulledDigestPattern.FindStringSubmatch(output)
	if match == nil {
		return "", fmt.Errorf("docker pull %s reported no digest", imageRef)
	}
	return match[1], nil
}

// ImageVolumes lists the paths an image declares as volumes.
func (c *CLI) ImageVolumes(ctx context.Context, imageRef string) ([]string, error) {
	output, err := runDocker(ctx, "image", "inspect", "--format", "{{json .Config.Volumes}}", imageRef)
	if err != nil {
		return nil, err
	}
	var declared map[string]struct{}
	if err := json.Unmarshal([]byte(output), &declared); err != nil {
		return nil, fmt.Errorf("read the volumes of image %s: %w", imageRef, err)
	}
	return slices.Sorted(maps.Keys(declared)), nil
}

// PruneAppImages removes the app's images except the newly deployed one and the previous one.
// shortcut: pulled images are never pruned because another app may share them; prune them if they fill the disk
func (c *CLI) PruneAppImages(ctx context.Context, app apps.App, imageRef, previousSHA string) error {
	if app.Image != "" {
		return nil
	}
	if err := app.Validate(); err != nil {
		return err
	}
	repo := strings.TrimSuffix(imageRef, ":"+ParseImageSHA(imageRef))
	if !strings.HasSuffix(repo, "/"+app.Name) {
		return fmt.Errorf("image %q does not belong to app %s", imageRef, app.Name)
	}
	listing, err := runDocker(ctx, "images", "--format", "{{.Repository}}:{{.Tag}}", repo)
	if err != nil {
		return err
	}
	stale := staleImageRefs(listing, repo, ParseImageSHA(imageRef), previousSHA)
	if len(stale) == 0 {
		return nil
	}
	_, err = runDocker(ctx, append([]string{"rmi"}, stale...)...)
	return err
}

func staleImageRefs(listing, repo string, keepTags ...string) []string {
	var stale []string
	for _, ref := range strings.Fields(listing) {
		tag, found := strings.CutPrefix(ref, repo+":")
		if !found || tag == "<none>" {
			continue
		}
		keep := false
		for _, keepTag := range keepTags {
			keep = keep || tag == keepTag
		}
		if !keep {
			stale = append(stale, ref)
		}
	}
	return stale
}
