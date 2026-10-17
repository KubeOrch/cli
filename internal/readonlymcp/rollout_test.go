package readonlymcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func rolloutArguments() map[string]any {
	return map[string]any{keyWorkspaceID: fixtureWorkspaceID, keyRegistrationID: fixtureLiteral423456789abcdef123456789, keyEnvironmentID: fixtureLiteral323456789abcdef123456789, keyNamespace: "team-a", keyResourceID: rolloutHash("deployments", "team-a", "checkout"), keyResourceUID: "deployment-current-uid"}
}
func rolloutFixture(now time.Time) map[string]any {
	condition := func(typ, reason string) map[string]any {
		return map[string]any{"type": typ, keyStatus: "True", "reasonCode": reason}
	}
	facts := func(kind string) map[string]any {
		return map[string]any{keySchemaVersion: "kubeorch.rollout-object.v1", keyKind: kind, "generation": float64(2), keyObservedGeneration: float64(2), "revision": float64(2), "desiredReplicas": float64(1), "replicas": float64(1), "readyReplicas": float64(1), "availableReplicas": float64(1), "deleting": false, "conditions": []any{}}
	}
	d := facts("Deployment")
	d["updatedReplicas"], d["unavailableReplicas"], d["paused"] = float64(1), float64(0), false
	d["conditions"] = []any{condition("Progressing", "NewReplicaSetAvailable"), condition("Available", "MinimumReplicasAvailable")}
	rs := facts("ReplicaSet")
	rs["controllerOwner"] = map[string]any{keyKind: "Deployment", keyName: "checkout", "uid": "deployment-current-uid"}
	resource := func(name, uid, kind string, f map[string]any) map[string]any {
		return map[string]any{keyResourceID: rolloutHash(kind, "team-a", name), keyName: name, "uid": uid, keyObservedAt: now.UTC().Format(time.RFC3339Nano), "facts": f}
	}
	args := rolloutArguments()
	source := map[string]any{keyWorkspaceID: args[keyWorkspaceID], keyRegistrationID: args[keyRegistrationID], keyEnvironmentID: args[keyEnvironmentID], keySessionID: fixtureApplicationID, keyNamespace: args[keyNamespace], keyResourceID: args[keyResourceID], keyResource: map[string]any{"group": "apps", "version": "v1", keyResource: "deployments", keyName: "checkout", "uid": args[keyResourceUID]}}
	return map[string]any{keySchemaVersion: "kubeorch.rollout.v1", keySource: source, keyReceivedAt: now.UTC().Format(time.RFC3339Nano), "snapshotRevision": float64(3), "availability": "available", "coverage": map[string]any{keySchemaVersion: "kubeorch.rollout-coverage.v1", "complete": true, "resources": []any{map[string]any{"group": "apps", "version": "v1", keyResource: "deployments"}, map[string]any{"group": "apps", "version": "v1", keyResource: "replicasets"}}}, "assessment": map[string]any{"state": "complete", "reasons": []any{"rollout_complete"}, "scaledToZero": false}, "deployment": resource("checkout", "deployment-current-uid", "deployments", d), "replicaSets": []any{resource("checkout-rev2", "current-rs-uid", "replicasets", rs)}, "currentReplicaSetUid": "current-rs-uid", "boundaries": []any{"read_only", "controller_report_only", "no_application_or_release_equivalence"}}
}
func callRolloutFixture(t *testing.T, value map[string]any) (map[string]any, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "deployment-current-uid", r.URL.Query().Get(keyResourceUID))
		require.Len(t, r.URL.Query(), 3)
		require.True(t, strings.HasSuffix(r.URL.Path, "/rollouts/deployments/"+rolloutHash("deployments", "team-a", "checkout")))
		_ = json.NewEncoder(w).Encode(value)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, fixtureToken, "")
	require.NoError(t, err)
	raw, _ := json.Marshal(rolloutArguments())
	return client.call(t.Context(), definition(toolDeploymentRollout), raw)
}
func TestRolloutUsesFixedUIDScopedGETAndExplicitUntrustedNames(t *testing.T) {
	result, err := callRolloutFixture(t, rolloutFixture(time.Now()))
	require.NoError(t, err)
	encoded, _ := json.Marshal(result)
	require.Contains(t, string(encoded), `"trust":"untrusted"`)
	require.Contains(t, string(encoded), "no_application_or_release_equivalence")
	require.NotContains(t, string(encoded), fixtureToken)
}
func TestRolloutRejectsIncompleteOrForeignCompletionEvidence(t *testing.T) {
	for name, mutate := range map[string]func(map[string]any){
		"raw message": func(v map[string]any) {
			v["deployment"].(map[string]any)["facts"].(map[string]any)["message"] = "PRIVATE_ROLLOUT_PASSWORD"
		},
		"old source UID":      func(v map[string]any) { v[keySource].(map[string]any)[keyResource].(map[string]any)["uid"] = "old-uid" },
		"foreign environment": func(v map[string]any) { v[keySource].(map[string]any)[keyEnvironmentID] = fixtureWorkspaceID },
		"stale snapshot": func(v map[string]any) {
			v[keyReceivedAt] = time.Now().Add(-121 * time.Second).UTC().Format(time.RFC3339Nano)
		},
		"missing coverage": func(v map[string]any) { delete(v, "coverage") },
		"generation lag": func(v map[string]any) {
			v["deployment"].(map[string]any)["facts"].(map[string]any)[keyObservedGeneration] = float64(1)
		},
		"foreign owner": func(v map[string]any) {
			v["replicaSets"].([]any)[0].(map[string]any)["facts"].(map[string]any)["controllerOwner"].(map[string]any)["uid"] = "foreign-uid"
		},
		"wrong revision": func(v map[string]any) {
			v["replicaSets"].([]any)[0].(map[string]any)["facts"].(map[string]any)["revision"] = float64(1)
		},
		"missing available condition": func(v map[string]any) {
			v["deployment"].(map[string]any)["facts"].(map[string]any)["conditions"] = []any{}
		},
		"replica count alone": func(v map[string]any) {
			v["deployment"].(map[string]any)["facts"].(map[string]any)["readyReplicas"] = float64(0)
		},
		"duplicate RS": func(v map[string]any) {
			v["replicaSets"] = append(v["replicaSets"].([]any), v["replicaSets"].([]any)[0])
		},
		"overbound rows": func(v map[string]any) {
			rows := []any{}
			for i := 0; i < 33; i++ {
				rows = append(rows, v["replicaSets"].([]any)[0])
			}
			v["replicaSets"] = rows
		},
	} {
		t.Run(name, func(t *testing.T) {
			value := rolloutFixture(time.Now())
			mutate(value)
			_, err := callRolloutFixture(t, value)
			require.Error(t, err)
		})
	}
}
func TestRolloutMissingLegacyProjectionStaysUnknown(t *testing.T) {
	value := rolloutFixture(time.Now())
	delete(value, "coverage")
	delete(value, "currentReplicaSetUid")
	delete(value["deployment"].(map[string]any), "facts")
	value["replicaSets"] = []any{}
	value["availability"] = "unavailable"
	value["assessment"] = map[string]any{"state": "unknown", "reasons": []any{"coverage_unavailable"}, "scaledToZero": false}
	_, err := callRolloutFixture(t, value)
	require.NoError(t, err)
}
func TestRolloutRejectsExtraArgumentsBeforeHTTP(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	client, err := NewClient(server.URL, fixtureToken, "")
	require.NoError(t, err)
	for _, key := range []string{keyLimit, keyCursor, keyStart, "url", "follow"} {
		args := rolloutArguments()
		args[key] = "unsupported"
		raw, _ := json.Marshal(args)
		_, err = client.call(t.Context(), definition(toolDeploymentRollout), raw)
		require.Error(t, err)
	}
	args := rolloutArguments()
	delete(args, keyResourceUID)
	raw, _ := json.Marshal(args)
	_, err = client.call(t.Context(), definition(toolDeploymentRollout), raw)
	require.Error(t, err)
	require.Equal(t, int64(0), calls.Load())
}

func TestRolloutRejectsContradictoryAssessmentAndMissingOldRevision(t *testing.T) {
	for _, mutate := range []func(map[string]any){
		func(v map[string]any) {
			v["assessment"].(map[string]any)["reasons"] = []any{"progress_deadline_exceeded"}
		},
		func(v map[string]any) {
			v["assessment"].(map[string]any)["state"] = "unknown"
			v["availability"] = "unavailable"
		},
		func(v map[string]any) {
			row := v["replicaSets"].([]any)[0].(map[string]any)
			row[keyName] = "checkout..bad"
		},
		func(v map[string]any) {
			var old map[string]any
			raw, _ := json.Marshal(v["replicaSets"].([]any)[0])
			require.NoError(t, json.Unmarshal(raw, &old))
			old["uid"] = "old-rs-uid"
			old[keyName] = "checkout-rev1"
			old[keyResourceID] = rolloutHash("replicasets", "team-a", "checkout-rev1")
			facts := old["facts"].(map[string]any)
			delete(facts, "revision")
			for _, key := range []string{"desiredReplicas", "replicas", "readyReplicas", "availableReplicas"} {
				facts[key] = float64(0)
			}
			v["replicaSets"] = append(v["replicaSets"].([]any), old)
		},
	} {
		value := rolloutFixture(time.Now())
		mutate(value)
		_, err := callRolloutFixture(t, value)
		require.Error(t, err)
	}
}
