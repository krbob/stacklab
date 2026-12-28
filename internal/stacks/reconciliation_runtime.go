package stacks

import (
	"context"
	"encoding/json"
	"maps"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"stacklab/internal/limitedio"
)

var environmentKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type reconciliationModel struct {
	Services map[string]reconciliationService `yaml:"services"`
}
type reconciliationService struct {
	Options     map[string]any     `yaml:",inline"`
	Environment map[string]*string `yaml:"environment"`
	Restart     string             `yaml:"restart"`
	Privileged  bool               `yaml:"privileged"`
	ReadOnly    bool               `yaml:"read_only"`
	CapAdd      []string           `yaml:"cap_add"`
	CapDrop     []string           `yaml:"cap_drop"`
	Volumes     []struct {
		Type, Source, Target string
		ReadOnly             bool `yaml:"read_only"`
	} `yaml:"volumes"`
}

// A digest can be reviewed only as an override of a tag in the same repository.
// Re-hash Compose with precisely that substitution, and verify the actual
// manifest against the local image below. Never resolve a tag over the network.
func (s *ServiceReader) deployedDigestHashes(ctx context.Context, b MaintenanceHealthBaseline, resolved []byte) (map[string]string, error) {
	pins := map[string]string{}
	for name, h := range b.before {
		if sameRepositoryPin(b.targets[name].image, h.imageRef) {
			pins[name] = h.imageRef
		}
	}
	result := map[string]string{}
	if len(pins) == 0 {
		return result, nil
	}
	var model map[string]any
	if err := yaml.Unmarshal(resolved, &model); err != nil {
		return nil, err
	}
	services, _ := model["services"].(map[string]any)
	for name, pin := range pins {
		svc, ok := services[name].(map[string]any)
		if !ok {
			return nil, ErrReconciliationChanged
		}
		svc["image"] = pin
	}
	data, err := yaml.Marshal(model)
	if err != nil {
		return nil, err
	}
	hashes, err := s.composeServiceHashes(ctx, b, data)
	if err != nil {
		return nil, err
	}
	for name := range pins {
		if hashes[name] != "" && hashes[name] == b.before[name].configHash {
			result[name] = hashes[name]
		}
	}
	return result, nil
}

func sameRepositoryPin(desired, deployed string) bool {
	repo, digest, ok := strings.Cut(deployed, "@")
	if !ok || repo == "" || !rollbackImageID.MatchString(digest) || strings.Contains(desired, "@") {
		return false
	}
	if i := strings.LastIndexByte(desired, ':'); i > strings.LastIndexByte(desired, '/') {
		desired = desired[:i]
	}
	return desired == repo
}

// Compose's hash excludes the live Engine resources. In particular docker
// update can alter CPU, memory, process limits or restart policy in place.
// Fail closed for non-default limits we cannot prove from Compose.
type inspectedDeployment struct {
	Name   string
	Config struct {
		Env    []string
		Labels map[string]string
	}
	HostConfig struct {
		RestartPolicy struct {
			Name              string
			MaximumRetryCount int
		}
		Privileged, ReadonlyRootfs                  bool
		CapAdd, CapDrop                             []string
		CpuShares, CpuPeriod, CpuQuota              int64
		CpuRealtimePeriod, CpuRealtimeRuntime       int64
		NanoCpus, BlkioWeight, Memory               int64
		MemoryReservation, MemorySwap, KernelMemory int64
		CpusetCpus, CpusetMems                      string
		PidsLimit, MemorySwappiness                 *int64
		OomKillDisable                              *bool
	}
	Mounts []struct {
		Type, Source, Destination, Name string
		RW                              bool
	}
	NetworkSettings struct {
		Networks map[string]struct{ Aliases []string }
	}
}

func verifyRecreatedService(ctx context.Context, name string, t maintenanceHealthTarget, h maintenanceServiceHealth, svc reconciliationService) string {
	if h.singleID == "" || h.instances != 1 || t.replicas != 1 || h.imageRef == "" {
		return "Only single-instance replacements can be verified. Deploy the stack."
	}
	image := inspectMaintenanceImage(ctx, h.imageRef)
	if image.id != h.imageID || strings.Contains(h.imageRef, "@") && !slices.Contains(image.repoDigests, h.imageRef) {
		return "The local image identity or repository digest could not be verified."
	}
	var live []inspectedDeployment
	var observed []dockerInspectContainer
	output := limitedio.NewBuffer(MaxComposeOutputBytes)
	cmd := exec.CommandContext(ctx, "docker", "inspect", "--", h.singleID)
	cmd.Stdout = output
	if cmd.Run() != nil || output.Err() != nil || json.Unmarshal(output.Bytes(), &live) != nil || len(live) != 1 || json.Unmarshal(output.Bytes(), &observed) != nil {
		return "Could not verify the running container."
	}
	runtime, ids := maintenanceRuntimeFingerprint(observed)
	if ids != h.containerIDs || runtime.canonical != h.runtime.canonical || !matchesComposeImage(ctx, image.id, live[0].Config.Labels["com.docker.compose.image"]) {
		return "The running container or its image identity changed."
	}
	var imageEnv []string
	env := limitedio.NewBuffer(MaxComposeOutputBytes)
	cmd = exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{json .Config.Env}}", "--", image.id)
	cmd.Stdout = env
	if cmd.Run() != nil || env.Err() != nil || json.Unmarshal(env.Bytes(), &imageEnv) != nil {
		return "Could not verify image environment defaults."
	}
	return live[0].mismatch(name, t, svc, imageEnv)
}

// The classic Engine exposes one ID. With the containerd image store
// Compose may label the platform manifest while Engine reports its index.
// Resolve the platform locally from the same immutable index.
func matchesComposeImage(ctx context.Context, id, label string) bool {
	if id == label {
		return true
	}
	if !rollbackImageID.MatchString(label) {
		return false
	}
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Os}}/{{.Architecture}}", "--", id).Output()
	if err != nil {
		return false
	}
	manifest, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--platform", strings.TrimSpace(string(out)), "--format", "{{.Id}}", "--", id).Output()
	return err == nil && strings.TrimSpace(string(manifest)) == label
}

func (c inspectedDeployment) mismatch(name string, t maintenanceHealthTarget, svc reconciliationService, imageEnv []string) string {
	for _, key := range []string{"deploy", "blkio_config", "cpu_count", "cpu_percent", "cpu_shares", "cpu_period", "cpu_quota", "cpu_rt_period", "cpu_rt_runtime", "cpus", "cpuset", "mem_limit", "mem_reservation", "mem_swappiness", "memswap_limit", "pids_limit", "oom_kill_disable"} {
		if _, ok := svc.Options[key]; ok {
			return "Declared resource limits or deploy settings require a full deployment."
		}
	}
	h := c.HostConfig
	if h.CpuShares != 0 || h.CpuPeriod != 0 || h.CpuQuota != 0 || h.CpuRealtimePeriod != 0 || h.CpuRealtimeRuntime != 0 || h.NanoCpus != 0 ||
		h.CpusetCpus != "" || h.CpusetMems != "" || h.BlkioWeight != 0 || h.Memory != 0 || h.MemoryReservation != 0 || h.MemorySwap != 0 ||
		h.KernelMemory != 0 || h.PidsLimit != nil || h.MemorySwappiness != nil || h.OomKillDisable != nil {
		return "Container resource limits require a full deployment."
	}
	restart, retries, _ := strings.Cut(svc.Restart, ":")
	if restart == "" {
		restart = "no"
	}
	if retries == "" {
		retries = "0"
	}
	if h.RestartPolicy.Name != restart || strconv.Itoa(h.RestartPolicy.MaximumRetryCount) != retries || h.Privileged != svc.Privileged ||
		h.ReadonlyRootfs != svc.ReadOnly || !slices.Equal(h.CapAdd, svc.CapAdd) || !slices.Equal(h.CapDrop, svc.CapDrop) {
		return "The restart policy or container permissions differ from Compose."
	}
	if len(t.networks) == 0 || len(c.NetworkSettings.Networks) != len(t.networks) {
		return "The attached networks differ from Compose or cannot be verified."
	}
	for _, network := range t.networks {
		endpoint, ok := c.NetworkSettings.Networks[network]
		if !ok || !slices.Contains(endpoint.Aliases, name) {
			return "The container network or service alias differs from Compose."
		}
		for _, alias := range endpoint.Aliases {
			if alias != name && alias != strings.TrimPrefix(c.Name, "/") {
				return "Additional network aliases require a full deployment."
			}
		}
	}
	if len(svc.Volumes) != len(c.Mounts) {
		return "The storage mounts differ from Compose."
	}
	for _, volume := range svc.Volumes {
		found := false
		for _, mount := range c.Mounts {
			if volume.Target != mount.Destination || volume.Type != mount.Type || volume.ReadOnly == mount.RW {
				continue
			}
			switch mount.Type {
			case "bind":
				found = mount.Source != "" && mount.Source == volume.Source
			case "volume":
				found = mount.Name != "" && mount.Name == t.namedVolumes[mount.Destination]
			}
		}
		if !found {
			return "A mount source, destination or access mode differs from Compose."
		}
	}
	if !environmentMatches(imageEnv, svc.Environment, c.Config.Env) {
		return "Container environment differs from the resolved configuration."
	}
	return ""
}

func environmentMatches(image []string, configured map[string]*string, live []string) bool {
	parse := func(items []string) map[string]string {
		result := map[string]string{}
		for _, pair := range items {
			k, v, ok := strings.Cut(pair, "=")
			if _, exists := result[k]; exists || !ok || k == "" {
				return nil
			}
			result[k] = v
		}
		return result
	}
	expected, actual := parse(image), parse(live)
	if actual == nil || expected == nil {
		return false
	}
	for k, v := range configured {
		if v == nil {
			delete(expected, k)
		} else {
			expected[k] = strings.ReplaceAll(*v, "$$", "$")
		}
	}
	// Linux Engine supplies PATH when neither the image nor Compose sets it.
	if _, ok := expected["PATH"]; !ok && actual["PATH"] == "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" {
		expected["PATH"] = actual["PATH"]
	}
	return maps.Equal(expected, actual)
}
