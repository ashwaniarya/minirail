package apps

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/robfig/cron/v3"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type Type string

const (
	Web    Type = "web"
	Worker Type = "worker"
	Cron   Type = "cron"
)

const (
	LabelApp              = "paas/app"
	LabelKind             = "paas/kind"
	AnnotationSHA         = "paas/sha"
	AnnotationRestartedAt = "paas/restarted-at"
)

type App struct {
	Name        string
	Repo        string
	Branch      string
	Type        Type
	Port        int
	Schedule    string
	Replicas    int
	Root        string
	Postgres    bool
	Valkey      bool
	DeployedSHA string
	// Hosts are extra public hostnames that route to this web app, besides <name>.<domain>.
	Hosts []string
	// Memory is the container memory limit, e.g. "512m" or "3g". Empty means the default (512m).
	Memory string `json:",omitempty"`
	// Volumes are persistent named Docker volumes, each "name:/path/in/container".
	// The Docker volume is minirail-<app>-<name> and survives redeploys and app deletion.
	Volumes []string `json:",omitempty"`
	// Project names the private network the app shares with other apps of the same project.
	// Empty means the app sits alone on its own network. App and project networks never collide.
	Project string `json:",omitempty"`
	// Image is a ready-made image to pull, e.g. "postgres:17", instead of building Repo.
	// DeployedSHA then holds the digest that was pulled.
	Image string `json:",omitempty"`
}

var (
	namePattern   = regexp.MustCompile(`^[a-z]([-a-z0-9]*[a-z0-9])?$`)
	repoPattern   = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	branchPattern = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	rootPattern   = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
	hostPattern   = regexp.MustCompile(`^([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)+[a-z]{2,}$`)
	envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	shaPattern    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	reservedNames = []string{"console", "www", "minirail"}
	memoryPattern = regexp.MustCompile(`^[1-9][0-9]{0,5}[mg]$`)
	volumePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}:/[A-Za-z0-9._/-]*$`)
	nameGaps      = regexp.MustCompile(`[^a-z0-9]+`)
	// imagePattern is [registry[:port]/]path[:tag][@digest] in Docker's own grammar.
	imagePattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]{1,5})?/)?` +
		`[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*(/[a-z0-9]+((\.|_|__|-+)[a-z0-9]+)*)*` +
		`(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[0-9a-f]{64})?$`)
	// MaxMemoryMB caps one app container's memory limit.
	MaxMemoryMB = 8192
)

func Labels(name string) map[string]string {
	return map[string]string{LabelApp: name}
}

func ConfigMapName(name string) string { return name + "-app" }
func EnvSecretName(name string) string { return name + "-env" }
func DBSecretName(name string) string  { return name + "-db" }

func (a App) Validate() error {
	switch {
	case len(a.Name) > 30 || !namePattern.MatchString(a.Name):
		return errors.New("name must be 1-30 lowercase letters, digits or dashes, starting with a letter and ending with a letter or digit")
	case slices.Contains(reservedNames, a.Name):
		return fmt.Errorf("name %q is reserved", a.Name)
	case a.Project != "" && (len(a.Project) > 30 || !namePattern.MatchString(a.Project) || slices.Contains(reservedNames, a.Project)):
		return errors.New("project must follow the app name rules: 1-30 lowercase letters, digits or dashes, starting with a letter and ending with a letter or digit")
	case a.Image != "" && a.Repo != "":
		return errors.New("set a repo or an image, not both")
	case a.Image != "":
		if len(a.Image) > 255 || !imagePattern.MatchString(a.Image) {
			return errors.New("image must look like postgres:17 or ghcr.io/owner/name:tag")
		}
	case !repoPattern.MatchString(a.Repo):
		return errors.New("repo must look like https://github.com/<owner>/<repo>")
	case len(a.Branch) > 100 || !branchPattern.MatchString(a.Branch) || strings.Contains(a.Branch, "..") || strings.HasPrefix(a.Branch, "-"):
		return errors.New("branch may only contain letters, digits, '.', '_', '/' and '-'")
	case !rootPattern.MatchString(a.Root) || path.IsAbs(a.Root) || slices.Contains(strings.Split(a.Root, "/"), ".."):
		return errors.New("root must be a relative path inside the repo")
	}
	for _, host := range a.Hosts {
		if len(host) > 253 || !hostPattern.MatchString(host) {
			return fmt.Errorf("extra hostname %q must be a plain lowercase hostname such as app.example.com", host)
		}
	}
	if err := validateMemory(a.Memory); err != nil {
		return err
	}
	if err := validateVolumes(a.Volumes); err != nil {
		return err
	}
	switch a.Type {
	case Web:
		if a.Port < 1 || a.Port > 65535 {
			return errors.New("port must be between 1 and 65535")
		}
		return validateReplicas(a.Replicas)
	case Worker:
		return validateReplicas(a.Replicas)
	case Cron:
		return validateSchedule(a.Schedule)
	}
	return errors.New("type must be web, worker or cron")
}

func (a App) CheckHostsFree(domain string, existing []App) error {
	reserved := []string{domain, "www." + domain, "console." + domain}
	for _, other := range existing {
		if other.Name != a.Name && slices.ContainsFunc(other.Hosts, func(taken string) bool { return strings.EqualFold(taken, Host(a.Name, domain)) }) {
			return fmt.Errorf("hostname %q is already used by app %s", Host(a.Name, domain), other.Name)
		}
	}
	for _, host := range a.Hosts {
		if slices.ContainsFunc(reserved, func(name string) bool { return strings.EqualFold(host, name) }) {
			return fmt.Errorf("hostname %q is reserved for the console", host)
		}
		for _, other := range existing {
			if other.Name == a.Name {
				continue
			}
			if strings.EqualFold(host, Host(other.Name, domain)) || slices.ContainsFunc(other.Hosts, func(taken string) bool { return strings.EqualFold(host, taken) }) {
				return fmt.Errorf("hostname %q is already used by app %s", host, other.Name)
			}
		}
	}
	return nil
}

func validateMemory(memory string) error {
	if memory == "" {
		return nil
	}
	if !memoryPattern.MatchString(memory) {
		return errors.New("memory must look like 512m or 3g")
	}
	if mb := MemoryMB(memory); mb < 64 || mb > MaxMemoryMB {
		return fmt.Errorf("memory must be between 64m and %dm", MaxMemoryMB)
	}
	return nil
}

// MemoryMB converts a validated memory value such as "3g" to megabytes.
func MemoryMB(memory string) int {
	value, err := strconv.Atoi(memory[:len(memory)-1])
	if err != nil {
		return 0
	}
	if strings.HasSuffix(memory, "g") {
		return value * 1024
	}
	return value
}

func validateVolumes(volumes []string) error {
	var names, paths []string
	for _, volume := range volumes {
		if !volumePattern.MatchString(volume) || strings.Contains(volume, "..") {
			return fmt.Errorf("volume %q must look like data:/data (lowercase name, absolute container path)", volume)
		}
		name, mountPath, _ := strings.Cut(volume, ":")
		mountPath = path.Clean(mountPath)
		if mountPath == "/" {
			return fmt.Errorf("volume %q cannot mount at /", volume)
		}
		if slices.Contains(names, name) || slices.Contains(paths, mountPath) {
			return fmt.Errorf("volume %q repeats a name or path", volume)
		}
		names = append(names, name)
		paths = append(paths, mountPath)
	}
	return nil
}

// VolumeName is the Docker named volume behind one app volume.
func VolumeName(appName, volumeName string) string {
	return "minirail-" + appName + "-" + volumeName
}

// WithVolumesFor lists the app's volumes plus a named one for every container path that has none yet.
func (a App) WithVolumesFor(containerPaths []string, existing []App) []string {
	paths := mountPaths(a.Volumes)
	for _, containerPath := range containerPaths {
		containerPath = path.Clean(containerPath)
		if slices.Contains(paths, containerPath) {
			continue
		}
		paths = append(paths, containerPath)
		a.Volumes = append(a.Volumes, a.freeVolumeName(containerPath, existing)+":"+containerPath)
	}
	return a.Volumes
}

// WithSavedVolumesFor puts back the saved volume of every container path the app's list now leaves out.
func (a App) WithSavedVolumesFor(containerPaths, saved []string) []string {
	paths := mountPaths(a.Volumes)
	for index, savedPath := range mountPaths(saved) {
		isDeclared := slices.ContainsFunc(containerPaths, func(declared string) bool { return path.Clean(declared) == savedPath })
		if isDeclared && !slices.Contains(paths, savedPath) {
			a.Volumes = append(a.Volumes, saved[index])
		}
	}
	return a.Volumes
}

func mountPaths(volumes []string) []string {
	var paths []string
	for _, volume := range volumes {
		_, mountPath, _ := strings.Cut(volume, ":")
		paths = append(paths, path.Clean(mountPath))
	}
	return paths
}

// freeVolumeName turns /var/lib/data into var-lib-data, numbered when that name is taken.
func (a App) freeVolumeName(containerPath string, existing []App) string {
	const maxBaseLength = 26 // leaves room for a number within the 30 characters of volumePattern
	base := strings.TrimLeft(nameGaps.ReplaceAllString(strings.ToLower(containerPath), "-"), "-0123456789")
	base = strings.TrimRight(base[:min(len(base), maxBaseLength)], "-")
	if base == "" {
		base = "data"
	}
	name := base
	for number := 2; ; number++ {
		dockerVolume := VolumeName(a.Name, name)
		if !slices.Contains(a.dockerVolumes(), dockerVolume) && a.otherVolumeOwner(dockerVolume, existing) == "" {
			return name
		}
		name = base + "-" + strconv.Itoa(number)
	}
}

// CheckVolumesFree rejects a new volume that another app already uses. Names are joined with
// dashes, so app shop with volume db-data and app shop-db with volume data mean the same one.
// A clash that is already stored passes, or its apps could no longer be edited or deployed.
func (a App) CheckVolumesFree(existing []App) error {
	var stored []string
	for _, other := range existing {
		if other.Name == a.Name {
			stored = other.dockerVolumes()
		}
	}
	for index, dockerVolume := range a.dockerVolumes() {
		if owner := a.otherVolumeOwner(dockerVolume, existing); owner != "" && !slices.Contains(stored, dockerVolume) {
			return fmt.Errorf("volume %q would share its data with app %s, choose another volume name", a.Volumes[index], owner)
		}
	}
	return nil
}

func (a App) otherVolumeOwner(dockerVolume string, existing []App) string {
	for _, other := range existing {
		if other.Name != a.Name && slices.Contains(other.dockerVolumes(), dockerVolume) {
			return other.Name
		}
	}
	return ""
}

func (a App) dockerVolumes() []string {
	var names []string
	for _, volume := range a.Volumes {
		name, _, _ := strings.Cut(volume, ":")
		names = append(names, VolumeName(a.Name, name))
	}
	return names
}

// ParseVolumes splits a comma or newline separated list of name:/path entries.
func ParseVolumes(text string) []string {
	var volumes []string
	for _, field := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' || r == '\r' }) {
		field = strings.TrimSpace(field)
		if field != "" && !slices.Contains(volumes, field) {
			volumes = append(volumes, field)
		}
	}
	return volumes
}

func validateReplicas(replicas int) error {
	if replicas < 1 || replicas > 5 {
		return errors.New("replicas must be between 1 and 5")
	}
	return nil
}

func validateSchedule(schedule string) error {
	if len(strings.Fields(schedule)) != 5 {
		return errors.New("schedule must have exactly 5 fields, e.g. */15 * * * *")
	}
	if _, err := cron.ParseStandard(schedule); err != nil {
		return fmt.Errorf("schedule: %w", err)
	}
	return nil
}

func NormalizeRepo(repo string) string {
	repo = strings.TrimRight(strings.ToLower(strings.TrimSpace(repo)), "/")
	return strings.TrimSuffix(repo, ".git")
}

func ValidEnvKey(key string) bool { return envKeyPattern.MatchString(key) }
func ValidSHA(sha string) bool    { return shaPattern.MatchString(sha) }

func ParseEnv(text string) (map[string]string, error) {
	env := map[string]string{}
	for index, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !found || !ValidEnvKey(key) {
			return nil, fmt.Errorf("line %d: expected KEY=VALUE where KEY is letters, digits and '_'", index+1)
		}
		env[key] = value
	}
	return env, nil
}

func FormatEnv(env map[string]string) string {
	var builder strings.Builder
	for _, key := range slices.Sorted(maps.Keys(env)) {
		builder.WriteString(key + "=" + env[key] + "\n")
	}
	return builder.String()
}

func (a App) ToConfigMap(namespace string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: ConfigMapName(a.Name), Namespace: namespace, Labels: Labels(a.Name)},
		Data: map[string]string{
			"repo":         a.Repo,
			"branch":       a.Branch,
			"type":         string(a.Type),
			"port":         strconv.Itoa(a.Port),
			"schedule":     a.Schedule,
			"replicas":     strconv.Itoa(a.Replicas),
			"root":         a.Root,
			"postgres":     strconv.FormatBool(a.Postgres),
			"valkey":       strconv.FormatBool(a.Valkey),
			"deployed-sha": a.DeployedSHA,
			"project":      a.Project,
		},
	}
}

func FromConfigMap(configMap *corev1.ConfigMap) (App, error) {
	data := configMap.Data
	port, portErr := strconv.Atoi(data["port"])
	replicas, replicasErr := strconv.Atoi(data["replicas"])
	if err := errors.Join(portErr, replicasErr); err != nil {
		return App{}, fmt.Errorf("app record %s is corrupt: %w", configMap.Name, err)
	}
	return App{
		Name:        configMap.Labels[LabelApp],
		Repo:        data["repo"],
		Branch:      data["branch"],
		Type:        Type(data["type"]),
		Port:        port,
		Schedule:    data["schedule"],
		Replicas:    replicas,
		Root:        data["root"],
		Postgres:    data["postgres"] == "true",
		Valkey:      data["valkey"] == "true",
		DeployedSHA: data["deployed-sha"],
		Project:     data["project"],
	}, nil
}

// ParseHosts splits a comma, space or newline separated list of hostnames,
// lowercases them and drops duplicates and blanks.
func ParseHosts(text string) []string {
	var hosts []string
	for _, field := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' || r == '\r' }) {
		field = strings.ToLower(strings.TrimSpace(field))
		if field != "" && !slices.Contains(hosts, field) {
			hosts = append(hosts, field)
		}
	}
	return hosts
}
