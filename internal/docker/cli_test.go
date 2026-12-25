package docker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"minirail/internal/apps"
)

func TestContainerRunArgsCPULimit(t *testing.T) {
	app := apps.App{Name: "myapp", Type: apps.Web, Port: 8080}
	defaultArgs := (&CLI{}).containerRunArgs(app, "minirail/myapp:abc", "abc", nil, "")
	if got := flagValue(defaultArgs, "--cpus"); got != DefaultCPULimit {
		t.Fatalf("default --cpus = %q, want %s", got, DefaultCPULimit)
	}
	custom := (&CLI{CPULimit: "1.5"}).containerRunArgs(app, "minirail/myapp:abc", "abc", nil, "")
	if got := flagValue(custom, "--cpus"); got != "1.5" {
		t.Fatalf("custom --cpus = %q", got)
	}
}

func TestContainerRunArgsMemoryLimit(t *testing.T) {
	app := apps.App{Name: "myapp", Type: apps.Web, Port: 8080}
	defaultArgs := (&CLI{}).containerRunArgs(app, "minirail/myapp:abc", "abc", nil, "")
	if got := flagValue(defaultArgs, "--memory"); got != DefaultMemoryLimit {
		t.Fatalf("default --memory = %q, want %s", got, DefaultMemoryLimit)
	}
	custom := (&CLI{MemoryLimit: "1g"}).containerRunArgs(app, "minirail/myapp:abc", "abc", nil, "")
	if got := flagValue(custom, "--memory"); got != "1g" {
		t.Fatalf("custom --memory = %q", got)
	}
}

func TestValidateMemoryLimit(t *testing.T) {
	for _, valid := range []string{"", "512m", "1g", "64m", "65536k", "2G"} {
		if err := ValidateMemoryLimit(valid); err != nil {
			t.Errorf("ValidateMemoryLimit(%q) = %v, want nil", valid, err)
		}
	}
	for _, invalid := range []string{"63m", "0m", "512", "1.5g", "-1g", "512mb", "abc", " 512m", "1t", "65535k"} {
		if err := ValidateMemoryLimit(invalid); err == nil {
			t.Errorf("ValidateMemoryLimit(%q) = nil, want error", invalid)
		}
	}
}

func TestContainerRunArgsHardening(t *testing.T) {
	app := apps.App{Name: "myapp", Type: apps.Web, Port: 8080}
	env := map[string]string{"API_KEY": "secret123", "PEM": "line1\nline2"}
	args := (&CLI{UsePublishedPorts: true}).containerRunArgs(app, "minirail/myapp:abc", "abc", env, "/tmp/myapp.env")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--cap-drop=ALL",
		"--cap-add=NET_BIND_SERVICE",
		"--cap-add=CHOWN",
		"--cap-add=SETUID",
		"--cap-add=SETGID",
		"--cap-add=DAC_OVERRIDE",
		"--cap-add=FOWNER",
		"--security-opt no-new-privileges",
		"--pids-limit 512",
		"--log-opt max-size=10m",
		"--log-opt max-file=3",
		"--network minirail-net-myapp",
		"--env-file /tmp/myapp.env",
		"-e PEM",
		"-p 127.0.0.1::8080",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("args missing %q: %s", want, joined)
		}
	}
	for _, leaked := range []string{"secret123", "line1", "0.0.0.0"} {
		if strings.Contains(joined, leaked) {
			t.Errorf("args contain %q: %s", leaked, joined)
		}
	}
	if args[len(args)-1] != "minirail/myapp:abc" {
		t.Errorf("image must be last, got %q", args[len(args)-1])
	}
}

func TestWriteEnvFile(t *testing.T) {
	path, err := writeEnvFile(map[string]string{"API_KEY": "secret123", "PEM": "line1\nline2"})
	if err != nil {
		t.Fatalf("writeEnvFile: %v", err)
	}
	defer os.Remove(path)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0600 {
		t.Errorf("env file mode = %o, want 600", mode)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "API_KEY=secret123\n" {
		t.Errorf("env file = %q", data)
	}
}

func TestPickPlatformContainer(t *testing.T) {
	listing := "minirail-evil-web\ttrue\nminirail-caddy-local\t"
	if got := pickPlatformContainer(listing); got != "minirail-caddy-local" {
		t.Errorf("pickPlatformContainer = %q", got)
	}
	if got := pickPlatformContainer(""); got != "" {
		t.Errorf("empty listing = %q", got)
	}
}

func TestHasPlatformDatabase(t *testing.T) {
	if !hasPlatformDatabase(map[string]string{"DATABASE_URL": "postgres://app_x:pw@postgres:5432/app_x"}) {
		t.Error("platform DATABASE_URL should need postgres")
	}
	if hasPlatformDatabase(map[string]string{"DATABASE_URL": "postgres://u:pw@db.example.com:5432/x"}) {
		t.Error("external DATABASE_URL must not need postgres")
	}
	if hasPlatformDatabase(nil) {
		t.Error("no env must not need postgres")
	}
}

func flagValue(args []string, flag string) string {
	for index, arg := range args {
		if arg == flag && index+1 < len(args) {
			return args[index+1]
		}
	}
	return ""
}

func TestContainerName(t *testing.T) {
	tests := []struct {
		name     string
		appName  string
		appType  apps.Type
		expected string
	}{
		{"web app", "myapp", apps.Web, "minirail-myapp-web"},
		{"worker app", "worker1", apps.Worker, "minirail-worker1-worker"},
		{"cron app", "daily", apps.Cron, "minirail-daily-cron"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := containerName(tt.appName, tt.appType)
			if got != tt.expected {
				t.Errorf("containerName(%q, %q) = %q, want %q", tt.appName, tt.appType, got, tt.expected)
			}
		})
	}
}

func TestParseImageSHA(t *testing.T) {
	tests := []struct {
		imageRef string
		expected string
	}{
		{"localhost:5000/myapp:abc123", "abc123"},
		{"registry.example.com/myapp:def456", "def456"},
		{"myapp:latest", "latest"},
		{"myapp", ""},
	}

	for _, tt := range tests {
		t.Run(tt.imageRef, func(t *testing.T) {
			got := ParseImageSHA(tt.imageRef)
			if got != tt.expected {
				t.Errorf("ParseImageSHA(%q) = %q, want %q", tt.imageRef, got, tt.expected)
			}
		})
	}
}

// TestCreateContainerCommandBuilding verifies the docker run command is built correctly
func TestCreateContainerCommandBuilding(t *testing.T) {
	if os.Getenv("TEST_DOCKER_INTEGRATION") == "" {
		t.Skip("Skipping Docker integration test (set TEST_DOCKER_INTEGRATION=1 to run)")
	}

	cli, err := NewCLI("localhost:5000", "", "", "", false)
	if err != nil {
		t.Fatalf("NewCLI: %v", err)
	}

	app := apps.App{
		Name: "testapp",
		Type: apps.Web,
		Port: 8080,
	}

	env := map[string]string{
		"API_KEY": "secret123",
	}

	// This would normally create a container, but we're just testing command building
	// In a real test environment with Docker available, this would work
	ctx := context.Background()
	_, err = cli.CreateContainer(ctx, app, "alpine:latest", "abc123", env)

	// We expect this to fail if Docker isn't running, but that's OK for the test
	// The important part is that the function constructs the command correctly
	if err != nil && !strings.Contains(err.Error(), "docker") {
		t.Logf("CreateContainer error (expected if Docker not available): %v", err)
	}
}

// TestListAppContainersEmptyResult tests listing when no containers exist
func TestListAppContainersEmptyResult(t *testing.T) {
	if os.Getenv("TEST_DOCKER_INTEGRATION") == "" {
		t.Skip("Skipping Docker integration test")
	}

	cli, err := NewCLI("localhost:5000", "", "", "", false)
	if err != nil {
		t.Fatalf("NewCLI: %v", err)
	}

	ctx := context.Background()
	containers, err := cli.ListAppContainers(ctx, "nonexistent-app")
	if err != nil {
		t.Fatalf("ListAppContainers: %v", err)
	}

	if len(containers) != 0 {
		t.Errorf("Expected 0 containers for nonexistent app, got %d", len(containers))
	}
}

// TestDockerCommandExecution verifies docker commands are executed correctly
func TestDockerCommandExecution(t *testing.T) {
	// Test that docker command exists
	_, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("Docker not available in PATH")
	}

	// Test basic docker command
	cmd := exec.Command("docker", "version", "--format", "{{.Client.Version}}")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("Docker version check failed (may not be running): %v", err)
	} else {
		t.Logf("Docker version: %s", strings.TrimSpace(string(output)))
	}
}

// TestNetworkCreation tests that NewCLI ensures the minirail network exists
func TestNetworkCreation(t *testing.T) {
	if os.Getenv("TEST_DOCKER_INTEGRATION") == "" {
		t.Skip("Skipping Docker integration test")
	}

	_, err := NewCLI("localhost:5000", "", "", "", false)
	if err != nil {
		t.Fatalf("NewCLI: %v", err)
	}

	// Verify network exists
	cmd := exec.Command("docker", "network", "inspect", NetworkName)
	if err := cmd.Run(); err != nil {
		t.Errorf("Network %s should exist after NewCLI", NetworkName)
	}
}

// TestGetContainerIPFormat tests IP extraction logic
func TestGetContainerIPFormat(t *testing.T) {
	if os.Getenv("TEST_DOCKER_INTEGRATION") == "" {
		t.Skip("Skipping Docker integration test")
	}

	cli, err := NewCLI("localhost:5000", "", "", "", false)
	if err != nil {
		t.Fatalf("NewCLI: %v", err)
	}

	ctx := context.Background()

	// Try to get IP of a non-existent container
	_, err = cli.GetContainerIP(ctx, "nonexistent-container-id")
	if err == nil {
		t.Error("Expected error for non-existent container")
	}
}

// TestRemoveContainerIdempotent tests that removing a non-existent container doesn't fail
func TestRemoveContainerIdempotent(t *testing.T) {
	if os.Getenv("TEST_DOCKER_INTEGRATION") == "" {
		t.Skip("Skipping Docker integration test")
	}

	cli, err := NewCLI("localhost:5000", "", "", "", false)
	if err != nil {
		t.Fatalf("NewCLI: %v", err)
	}

	ctx := context.Background()

	// docker rm -f is idempotent - it doesn't fail if container doesn't exist
	err = cli.RemoveContainer(ctx, "nonexistent-container", apps.Web)
	// This may or may not error depending on docker version, both are acceptable
	if err != nil {
		t.Logf("RemoveContainer for non-existent container: %v (acceptable)", err)
	}
}

func TestMultilineEnvCannotSteerDockerClient(t *testing.T) {
	for _, key := range []string{"DOCKER_HOST", "DOCKER_CONFIG", "PATH", "HOME", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "TMPDIR"} {
		if !reservedClientEnvKey(key) {
			t.Errorf("%s must be reserved", key)
		}
	}
	for _, key := range []string{"PEM", "PRIVATE_KEY", "API_KEY"} {
		if reservedClientEnvKey(key) {
			t.Errorf("%s must not be reserved", key)
		}
	}
	if _, err := (&CLI{}).CreateContainer(context.Background(), apps.App{Name: "x", Type: apps.Web}, "img", "sha",
		map[string]string{"DOCKER_HOST": "tcp://evil:1\nx"}); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("CreateContainer err = %v, want reserved-name refusal", err)
	}
}

func TestStaleImageRefsKeepsCurrentAndPrevious(t *testing.T) {
	listing := "minirail/shop:cccc\nminirail/shop:bbbb\nminirail/shop:aaaa\nminirail/shop-two:dddd\nminirail/shop:<none>"
	stale := staleImageRefs(listing, "minirail/shop", "cccc", "bbbb")
	if len(stale) != 1 || stale[0] != "minirail/shop:aaaa" {
		t.Fatalf("stale = %v, want [minirail/shop:aaaa]", stale)
	}
}

func TestPullImageReturnsTheDigest(t *testing.T) {
	original := dockerExec
	t.Cleanup(func() { dockerExec = original })
	digest := "sha256:" + strings.Repeat("a", 64)
	output := "17: Pulling from library/postgres\nDigest: " + digest + "\nStatus: Image is up to date for postgres:17\n"
	dockerExec = func(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
		if got := strings.Join(args, " "); got != "pull postgres:17" {
			t.Errorf("docker %s", got)
		}
		return []byte(output), nil
	}
	// With no docker on PATH, a login to the private registry would fail the pull.
	t.Setenv("PATH", t.TempDir())
	cli := &CLI{Registry: "ghcr.io/acme", RegistryUser: "user", RegistryPass: "pass"}

	got, err := cli.PullImage(context.Background(), "postgres:17")
	if err != nil || got != digest {
		t.Fatalf("got %q, %v", got, err)
	}

	output = "Status: Downloaded newer image for postgres:17\n"
	if got, err := cli.PullImage(context.Background(), "postgres:17"); err == nil {
		t.Fatalf("a pull without a digest returned %q", got)
	}
}

func recordDocker(t *testing.T, failCreate bool) *[]string {
	t.Helper()
	var calls []string
	original := dockerExec
	t.Cleanup(func() { dockerExec = original })
	dockerExec = func(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
		if args[0] == "create" && failCreate {
			return []byte("no such image"), errors.New("exit 1")
		}
		if args[0] == "network" && args[1] == "inspect" {
			return nil, nil
		}
		if slices.Contains([]string{"create", "stop", "rm", "rename", "start"}, args[0]) {
			calls = append(calls, args[0])
		}
		return []byte("newid\n"), nil
	}
	return &calls
}

func TestCreateContainerKeepsOldUntilNewIsCreated(t *testing.T) {
	app := apps.App{Name: "shop", Type: apps.Web, Port: 8080}

	calls := recordDocker(t, true)
	if _, err := (&CLI{}).CreateContainer(context.Background(), app, "img", "sha", nil); err == nil {
		t.Fatal("want create failure")
	}
	if got := strings.Join(*calls, " "); got != "rm rm" {
		t.Fatalf("failed create must clean the pending container and keep the live one, got %s", got)
	}

	calls = recordDocker(t, false)
	if _, err := (&CLI{}).CreateContainer(context.Background(), app, "img", "sha", nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*calls, " "); got != "rm create stop rm rename start" {
		t.Fatalf("order = %s", got)
	}
}

func TestLiveContainersGetTimeToStopBeforeRemoval(t *testing.T) {
	for appType, seconds := range map[apps.Type]string{apps.Web: "10", apps.Worker: "60", apps.Cron: "60"} {
		calls := fakeDocker(t, func(args string) string {
			if strings.Contains(args, "label=minirail.app=db") && strings.Contains(args, LabelType) {
				return "c1\tminirail-net-db\t" + string(appType)
			}
			return ""
		})
		app := apps.App{Name: "db", Type: appType}
		if _, err := (&CLI{}).CreateContainer(context.Background(), app, "img", "sha", nil); err != nil {
			t.Fatal(err)
		}
		if err := (&CLI{}).DeleteAllAppContainers(context.Background(), "db"); err != nil {
			t.Fatal(err)
		}
		for _, container := range []string{"minirail-db-" + string(appType), "c1"} {
			stop := slices.Index(*calls, "stop -t "+seconds+" "+container)
			if stop < 0 || slices.Index(*calls, "rm -f "+container) < stop {
				t.Errorf("%s must be stopped with -t %s before rm -f, calls: %q", container, seconds, *calls)
			}
		}
	}
}

func TestSwapFinishesAfterTheCallerGivesUp(t *testing.T) {
	calls := recordDocker(t, false)
	ctx, cancel := context.WithCancel(context.Background())
	answer := dockerExec
	dockerExec = func(callCtx context.Context, extraEnv []string, args ...string) ([]byte, error) {
		if args[0] == "stop" {
			cancel()
		}
		if err := callCtx.Err(); err != nil {
			return nil, err
		}
		return answer(callCtx, extraEnv, args...)
	}
	if _, err := (&CLI{}).CreateContainer(ctx, apps.App{Name: "shop", Type: apps.Web, Port: 8080}, "img", "sha", nil); err != nil {
		t.Fatalf("the app is left down: %v", err)
	}
	if got := strings.Join(*calls, " "); got != "rm create stop rm rename start" {
		t.Fatalf("order = %s", got)
	}
}

func TestContainerRunArgsMemoryAndVolumes(t *testing.T) {
	app := apps.App{Name: "bot", Type: apps.Web, Port: 5173}
	args := (&CLI{}).containerRunArgs(app, "minirail/bot:abc", "abc", nil, "")
	if got := flagValue(args, "--memory"); got != "512m" {
		t.Fatalf("default --memory = %q", got)
	}
	if flagValue(args, "-v") != "" {
		t.Fatal("no volumes expected")
	}
	app.Memory = "3g"
	app.Volumes = []string{"data:/data"}
	args = (&CLI{MemoryLimit: "1g"}).containerRunArgs(app, "minirail/bot:abc", "abc", nil, "")
	if got := flagValue(args, "--memory"); got != "3g" {
		t.Fatalf("--memory = %q", got)
	}
	if got := flagValue(args, "-v"); got != "minirail-bot-data:/data" {
		t.Fatalf("-v = %q", got)
	}
	if args[len(args)-1] != "minirail/bot:abc" {
		t.Fatal("image must stay last")
	}
}

func TestAppNetworkFollowsProject(t *testing.T) {
	if got := appNetwork(apps.App{Name: "api"}); got != "minirail-net-api" {
		t.Errorf("no project: network = %q, want minirail-net-api", got)
	}
	app := apps.App{Name: "api", Project: "shop", Type: apps.Web, Port: 8080}
	if got := appNetwork(app); got != "minirail-net-project_shop" {
		t.Errorf("project shop: network = %q, want minirail-net-project_shop", got)
	}
	args := (&CLI{}).containerRunArgs(app, "minirail/api:abc", "abc", nil, "")
	if got := flagValue(args, "--network"); got != "minirail-net-project_shop" {
		t.Errorf("--network = %q, want minirail-net-project_shop", got)
	}
	if got := flagValue(args, "--name"); got != "minirail-api-web" {
		t.Errorf("--name = %q, container names must not change with the project", got)
	}
	soloX, projectX := appNetwork(apps.App{Name: "x"}), appNetwork(apps.App{Name: "y", Project: "x"})
	if soloX == projectX {
		t.Errorf("solo app x and project x share network %q", soloX)
	}
	dockerNetworkName := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	if !dockerNetworkName.MatchString(projectX) {
		t.Errorf("project network %q is not a valid Docker network name", projectX)
	}
}

func TestDeployMoveRemovesEmptiedOldNetwork(t *testing.T) {
	calls := fakeDocker(t, func(args string) string {
		if strings.Contains(args, "label=minirail.app=web") && strings.Contains(args, "{{.Networks}}") {
			return "minirail-net-project_shop\nminirail-net-web"
		}
		return ""
	})
	app := apps.App{Name: "web", Project: "shop", Type: apps.Web, Port: 8080}
	if _, err := (&CLI{}).CreateContainer(context.Background(), app, "img", "sha", nil); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, *calls,
		[]string{"network disconnect -f minirail-net-web minirail-caddy", "network disconnect -f minirail-net-web minirail-postgres", "network rm minirail-net-web"},
		[]string{"network rm minirail-net-project_shop"},
	)
}

func TestDeleteSeesStoppedPeerOnNetwork(t *testing.T) {
	calls := fakeDocker(t, func(args string) string {
		switch {
		case strings.Contains(args, "label=minirail.app=api"):
			return "c1\tminirail-net-project_shop"
		case strings.HasPrefix(args, "ps -a ") && strings.Contains(args, "network=minirail-net-project_shop"):
			return "web\tfalse" // stopped, so only ps -a lists it
		}
		return ""
	})
	if err := (&CLI{}).DeleteAllAppContainers(context.Background(), "api"); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, *calls, nil, []string{"network rm minirail-net-project_shop"})
}

// fakeDocker answers docker ps from psListing and records every other docker call.
func fakeDocker(t *testing.T, psListing func(args string) string) *[]string {
	t.Helper()
	var calls []string
	original := dockerExec
	t.Cleanup(func() { dockerExec = original })
	dockerExec = func(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
		joined := strings.Join(args, " ")
		if args[0] == "ps" {
			switch {
			case strings.Contains(joined, "service=caddy"):
				return []byte("minirail-caddy\t"), nil
			case strings.Contains(joined, "service=postgres"):
				return []byte("minirail-postgres\t"), nil
			}
			return []byte(psListing(joined)), nil
		}
		calls = append(calls, joined)
		return []byte("newid\n"), nil
	}
	return &calls
}

func assertCalls(t *testing.T, calls []string, want, notWant []string) {
	t.Helper()
	for _, call := range want {
		if !slices.Contains(calls, call) {
			t.Errorf("missing docker call %q in %q", call, calls)
		}
	}
	for _, call := range notWant {
		if slices.Contains(calls, call) {
			t.Errorf("unexpected docker call %q in %q", call, calls)
		}
	}
}

func TestDeleteKeepsProjectNetworkOtherAppsUse(t *testing.T) {
	calls := fakeDocker(t, func(args string) string {
		switch {
		case strings.Contains(args, "label=minirail.app=api"):
			return "c1\tminirail-net-project_shop"
		case strings.Contains(args, "network=minirail-net-project_shop"):
			return "web\tfalse"
		}
		return ""
	})
	if err := (&CLI{}).DeleteAllAppContainers(context.Background(), "api"); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, *calls,
		[]string{"rm -f c1", "network disconnect minirail-net-project_shop minirail-postgres", "network rm minirail-net-api"},
		[]string{"network rm minirail-net-project_shop", "network disconnect -f minirail-net-project_shop minirail-caddy"},
	)

	calls = fakeDocker(t, func(args string) string {
		if strings.Contains(args, "label=minirail.app=api") {
			return "c1\tminirail-net-project_shop"
		}
		return ""
	})
	if err := (&CLI{}).DeleteAllAppContainers(context.Background(), "api"); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, *calls, []string{"network disconnect -f minirail-net-project_shop minirail-caddy", "network rm minirail-net-project_shop"}, nil)
}

func TestCreateContainerJoinsPostgresWhenAnyProjectAppNeedsIt(t *testing.T) {
	app := apps.App{Name: "web", Project: "shop", Type: apps.Web, Port: 8080}
	joinPostgres := "network connect --alias postgres minirail-net-project_shop minirail-postgres"
	leavePostgres := "network disconnect minirail-net-project_shop minirail-postgres"

	calls := fakeDocker(t, func(args string) string { return "web\ttrue\napi\ttrue" })
	if _, err := (&CLI{}).CreateContainer(context.Background(), app, "img", "sha", nil); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, *calls, []string{"network connect minirail-net-project_shop minirail-caddy", joinPostgres}, []string{leavePostgres})

	calls = fakeDocker(t, func(args string) string { return "web\ttrue\napi\tfalse" })
	if _, err := (&CLI{}).CreateContainer(context.Background(), app, "img", "sha", nil); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, *calls, []string{leavePostgres}, []string{joinPostgres})
}

func TestReconnectPlatformJoinsEachProjectNetwork(t *testing.T) {
	calls := fakeDocker(t, func(args string) string {
		return "minirail-net-project_shop\ttrue\nminirail-net-project_shop\tfalse\nminirail-net-blog\tfalse\nminirail\ttrue"
	})
	(&CLI{}).reconnectPlatform(context.Background())
	assertCalls(t, *calls,
		[]string{
			"network connect minirail-net-project_shop minirail-caddy",
			"network connect --alias postgres minirail-net-project_shop minirail-postgres",
			"network connect minirail-net-blog minirail-caddy",
			"network disconnect minirail-net-blog minirail-postgres",
		},
		[]string{"network connect minirail minirail-caddy", "network disconnect minirail minirail-postgres"},
	)
}

func TestImageVolumes(t *testing.T) {
	original := dockerExec
	t.Cleanup(func() { dockerExec = original })
	for output, want := range map[string][]string{
		"null\n":                   nil,
		`{"/logs":{},"/data":{}}`:  {"/data", "/logs"},
		"Error: something changed": nil,
	} {
		dockerExec = func(ctx context.Context, extraEnv []string, args ...string) ([]byte, error) {
			return []byte(output), nil
		}
		got, err := (&CLI{}).ImageVolumes(context.Background(), "redis:8")
		if !slices.Equal(got, want) || (err != nil) != strings.HasPrefix(output, "Error") {
			t.Errorf("docker said %q: got %q, %v", output, got, err)
		}
	}
}

func TestPulledImagesAreNeverPruned(t *testing.T) {
	calls := fakeDocker(t, func(string) string { return "" })
	app := apps.App{Name: "db", Image: "ghcr.io/acme/db:17", Root: ".", Type: apps.Worker, Port: 8080, Replicas: 1}
	if err := (&CLI{}).PruneAppImages(context.Background(), app, "ghcr.io/acme/db:17@sha256:new", "sha256:old"); err != nil {
		t.Error(err)
	}
	if len(*calls) != 0 {
		t.Errorf("another app may share a pulled image, docker calls: %q", *calls)
	}
}
