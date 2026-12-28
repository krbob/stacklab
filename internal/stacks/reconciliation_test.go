package stacks

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestReconciliationEvidenceForEnvironmentOnly(t *testing.T) {
	before := "name: app\nservices:\n  web:\n    image: web:latest\n    environment:\n      TOKEN: private-value\n"
	after := before + "      DISABLED_PROCESSORS: json\n"
	old, next, ok := deploymentSources(before, after)
	if !ok {
		t.Fatal("environment edit classified as project edit")
	}
	expected, err := configurationModelDigests([]byte(before))
	if err != nil {
		t.Fatal(err)
	}
	keys, fields := deploymentChanges(old["web"], next["web"])
	if !slices.Equal(keys, []string{"DISABLED_PROCESSORS"}) || len(fields) != 0 || !verifiedEnvironmentChange([]byte(after), "web", keys, old["web"], expected["web"]) {
		t.Fatalf("environment edit: %q %q", keys, fields)
	}
	for _, change := range []string{"    privileged: true", "    volumes: [unexpected:/state]", "    networks: [other]"} {
		if verifiedEnvironmentChange([]byte(after+change+"\n"), "web", keys, old["web"], expected["web"]) {
			t.Fatalf("silently accepted %s", change)
		}
	}
	if _, _, ok := deploymentSources(before, after+"networks: {other: {external: true}}\n"); ok {
		t.Fatal("shared network change accepted")
	}
	if _, _, ok := deploymentSources(before, after+"  other: {image: other}\n"); ok {
		t.Fatal("service set change accepted")
	}
}

func TestReconciliationRejectsRuntimeChanges(t *testing.T) {
	const raw = `{"Config":{"Env":["TOKEN=private-value"]},"HostConfig":{"RestartPolicy":{"Name":"unless-stopped"}},"Mounts":[{"Type":"bind","Source":"/original","Destination":"/app","RW":true}],"NetworkSettings":{"Networks":{"front":{"Aliases":["web"]}}}}`
	target := maintenanceHealthTarget{networks: []string{"front"}}
	var svc reconciliationService
	if err := yaml.Unmarshal([]byte("restart: unless-stopped\nenvironment: {TOKEN: private-value}\nvolumes: [{type: bind, source: /original, target: /app}]\n"), &svc); err != nil {
		t.Fatal(err)
	}
	check := func(input string) string {
		var live inspectedDeployment
		if err := json.Unmarshal([]byte(input), &live); err != nil {
			t.Fatal(err)
		}
		return live.mismatch("web", target, svc, nil)
	}
	if why := check(raw); why != "" {
		t.Fatal(why)
	}
	for _, value := range []string{"null", "false"} {
		withOOM := strings.Replace(raw, `"HostConfig":{`, `"HostConfig":{"OomKillDisable":`+value+",", 1)
		if why := check(withOOM); why != "" {
			t.Errorf("OomKillDisable=%s: unexpected result %q", value, why)
		}
	}
	for _, edit := range [][2]string{
		{"private-value", "changed"}, {"unless-stopped", "always"}, {"/original", "/unrelated"},
		{`"RW":true`, `"RW":false`}, {"front", "different"}, {"web", "other"},
		{`"HostConfig":{`, `"HostConfig":{"Memory":1024,`},
		{`"HostConfig":{`, `"HostConfig":{"OomKillDisable":true,`},
		{`"HostConfig":{`, `"HostConfig":{"Privileged":true,`},
	} {
		if why := check(strings.Replace(raw, edit[0], edit[1], 1)); why == "" || strings.Contains(why, "private-value") {
			t.Fatalf("unexpected result for %q: %q", edit[0], why)
		}
	}
	if environmentMatches(nil, nil, []string{"UNEXPECTED=extra"}) || environmentMatches([]string{"VAR=v"}, nil, []string{"VAR=v", "VAR=v"}) {
		t.Fatal("unexplained or duplicate variables accepted")
	}
}

func TestReviewPinnedImageRepository(t *testing.T) {
	pin := "registry:5000/org/web@sha256:" + strings.Repeat("a", 64)
	if !sameRepositoryPin("registry:5000/org/web:latest", pin) || !sameRepositoryPin("registry:5000/org/web", pin) {
		t.Fatal("matching image pin rejected")
	}
	for _, other := range []string{"other/web:latest", "registry:5000/org/other", pin} {
		if sameRepositoryPin(other, pin) {
			t.Fatalf("accepted unrelated tag or changed pin: %s", other)
		}
	}
	if sameRepositoryPin("registry:5000/org/web", pin[:40]) {
		t.Fatal("invalid digest accepted")
	}
}
