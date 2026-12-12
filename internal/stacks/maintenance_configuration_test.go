package stacks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stacklab/internal/config"
	"stacklab/internal/store"
)

func TestConfigurationModelAcrossComposeRepresentations(t *testing.T) {
	old := `name: test
services:
  app:
    image: test:latest
    environment: {TOKEN: original}
    volumes:
      - {type: bind, source: /data, target: /data, bind: {create_host_path: true}}
      - {type: bind, source: /config, target: /config, bind: {}}
    ports: [{target: 80, published: "8080"}]
    cap_add: [NET_ADMIN]
networks: {default: {name: test_default}}
`
	newer := strings.ReplaceAll(strings.ReplaceAll(old, "create_host_path: true", ""), "source: /config, target: /config, bind: {}", "source: /config, target: /config, bind: {create_host_path: false}")
	baseline, err := configurationModelDigests([]byte(old))
	if err != nil {
		t.Fatal(err)
	}
	equivalent, err := configurationModelDigests([]byte(newer))
	if err != nil || baseline["app"] != equivalent["app"] {
		t.Fatalf("representation change altered model digest: %v", err)
	}
	for _, change := range [][2]string{{"TOKEN: original", "TOKEN: changed"}, {"source: /data", "source: /other"}, {"target: /data", "target: /other"}, {"8080", "9090"}, {"NET_ADMIN", "SYS_ADMIN"}, {"test_default", "another_network"}, {"image: test:latest", "image: test:other"}, {"cap_add: [NET_ADMIN]", "cap_add: [NET_ADMIN]\n    privileged: true"}, {"cap_add: [NET_ADMIN]", "cap_add: [NET_ADMIN]\n    future_field: restrictive"}} {
		got, err := configurationModelDigests([]byte(strings.ReplaceAll(newer, change[0], change[1])))
		if err != nil || got["app"] == baseline["app"] {
			t.Errorf("lost configuration change %q: %v", change[0], err)
		}
	}
	a, _ := configurationSourceDigest([]byte(old))
	b, _ := configurationSourceDigest([]byte(strings.ReplaceAll(old, "create_host_path: true", "create_host_path: false")))
	if a == b {
		t.Fatal("source digest must preserve directory creation policy")
	}
	c, _ := configurationSourceDigest([]byte("# comment\n" + old))
	if a != c {
		t.Fatal("comments should not change source digest")
	}
}

const runtimeFixture = `{"Id":"abc","Image":"sha256:original","Config":{"Env":["TOKEN=secret"],"Labels":{"com.docker.compose.config-hash":"old"}},"HostConfig":{"Privileged":false,"Memory":1024,"PortBindings":{"80/tcp":[{"HostPort":"8080"}]}},"Mounts":[{"Source":"/data","Destination":"/data","RW":true}],"State":{"Status":"running","StartedAt":"first"},"RestartCount":0,"NetworkSettings":{"Networks":{"default":{"NetworkID":"net1","Aliases":["app"],"IPAddress":"172.18.0.2","EndpointID":"ep1","MacAddress":"aa"}}}}`

func TestRuntimeConfigurationDetectsDriftWithoutLifecycleNoise(t *testing.T) {
	digest := func(value string) string {
		t.Helper()
		var c dockerInspectContainer
		if err := json.Unmarshal([]byte(value), &c); err != nil {
			t.Fatal(err)
		}
		d, _ := maintenanceRuntimeFingerprint([]dockerInspectContainer{c})
		return d
	}
	baseline := digest(runtimeFixture)
	if baseline == "" {
		t.Fatal("no runtime fingerprint")
	}
	for _, change := range [][2]string{{"secret", "changed"}, {"original", "different"}, {"abc", "new-container"}, {"false", "true"}, {"1024", "2048"}, {"8080", "9090"}, {`"Source":"/data"`, `"Source":"/other"`}, {`"RW":true`, `"RW":false`}, {"net1", "net2"}, {`["app"]`, `["other"]`}} {
		if digest(strings.ReplaceAll(runtimeFixture, change[0], change[1])) == baseline {
			t.Errorf("missed runtime change %q", change[0])
		}
	}
	for _, change := range [][2]string{{"first", "later"}, {`"RestartCount":0`, `"RestartCount":2`}, {"172.18.0.2", "172.18.0.3"}, {"ep1", "ep2"}, {`"aa"`, `"bb"`}, {`"running"`, `"exited"`}} {
		if digest(strings.ReplaceAll(runtimeFixture, change[0], change[1])) != baseline {
			t.Errorf("lifecycle change affected fingerprint %q", change[0])
		}
	}
}

func TestConfigurationReceiptFailsClosedAndIsReadOnly(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "stacks", "demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	resolved := []byte("name: demo\nservices:\n  app:\n    image: demo\n")
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), resolved, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reader := NewServiceReader(config.Config{RootDir: root}, nil)
	reader.AttachStore(db)
	source, models, err := reader.maintenanceConfigurationDigests("demo", resolved)
	if err != nil {
		t.Fatal(err)
	}
	saved := maintenanceConfigurationReceipt{Version: 1, Services: map[string]maintenanceConfigurationService{"app": {Source: source, Model: models["app"], Runtime: "runtime", Containers: "containers"}}}
	value, _ := json.Marshal(saved)
	if err := db.SetAppSetting(t.Context(), configurationKey("demo"), string(value), time.Now()); err != nil {
		t.Fatal(err)
	}
	baseline := MaintenanceHealthBaseline{stackID: "demo", before: map[string]maintenanceServiceHealth{"app": {configHash: strings.Repeat("a", 64), runtimeFingerprint: "runtime", containerIDs: "containers"}}}
	before, revision, _ := db.AppSettingWithRevision(t.Context(), configurationKey("demo"))
	verified, prior, err := reader.verifyMaintenanceConfiguration(t.Context(), baseline, resolved, nil)
	if err != nil || verified.before["app"].resourceDrift || prior["app"] != baseline.before["app"].configHash {
		t.Fatalf("cross-version proof rejected: %v", err)
	}
	for _, kind := range []string{"runtime", "containers", "environment", "source"} {
		t.Run(kind, func(t *testing.T) {
			b := baseline
			b.before = map[string]maintenanceServiceHealth{"app": baseline.before["app"]}
			h := b.before["app"]
			current := resolved
			switch kind {
			case "runtime":
				h.runtimeFingerprint = "drift"
			case "containers":
				h.containerIDs = "recreated"
			case "environment":
				current = []byte(strings.ReplaceAll(string(resolved), "image: demo", "image: demo\n    environment: {TOKEN: changed}"))
			case "source":
				if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(string(resolved)+"    privileged: true\n"), 0600); err != nil {
					t.Fatal(err)
				}
				defer os.WriteFile(filepath.Join(dir, "compose.yaml"), resolved, 0600)
			}
			b.before["app"] = h
			got, _, err := reader.verifyMaintenanceConfiguration(t.Context(), b, current, map[string]string{"app": h.configHash})
			if err != nil || !got.before["app"].resourceDrift {
				t.Fatalf("did not reject %s despite matching legacy hash: %v", kind, err)
			}
		})
	}
	after, revisionAfter, _ := db.AppSettingWithRevision(t.Context(), configurationKey("demo"))
	if before != after || revision != revisionAfter {
		t.Fatal("eligibility review wrote evidence")
	}
	if err := db.SetAppSetting(t.Context(), configurationKey("demo"), `{"version":99,"services":{}}`, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reader.verifyMaintenanceConfiguration(t.Context(), baseline, resolved, nil); err == nil {
		t.Fatal("accepted unknown receipt version")
	}
	if err := db.RemoveStackDefinitionState(t.Context(), "demo"); err != nil {
		t.Fatal(err)
	}
	if _, exists, _ := db.AppSetting(t.Context(), configurationKey("demo")); exists {
		t.Fatal("removed stack retained receipt")
	}
}

func TestRuntimeMountAndAliasOrderIsNotDrift(t *testing.T) {
	var raw map[string]any
	if err := json.Unmarshal([]byte(runtimeFixture), &raw); err != nil {
		t.Fatal(err)
	}
	raw["Mounts"] = append(raw["Mounts"].([]any), map[string]any{"Source": "/config", "Destination": "/config", "RW": false})
	endpoint := raw["NetworkSettings"].(map[string]any)["Networks"].(map[string]any)["default"].(map[string]any)
	endpoint["Aliases"] = []any{"app", "service"}
	endpoint["DNSNames"] = []any{"container", "app", "abc"}
	digest := func() string {
		t.Helper()
		data, _ := json.Marshal(raw)
		var c dockerInspectContainer
		if err := json.Unmarshal(data, &c); err != nil {
			t.Fatal(err)
		}
		return c.runtimeFingerprint
	}
	original := digest()
	mounts := raw["Mounts"].([]any)
	mounts[0], mounts[1] = mounts[1], mounts[0]
	endpoint["Aliases"] = []any{"service", "app"}
	endpoint["DNSNames"] = []any{"abc", "app", "container"}
	if got := digest(); got != original {
		t.Fatal("equivalent inspect enumeration order invalidated receipt")
	}
	mounts[0].(map[string]any)["RW"] = true
	if got := digest(); got == original {
		t.Fatal("sorting hid changed mount permission")
	}
}
