package docker

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"

	"minirail/internal/apps"
)

const (
	LabelManagedBy = "minirail.managed"
	LabelApp       = "minirail.app"
	LabelType      = "minirail.type"
	LabelSHA       = "minirail.sha"
	NetworkName    = "minirail"
	// DefaultCPULimit is one CPU. 0.1 starves a real app on a small VPS.
	// APP_CPU_LIMIT overrides it (Docker's --cpus value, for example "0.5" or "2").
	DefaultCPULimit = "1"
	defaultMemory   = "512m"
)

// CLI manages Docker containers using the docker CLI.
type CLI struct {
	Registry          string
	RegistryUser      string
	RegistryPass      string
	PostgresURL       string
	UsePublishedPorts bool
	// CPULimit is the Docker --cpus value for each app container.
	CPULimit string
}

// NewCLI creates a Docker CLI manager.
func NewCLI(registry, registryUser, registryPass, pgURL string, usePublishedPorts bool) (*CLI, error) {
	// Ensure minirail network exists
	cmd := exec.Command("docker", "network", "inspect", NetworkName)
	if err := cmd.Run(); err != nil {
		// Create network
		cmd = exec.Command("docker", "network", "create", NetworkName)
		if output, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("create network: %w: %s", err, output)
		}
	}

	return &CLI{
		Registry:          registry,
		RegistryUser:      registryUser,
		RegistryPass:      registryPass,
		PostgresURL:       pgURL,
		UsePublishedPorts: usePublishedPorts,
	}, nil
}

// CreateContainer creates and starts a container for the app.
func (c *CLI) CreateContainer(ctx context.Context, app apps.App, imageRef, deployedSHA string, env map[string]string) (string, error) {
	containerName := containerName(app.Name, app.Type)

	// Remove existing container if present
	cmd := exec.CommandContext(ctx, "docker", "rm", "-f", containerName)
	cmd.Run() // Ignore error if container doesn't exist

	args := c.containerRunArgs(app, imageRef, deployedSHA, env)

	cmd = exec.CommandContext(ctx, "docker", args...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker run: %w: %s", err, output)
	}

	containerID := strings.TrimSpace(string(output))
	return containerID, nil
}

// RemoveContainer stops and removes a container.
func (c *CLI) RemoveContainer(ctx context.Context, containerID string) error {
	cmd := exec.CommandContext(ctx, "docker", "rm", "-f", containerID)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker rm: %w: %s", err, output)
	}
	return nil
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

// DeleteAllAppContainers removes all containers for an app.
func (c *CLI) DeleteAllAppContainers(ctx context.Context, appName string) error {
	containers, err := c.ListAppContainers(ctx, appName)
	if err != nil {
		return err
	}

	for _, containerID := range containers {
		if err := c.RemoveContainer(ctx, containerID); err != nil {
			return err
		}
	}

	return nil
}

// GetContainerIP returns the IP address of a container in the minirail network.
func (c *CLI) GetContainerIP(ctx context.Context, containerID string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", "inspect",
		"--format", fmt.Sprintf("{{.NetworkSettings.Networks.%s.IPAddress}}", NetworkName),
		containerID,
	)

	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker inspect: %w: %s", err, output)
	}

	ip := strings.TrimSpace(string(output))
	if ip == "" || ip == "<no value>" {
		return "", fmt.Errorf("container not in %s network", NetworkName)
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
func (c *CLI) containerRunArgs(app apps.App, imageRef, deployedSHA string, env map[string]string) []string {
	name := containerName(app.Name, app.Type)
	cpu := c.CPULimit
	if cpu == "" {
		cpu = DefaultCPULimit
	}
	memory := app.Memory
	if memory == "" {
		memory = defaultMemory
	}
	args := []string{
		"run", "-d",
		"--name", name,
		"--network", NetworkName,
		"--restart", "unless-stopped",
		"--memory", memory,
		"--cpus", cpu,
		"--label", fmt.Sprintf("%s=true", LabelManagedBy),
		"--label", fmt.Sprintf("%s=%s", LabelApp, app.Name),
		"--label", fmt.Sprintf("%s=%s", LabelType, app.Type),
		"--label", fmt.Sprintf("%s=%s", LabelSHA, deployedSHA),
	}
	for _, volume := range app.Volumes {
		name, mountPath, _ := strings.Cut(volume, ":")
		args = append(args, "-v", apps.VolumeName(app.Name, name)+":"+mountPath)
	}
	if app.Type == apps.Web {
		args = append(args, "-e", fmt.Sprintf("PORT=%d", app.Port))
	}
	for key, value := range env {
		args = append(args, "-e", fmt.Sprintf("%s=%s", key, value))
	}
	// Published ports are only the broken-bridge fallback.
	// The default path is the container name on the minirail network.
	if app.Type == apps.Web && c.UsePublishedPorts {
		args = append(args, "-p", fmt.Sprintf("0.0.0.0::%d", app.Port))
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

// PullImage pulls a Docker image.
func (c *CLI) PullImage(ctx context.Context, imageRef string) error {
	var cmd *exec.Cmd

	// Login if credentials provided
	if c.RegistryUser != "" && c.RegistryPass != "" {
		loginCmd := exec.CommandContext(ctx, "docker", "login", "-u", c.RegistryUser, "--password-stdin", c.Registry)
		loginCmd.Stdin = bytes.NewReader([]byte(c.RegistryPass))
		if output, err := loginCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("docker login: %w: %s", err, output)
		}
	}

	cmd = exec.CommandContext(ctx, "docker", "pull", imageRef)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("docker pull: %w: %s", err, output)
	}

	return nil
}
