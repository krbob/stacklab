package stacks

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestRollbackEligibilityExplainsEveryUnavailableOriginal(t *testing.T) {
	hash := strings.Repeat("a", 64)
	for _, scenario := range []string{"eligible", "unverified", "secrets and unverified", "completion", "replicas", "mixed image", "config drift", "resource drift", "hash unavailable", "prior rollback"} {
		t.Run(scenario, func(t *testing.T) {
			health := maintenanceServiceHealth{ready: true, instances: 1, containerCount: 1, imageID: "sha256:" + hash, configHash: hash}
			target := maintenanceHealthTarget{}
			prior := map[string]string{}
			var hashErr error
			var want []string
			switch scenario {
			case "unverified":
				health.unverified = true
				want = []string{"confirmed readiness"}
			case "secrets and unverified":
				health.unverified, target.externalDefinitions = true, true
				want = []string{"confirmed readiness", "Compose secrets or configs"}
			case "completion":
				target.completionExpected = true
				want = []string{"Completion-only"}
			case "replicas":
				target.explicitScale, target.replicas = true, 2
				want = []string{"replica count"}
			case "mixed image":
				health.imageID = ""
				want = []string{"uniform original image"}
			case "config drift":
				health.configHash = strings.Repeat("b", 64)
				want = []string{"differs from the deployed"}
			case "resource drift":
				health.resourceDrift = true
				want = []string{"differs from the deployed"}
			case "hash unavailable":
				hashErr = errors.New("hash command unavailable")
				want = []string{"hash could not be verified"}
			case "prior rollback":
				health.configHash = strings.Repeat("b", 64)
				prior["app"] = health.configHash
			}
			baseline := MaintenanceHealthBaseline{targets: map[string]maintenanceHealthTarget{"app": target, "off": target}, before: map[string]maintenanceServiceHealth{"app": health, "off": health}}
			review := evaluateRollbackEligibility(baseline, []string{"app"}, map[string]string{"app": hash}, prior, hashErr)
			if slices.Contains(review.services, "app") != (len(want) == 0) {
				t.Fatalf("wrong eligibility: %+v", review)
			}
			for _, reason := range want {
				if !strings.Contains(strings.Join(review.reasons["app"], " "), reason) {
					t.Fatalf("missing reason %q: %+v", reason, review)
				}
			}
			if _, found := review.reasons["off"]; found || slices.Contains(review.services, "off") {
				t.Fatal("an unselected service entered the review")
			}
		})
	}
}
