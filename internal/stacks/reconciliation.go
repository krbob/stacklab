package stacks

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"stacklab/internal/store"
)

var ErrReconciliationChanged = errors.New("deployment or protection settings changed or could not be verified; review the stack again")

type DeploymentReview struct {
	Status     string                    `json:"status"`
	Reason     string                    `json:"reason,omitempty"`
	Services   []DeploymentServiceReview `json:"services"`
	Revision   string                    `json:"revision,omitempty"`
	ManualOnly bool                      `json:"manual_only"`
}

type DeploymentServiceReview struct {
	Name            string   `json:"name"`
	Status          string   `json:"status"`
	Reason          string   `json:"reason,omitempty"`
	ChangedFields   []string `json:"changed_fields,omitempty"`
	EnvironmentKeys []string `json:"environment_keys,omitempty"`
	Digest          string   `json:"digest,omitempty"`
}

// Guards are the raw setting revisions read by maintenancejobs. Neither a
// client nor the job description supplies deployment evidence.
type ReconciliationRequest struct {
	Guards    map[string]string
	Revision  string
	Automatic bool
	Job       store.Job
}

type deploymentObservation struct {
	review            DeploymentReview
	previous, current store.StackDeployBaseline
	receipt           maintenanceConfigurationReceipt
	revision          string
}

func (s *ServiceReader) ReviewDeployment(ctx context.Context, id string, guards map[string]string) (DeploymentReview, error) {
	observation, err := s.observeDeployment(ctx, id, guards)
	return observation.review, err
}

// AcceptDeployment is called under the stack lease. Automatic updates also
// require two matching observations, with no intervening file or runtime edits.
func (s *ServiceReader) AcceptDeployment(ctx context.Context, id string, request ReconciliationRequest) (DeploymentReview, error) {
	if request.Job.ID == "" || (request.Automatic && request.Job.Action != "update_stacks") || (!request.Automatic && (request.Job.StackID != id || request.Revision == "")) {
		return DeploymentReview{}, ErrReconciliationChanged
	}
	s.definitionWriteMu.Lock()
	defer s.definitionWriteMu.Unlock()
	if request.Automatic {
		first, err := s.ReviewDeployment(ctx, id, request.Guards)
		if err != nil {
			return first, err
		}
		if first.Status != "ready" || first.ManualOnly {
			return first, ErrReconciliationChanged
		}
		request.Revision = first.Revision
	}
	o, err := s.observeDeployment(ctx, id, request.Guards)
	review := o.review
	if err != nil {
		return review, err
	}
	if review.Status != "ready" || review.Revision != request.Revision || (request.Automatic && review.ManualOnly) {
		return review, ErrReconciliationChanged
	}
	now := time.Now().UTC()
	o.current.LastDeployedAt, o.current.LastJobID = now, request.Job.ID
	value, err := json.Marshal(o.receipt)
	if err != nil {
		return review, err
	}
	details, _ := json.Marshal(map[string]any{"automatic": request.Automatic, "services": review.Services})
	detail := string(details)
	event := store.AuditEntry{ID: "audit_" + rand.Text(), StackID: &id, TargetType: "stack", TargetID: &id, JobID: &request.Job.ID,
		Action: "reconcile_deployment", RequestedBy: request.Job.RequestedBy, RequestedAt: now, FinishedAt: &now, Result: "succeeded", DetailJSON: &detail}
	saved, err := s.store.ReconcileDeployment(ctx, configurationKey(id), o.revision, string(value), request.Guards, o.previous, o.current, event)
	if err != nil {
		return review, err
	}
	if !saved {
		return review, ErrReconciliationChanged
	}
	review.Status, review.Revision = "accepted", ""
	return review, nil
}

func (s *ServiceReader) observeDeployment(ctx context.Context, id string, guards map[string]string) (deploymentObservation, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	o := deploymentObservation{review: DeploymentReview{Status: "blocked", Services: []DeploymentServiceReview{}}}
	blocked := func(reason string) (deploymentObservation, error) { o.review.Reason = reason; return o, nil }
	if err := s.validateStackRoot(id, false); err != nil {
		return o, err
	}
	if s.store == nil {
		return blocked("Deployment history is unavailable.")
	}
	var err error
	var exists bool
	o.previous, exists, err = s.store.StackDeployBaseline(ctx, id)
	if err != nil {
		return o, err
	}
	o.receipt, o.revision, err = s.loadMaintenanceConfiguration(ctx, id)
	if err != nil {
		return o, err
	}
	if !exists || o.revision == "" {
		return blocked("A verified full deployment is required first.")
	}
	o.current, err = s.deploymentFiles(id, "", time.Time{})
	if err != nil {
		return blocked("Could not read the stack files.")
	}
	baseline, _, err := s.CaptureMaintenanceHealth(ctx, id, nil)
	if err != nil {
		return blocked("Could not verify Compose and running containers.")
	}
	resolved, err := s.maintenanceHealthConfig(ctx, id, nil)
	if err != nil || baseline.configDigest != contentSHA256(string(resolved)) {
		return blocked("Compose changed during review.")
	}
	source, err := configurationSourceDigest([]byte(o.current.ComposeYAML))
	if err != nil {
		return blocked("Could not verify the Compose source.")
	}
	models, err := configurationModelDigests(resolved)
	if err != nil {
		return blocked("Could not verify the Compose model.")
	}
	previous, err := configurationSourceDigest([]byte(o.previous.ComposeYAML))
	if err != nil {
		return blocked("Could not verify the previous deployment.")
	}
	old, newer, ok := deploymentSources(o.previous.ComposeYAML, o.current.ComposeYAML)
	if !ok || len(newer) != len(baseline.targets) || len(o.receipt.Services) != len(newer) {
		return blocked("The project, service set or shared resources changed. Deploy the full stack.")
	}
	hashes, err := s.composeServiceHashes(ctx, baseline, resolved)
	if err != nil {
		return blocked("Could not calculate Compose service hashes.")
	}
	pins, err := s.deployedDigestHashes(ctx, baseline, resolved)
	if err != nil {
		return blocked("Could not verify deployed image digests.")
	}
	// An unchanged replica can retain a label from an older Compose version.
	// Trust it only when its saved model, runtime and container identity match.
	prior := maps.Clone(pins)
	for name, h := range baseline.before {
		saved := o.receipt.Services[name]
		if saved.Model == models[name] && saved.Containers == h.containerIDs && h.runtime.matches(saved.Runtime) {
			prior[name] = h.configHash
		}
	}
	eligibility := evaluateRollbackEligibility(baseline, nil, hashes, prior, nil)
	var model reconciliationModel
	if yaml.Unmarshal(resolved, &model) != nil {
		return blocked("Could not inspect service definitions.")
	}
	identities := map[string]string{}
	changed, invalid := false, false
	for _, name := range slices.Sorted(maps.Keys(baseline.targets)) {
		h, saved := baseline.before[name], o.receipt.Services[name]
		identities[name] = h.identity
		item := DeploymentServiceReview{Name: name, Status: "unchanged"}
		next := maintenanceConfigurationService{Source: source, Model: models[name], Runtime: h.runtime.canonical, Containers: h.containerIDs}
		item.EnvironmentKeys, item.ChangedFields = deploymentChanges(old[name], newer[name])
		switch {
		case saved.Source != previous || saved.Model == "" || saved.Containers == "" || saved.Runtime == "" || next.Runtime == "" || next.Containers == "" || next.Model == "":
			item.Reason = "A complete verified deployment is required."
		case len(eligibility.reasons[name]) > 0:
			item.Reason = strings.Join(eligibility.reasons[name], " ")
		case saved.Containers == next.Containers:
			if !h.runtime.matches(saved.Runtime) {
				item.Reason = "The existing container was modified outside Compose. Recreate it before updating."
			} else if saved.Model != next.Model || !reflect.DeepEqual(old[name], newer[name]) {
				item.Reason = "The working definition has changes that have not been deployed."
			}
		default:
			item.Status = "recreated"
			if len(item.ChangedFields) != 0 || (saved.Model != next.Model && !verifiedEnvironmentChange(resolved, name, item.EnvironmentKeys, old[name], saved.Model)) {
				o.review.ManualOnly = true
			}
			if pins[name] != "" {
				item.Status = "digest"
				_, item.Digest, _ = strings.Cut(h.imageRef, "@")
				o.review.ManualOnly = true
				if saved.Model != next.Model {
					item.Reason = "The deployment differs by more than the image digest."
				}
			} else if h.imageRef != baseline.targets[name].image {
				item.Reason = "The deployed image reference does not match Compose."
			}
			if item.Reason == "" {
				item.Reason = verifyRecreatedService(ctx, name, baseline.targets[name], h, model.Services[name])
			}
			changed = true
		}
		if item.Reason != "" {
			invalid = true
			item.Status = "blocked"
		}
		o.review.Services = append(o.review.Services, item)
		o.receipt.Services[name] = next
	}
	if invalid {
		return blocked("Resolve the blocked services before accepting this deployment.")
	}
	if !changed {
		if source != previous {
			return blocked("Deploy the working configuration before updating.")
		}
		o.review.Status = "current"
		return o, nil
	}
	// Cover replacements during image inspection, including restarts and
	// in-place docker update changes which do not affect Compose labels.
	live, err := observeDeploymentHealth(ctx, baseline.project, baseline.targets, baseline.before, true)
	if err != nil {
		return blocked("Could not verify the full running project. Check for orphan containers or changes during review.")
	}
	for name, h := range baseline.before {
		current := live[name]
		if !current.ready || current.unverified || current.resourceDrift || current.identity != h.identity || current.runtime.canonical != h.runtime.canonical {
			return blocked("The running deployment changed during review.")
		}
	}
	latest, err := s.maintenanceHealthConfig(ctx, id, nil)
	if err != nil || contentSHA256(string(latest)) != baseline.configDigest {
		return blocked("The resolved Compose configuration changed during review.")
	}
	files, err := s.deploymentFiles(id, "", time.Time{})
	if err != nil || files != o.current {
		return blocked("The stack files changed during review.")
	}
	o.review.Status = "ready"
	o.review.Revision, err = canonicalConfigurationDigest([]any{id, guards, o.revision, o.previous.LastDeployedAt, o.current.ComposeSHA256, o.current.EnvSHA256, o.current.EnvExists, baseline.configDigest, o.receipt, identities})
	return o, err
}

func deploymentSources(before, after string) (map[string]any, map[string]any, bool) {
	read := func(raw string) (map[string]any, map[string]any) {
		var project map[string]any
		if yaml.Unmarshal([]byte(raw), &project) != nil {
			return nil, nil
		}
		services, _ := project["services"].(map[string]any)
		delete(project, "services")
		return project, services
	}
	a, old := read(before)
	b, current := read(after)
	return old, current, old != nil && current != nil && reflect.DeepEqual(a, b) && slices.Equal(slices.Sorted(maps.Keys(old)), slices.Sorted(maps.Keys(current)))
}

// Do not return values or raw YAML. Keep unknown fields out of diagnostics.
func deploymentChanges(before, after any) (keys, fields []string) {
	a, _ := before.(map[string]any)
	b, _ := after.(map[string]any)
	x, _ := a["environment"].(map[string]any)
	y, _ := b["environment"].(map[string]any)
	for _, key := range changedKeys(x, y) {
		if environmentKey.MatchString(key) {
			keys = append(keys, key)
		}
	}
	for _, key := range changedKeys(a, b) {
		if key == "environment" && len(keys) > 0 {
			continue
		}
		if environmentKey.MatchString(key) {
			fields = append(fields, key)
		} else {
			fields = append(fields, "other")
		}
	}
	return keys, slices.Compact(fields)
}

func changedKeys(a, b map[string]any) []string {
	var result []string
	for k, v := range a {
		if other, ok := b[k]; !ok || !reflect.DeepEqual(v, other) {
			result = append(result, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			result = append(result, k)
		}
	}
	slices.Sort(result)
	return result
}

// Prove that reverting just the visible inline environment edits recreates
// the previous resolved model. Interpolation, env_file or a simultaneous
// change elsewhere must never silently widen automatic acceptance.
func verifiedEnvironmentChange(resolved []byte, name string, keys []string, before any, expected string) bool {
	if len(keys) == 0 {
		return false
	}
	var project map[string]any
	if yaml.Unmarshal(resolved, &project) != nil {
		return false
	}
	services, _ := project["services"].(map[string]any)
	service, _ := services[name].(map[string]any)
	if service == nil {
		return false
	}
	env, _ := service["environment"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	previous, _ := before.(map[string]any)
	old, _ := previous["environment"].(map[string]any)
	for _, key := range keys {
		if value, ok := old[key]; ok {
			env[key] = value
		} else {
			delete(env, key)
		}
	}
	if len(env) == 0 {
		delete(service, "environment")
	} else {
		service["environment"] = env
	}
	data, err := yaml.Marshal(project)
	if err != nil {
		return false
	}
	models, err := configurationModelDigests(data)
	return err == nil && models[name] == expected
}
