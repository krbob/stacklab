package stacks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"gopkg.in/yaml.v3"
	"stacklab/internal/limitedio"
)

// A receipt is evidence captured while the installed Compose can still verify
// the deployed labels. It never makes an unknown deployment trusted. Version 1
// binds the source, effective model, image IDs and actual container configuration.
// Only digests are persisted: resolved environments can contain credentials.
type maintenanceConfigurationReceipt struct {
	Version  int                                        `json:"version"`
	Services map[string]maintenanceConfigurationService `json:"services"`
}
type maintenanceConfigurationService struct {
	Source     string `json:"source"`
	Model      string `json:"model"`
	Runtime    string `json:"runtime"`
	Containers string `json:"containers"`
}

func configurationKey(stackID string) string { return "maintenance.configuration." + stackID }

func canonicalConfigurationDigest(value any) (string, error) {
	b, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return contentSHA256(string(b)), nil
}

func configurationSourceDigest(source []byte) (string, error) {
	var model map[string]any
	if err := yaml.Unmarshal(source, &model); err != nil {
		return "", err
	}
	if model == nil {
		return "", errors.New("empty Compose source")
	}
	return canonicalConfigurationDigest(model)
}

func configurationModelDigests(resolved []byte) (map[string]string, error) {
	var model map[string]any
	if err := yaml.Unmarshal(resolved, &model); err != nil {
		return nil, err
	}
	services, ok := model["services"].(map[string]any)
	if !ok {
		return nil, errors.New("missing resolved services")
	}
	delete(model, "services")
	result := map[string]string{}
	for name, value := range services {
		service, ok := value.(map[string]any)
		if !ok {
			return nil, errors.New("invalid resolved service")
		}
		// Compose 2.26 omits false, whereas 5.8 omits true for this flag.
		// It controls host directory creation, not the existing mount. The complete
		// source digest separately protects this policy (including explicit changes).
		// All other mount attributes and unknown fields remain part of the digest.
		volumes, _ := service["volumes"].([]any)
		for _, value := range volumes {
			volume, _ := value.(map[string]any)
			if volume["type"] != "bind" {
				continue
			}
			bind, _ := volume["bind"].(map[string]any)
			delete(bind, "create_host_path")
			if len(bind) == 0 {
				delete(volume, "bind")
			}
		}
		digest, err := canonicalConfigurationDigest(map[string]any{"project": model, "service": service})
		if err != nil {
			return nil, err
		}
		result[name] = digest
	}
	return result, nil
}

// Version 1 receipts predate DNS normalization. Accept the exact inspected
// representation and the pre-restart null representation as well as the
// canonical arrays. Only the canonical digest is written on new deployments.
type runtimeDigests struct {
	canonical, inspected, nullDNS string
}

func (d runtimeDigests) matches(saved string) bool {
	return saved != "" && d.canonical != "" && (saved == d.canonical || saved == d.inspected || saved == d.nullDNS)
}

// Docker can reload unset DNS lists as [] after a daemon restart. Never
// synthesize missing keys or change a populated list (including its order).
// The projection is private to UnmarshalJSON and discarded after hashing.
func inspectRuntimeDigests(stable map[string]any) (runtimeDigests, error) {
	raw, err := canonicalConfigurationDigest(stable)
	if err != nil {
		return runtimeDigests{}, err
	}
	d := runtimeDigests{canonical: raw, inspected: raw, nullDNS: raw}
	host, _ := stable["HostConfig"].(map[string]any)
	var empty []string
	hasNull, hasArray := false, false
	for _, k := range []string{"Dns", "DnsOptions", "DnsSearch"} {
		v, exists := host[k]
		if !exists {
			continue
		}
		if list, ok := v.([]any); ok && len(list) == 0 {
			hasArray = true
		} else if v == nil {
			hasNull = true
		} else {
			continue
		}
		empty = append(empty, k)
	}
	if hasNull {
		for _, k := range empty {
			host[k] = []any{}
		}
		if d.canonical, err = canonicalConfigurationDigest(stable); err != nil {
			return runtimeDigests{}, err
		}
	}
	if hasArray {
		for _, k := range empty {
			host[k] = nil
		}
		d.nullDNS, err = canonicalConfigurationDigest(stable)
	}
	return d, err
}

// Preserve the complete Engine configuration, including fields unknown to our
// UI model. Exclude only observed lifecycle/address allocation fields. Container
// IDs and actual image IDs are included, so recreation needs new verification.
func (c *dockerInspectContainer) UnmarshalJSON(data []byte) error {
	c.runtime = runtimeDigests{}
	type plain dockerInspectContainer
	if err := json.Unmarshal(data, (*plain)(c)); err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	stable := map[string]any{}
	for _, key := range []string{"Id", "Image", "Config", "HostConfig", "Mounts"} {
		if len(raw[key]) == 0 {
			return nil
		}
		var value any
		decoder := json.NewDecoder(bytes.NewReader(raw[key]))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		stable[key] = value
	}
	// Inspect reports mounts as a collection; its enumeration order is not
	// container configuration. Preserve every attribute and duplicate, while
	// retaining the requested mount ordering separately in HostConfig.
	if mounts, ok := stable["Mounts"].([]any); ok {
		slices.SortFunc(mounts, func(a, b any) int {
			left, _ := json.Marshal(a)
			right, _ := json.Marshal(b)
			return bytes.Compare(left, right)
		})
	}
	var network struct{ Networks map[string]map[string]any }
	decoder := json.NewDecoder(bytes.NewReader(raw["NetworkSettings"]))
	decoder.UseNumber()
	if err := decoder.Decode(&network); err != nil {
		return err
	}
	for _, endpoint := range network.Networks {
		for _, key := range []string{"EndpointID", "Gateway", "IPAddress", "IPPrefixLen", "IPv6Gateway", "GlobalIPv6Address", "GlobalIPv6PrefixLen", "MacAddress"} {
			delete(endpoint, key)
		}
		for _, key := range []string{"Aliases", "DNSNames"} {
			if names, ok := endpoint[key].([]any); ok {
				slices.SortFunc(names, func(a, b any) int {
					left, _ := json.Marshal(a)
					right, _ := json.Marshal(b)
					return bytes.Compare(left, right)
				})
			}
		}
	}
	stable["Networks"] = network.Networks
	var err error
	c.runtime, err = inspectRuntimeDigests(stable)
	return err
}

func maintenanceRuntimeFingerprint(containers []dockerInspectContainer) (runtimeDigests, string) {
	if len(containers) == 0 {
		return runtimeDigests{}, ""
	}
	records := make(map[string]string, len(containers))
	for _, c := range containers {
		if c.ID == "" || c.runtime.canonical == "" {
			return runtimeDigests{}, ""
		}
		if _, duplicate := records[c.ID]; duplicate {
			return runtimeDigests{}, ""
		}
		records[c.ID] = c.runtime.canonical
	}
	var runtime runtimeDigests
	runtime.canonical, _ = canonicalConfigurationDigest(records)
	for _, c := range containers {
		records[c.ID] = c.runtime.inspected
	}
	runtime.inspected, _ = canonicalConfigurationDigest(records)
	for _, c := range containers {
		records[c.ID] = c.runtime.nullDNS
	}
	runtime.nullDNS, _ = canonicalConfigurationDigest(records)
	ids, _ := canonicalConfigurationDigest(slices.Sorted(maps.Keys(records)))
	return runtime, ids
}

func (s *ServiceReader) loadMaintenanceConfiguration(ctx context.Context, stackID string) (maintenanceConfigurationReceipt, string, error) {
	receipt := maintenanceConfigurationReceipt{Version: 1, Services: map[string]maintenanceConfigurationService{}}
	if s.store == nil {
		return receipt, "", nil
	}
	value, revision, err := s.store.AppSettingWithRevision(ctx, configurationKey(stackID))
	if err != nil || revision == "" {
		return receipt, revision, err
	}
	if err := json.Unmarshal([]byte(value), &receipt); err != nil || receipt.Version != 1 || receipt.Services == nil {
		return receipt, revision, errors.New("unsupported or invalid deployed configuration receipt")
	}
	return receipt, revision, nil
}

func (s *ServiceReader) maintenanceConfigurationDigests(stackID string, resolved []byte) (string, map[string]string, error) {
	source, err := limitedio.ReadFile(stackPaths(s.cfg.RootDir, stackID).ComposeFilePath, MaxDefinitionFileBytes)
	if err != nil {
		return "", nil, err
	}
	sourceHash, err := configurationSourceDigest(source)
	if err != nil {
		return "", nil, err
	}
	models, err := configurationModelDigests(resolved)
	return sourceHash, models, err
}

// Reading eligibility never writes a receipt. A stale/unknown receipt fails
// closed even if an old Compose label still matches (e.g. docker update).
func (s *ServiceReader) verifyMaintenanceConfiguration(ctx context.Context, baseline MaintenanceHealthBaseline, resolved []byte, prior map[string]string) (MaintenanceHealthBaseline, map[string]string, error) {
	receipt, _, err := s.loadMaintenanceConfiguration(ctx, baseline.stackID)
	if err != nil || len(receipt.Services) == 0 {
		return baseline, prior, err
	}
	source, models, err := s.maintenanceConfigurationDigests(baseline.stackID, resolved)
	if err != nil {
		return baseline, prior, err
	}
	baseline.before = maps.Clone(baseline.before)
	prior = maps.Clone(prior)
	if prior == nil {
		prior = map[string]string{}
	}
	for name, health := range baseline.before {
		saved, exists := receipt.Services[name]
		if !exists {
			continue
		}
		if saved.Source == source && saved.Model == models[name] && saved.Model != "" && health.runtime.matches(saved.Runtime) && saved.Containers == health.containerIDs {
			prior[name] = health.configHash
		} else {
			health.resourceDrift = true
			baseline.before[name] = health
		}
	}
	return baseline, prior, nil
}

// RecordMaintenanceConfiguration bootstraps evidence before a Compose upgrade.
// Call under the host maintenance lease. Existing receipts may not be silently
// replaced; only an explicit successful deployment may verify new containers.
func (s *ServiceReader) RecordMaintenanceConfiguration(ctx context.Context, stackID string, names []string) ([]string, error) {
	return s.recordMaintenanceConfiguration(ctx, stackID, names, false)
}

// RecordDeploymentConfiguration refreshes only the verified deployed services.
// It must not mark the entire source file as deployed after a partial update.
func (s *ServiceReader) RecordDeploymentConfiguration(ctx context.Context, stackID string, names []string) error {
	_, err := s.recordMaintenanceConfiguration(ctx, stackID, names, true)
	return err
}

// Compose up can finish before Docker's first healthcheck. Keep the stack
// lease while waiting for those replicas. Only the original deployment may
// become eligible, even if a different container is healthy by the next poll.
func awaitStartingReplicas(ctx context.Context, baseline MaintenanceHealthBaseline, interval time.Duration, observe maintenanceObserver) {
	pending := make(map[string]maintenanceHealthTarget)
	for name, h := range baseline.before {
		if h.starting && !h.regression && h.containerIDs != "" && h.runtime.canonical != "" {
			pending[name] = baseline.targets[name]
		}
	}
	if len(pending) == 0 {
		return
	}
	waitCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for len(pending) > 0 {
		select {
		case <-waitCtx.Done():
			return
		case <-ticker.C:
		}
		current, err := observe(waitCtx, baseline.project, pending, baseline.before)
		if err != nil {
			return
		}
		for name := range pending {
			initial, now := baseline.before[name], current[name]
			if initial.identity != now.identity || initial.containerIDs != now.containerIDs || initial.runtime.canonical != now.runtime.canonical {
				delete(pending, name)
				continue
			}
			if !now.starting || now.regression {
				baseline.before[name] = now
				delete(pending, name)
			}
		}
	}
}

func (s *ServiceReader) recordMaintenanceConfiguration(ctx context.Context, stackID string, names []string, deployed bool) ([]string, error) {
	if s.store == nil {
		return nil, nil
	}
	receipt, revision, err := s.loadMaintenanceConfiguration(ctx, stackID)
	if err != nil {
		return nil, err
	}
	baseline, _, err := s.CaptureMaintenanceHealth(ctx, stackID, names)
	if err != nil {
		return nil, err
	}
	if deployed {
		awaitStartingReplicas(ctx, baseline, maintenanceHealthPoll, observeMaintenanceHealth)
	}
	resolved, err := s.maintenanceHealthConfig(ctx, stackID, names)
	if err != nil || contentSHA256(string(resolved)) != baseline.configDigest {
		return nil, errors.New("configuration changed during verification")
	}
	canonical, prior, hashErr := s.rollbackConfigHashes(ctx, baseline, resolved)
	if hashErr != nil {
		return nil, errors.New("could not verify deployment with the installed Compose")
	}
	review := evaluateRollbackEligibility(baseline, names, canonical, prior, nil)
	source, models, err := s.maintenanceConfigurationDigests(stackID, resolved)
	if err != nil {
		return nil, err
	}
	recorded := []string{}
	for _, name := range review.services {
		health := baseline.before[name]
		if health.runtime.canonical == "" || health.containerIDs == "" {
			continue
		}
		next := maintenanceConfigurationService{Source: source, Model: models[name], Runtime: health.runtime.canonical, Containers: health.containerIDs}
		if old, exists := receipt.Services[name]; exists && old != next {
			// A full deployment can leave an unchanged service running while
			// another service changes the shared source file. Rebind its source
			// only when both the effective model and actual runtime still match.
			if !deployed || (old.Containers == next.Containers && (old.Model != next.Model || !health.runtime.matches(old.Runtime))) {
				continue
			}
		}
		receipt.Services[name] = next
		recorded = append(recorded, name)
	}
	if len(recorded) == 0 {
		return recorded, nil
	}
	value, err := json.Marshal(receipt)
	if err != nil {
		return nil, err
	}
	saved, err := s.store.CompareAndSetAppSetting(ctx, configurationKey(stackID), string(value), revision, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if !saved {
		return nil, errors.New("deployed configuration receipt changed concurrently")
	}
	return recorded, nil
}
