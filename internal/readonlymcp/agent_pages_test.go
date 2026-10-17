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

const fixtureAgentResourceID = "9909d1e62aeb64d8d99d02422affb475759ed41e17bb616849be98a1ad64fa81"

func agentArguments() map[string]any {
	return map[string]any{keyWorkspaceID: fixtureWorkspaceID, keyRegistrationID: fixtureLiteral423456789abcdef123456789, keyEnvironmentID: fixtureLiteral323456789abcdef123456789, keyNamespace: "team-a", keyResourceID: fixtureAgentResourceID}
}

func agentFixture(logs bool, now time.Time) map[string]any {
	source := map[string]any{keyRegistrationID: fixtureLiteral423456789abcdef123456789, keySessionID: fixtureApplicationID, keyWorkspaceID: fixtureWorkspaceID, keyEnvironmentID: fixtureLiteral323456789abcdef123456789, keyNamespace: "team-a", keyResourceID: fixtureAgentResourceID, keyResource: map[string]any{"version": "v1", keyResource: "pods", keyName: "workload", "uid": "fixture-pod-uid"}}
	row := map[string]any{keySchemaVersion: agentEventSchema, "eventId": "01234567-89ab-cdef-0123-456789abcdef", keySequence: float64(1), keyOccurredAt: now.Add(-time.Minute).UTC().Format(time.RFC3339Nano), keySource: source, keyKind: "STATUS", "state": map[string]any{keyPhase: "Running", "ready": true, "reasonCode": "Ready", "desiredReplicas": float64(1), "availableReplicas": float64(1), keyObservedGeneration: float64(1)}}
	page := map[string]any{keySchemaVersion: agentEventsSchema, keySource: source, keyReceivedAt: now.UTC().Format(time.RFC3339Nano), keyStale: false, keyItems: []any{row}, keyPageInfo: map[string]any{keyHasMore: false, keyNextCursor: nil}}
	if logs {
		page[keySchemaVersion] = agentLogsSchema
		page["dataPolicy"] = workloadLogPolicy
		page[keyItems] = []any{map[string]any{keySequence: float64(1), "timestamp": now.Add(-time.Minute).UTC().Format(time.RFC3339Nano), "level": "info", "eventCode": "READY", "count": float64(1), "durationMs": float64(15), keyUntrusted: true}}
	}
	return page
}

func callAgentFixture(t *testing.T, logs bool, data map[string]any) (map[string]any, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _ = json.NewEncoder(w).Encode(data) }))
	defer server.Close()
	client, err := NewClient(server.URL, fixtureToken, "")
	require.NoError(t, err)
	raw, err := json.Marshal(agentArguments())
	require.NoError(t, err)
	tool := toolAgentEvents
	if logs {
		tool = toolAgentLogs
	}
	return client.call(t.Context(), definition(tool), raw)
}

func TestAgentPagesUseOnlyFixedResourceScopedGETAndPositiveFacts(t *testing.T) {
	now := time.Now()
	for _, logs := range []bool{false, true} {
		data := agentFixture(logs, now)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodGet, r.Method)
			require.Equal(t, "Bearer "+fixtureToken, r.Header.Get(keyAuthorization))
			path := "/v1/api/workspaces/" + fixtureWorkspaceID + "/agent-registrations/" + fixtureLiteral423456789abcdef123456789 + "/events"
			if logs {
				path = strings.TrimSuffix(path, "/events") + "/logs"
			}
			require.Equal(t, path, r.URL.Path)
			require.Equal(t, fixtureAgentResourceID, r.URL.Query().Get(keyResourceID))
			require.Equal(t, "20", r.URL.Query().Get(keyLimit))
			require.Len(t, r.URL.Query(), 4)
			_ = json.NewEncoder(w).Encode(data)
		}))
		client, err := NewClient(server.URL, fixtureToken, "")
		require.NoError(t, err)
		raw, _ := json.Marshal(agentArguments())
		tool := toolAgentEvents
		if logs {
			tool = toolAgentLogs
		}
		result, err := client.call(t.Context(), definition(tool), raw)
		server.Close()
		require.NoError(t, err)
		encoded, _ := json.Marshal(result)
		require.Contains(t, string(encoded), `"trust":"untrusted"`)
		require.Contains(t, string(encoded), fixtureAgentResourceID)
		require.NotContains(t, string(encoded), fixtureToken)
		if logs {
			require.Contains(t, string(encoded), "Workload ready")
			require.Contains(t, string(encoded), workloadLogPolicy)
		}
	}
}

func TestAgentArgumentsRejectUnboundedOrAmbiguousSelectionBeforeHTTP(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer server.Close()
	client, err := NewClient(server.URL, fixtureToken, "")
	require.NoError(t, err)
	for _, mutate := range []func(map[string]any){
		func(args map[string]any) { delete(args, keyResourceID) },
		func(args map[string]any) { args[keyResourceID] = strings.Repeat("0", 64) },
		func(args map[string]any) { args[keyLimit] = 51 },
		func(args map[string]any) { args[keyCursor] = strings.Repeat("x", maxAgentCursorBytes+1) },
		func(args map[string]any) { args[keyCursor] = "private cursor" },
		func(args map[string]any) { args[keyNamespace] = "*" },
		func(args map[string]any) { args[keyNamespace] = nil },
		func(args map[string]any) { args[keyKind] = "STATUS" },
		func(args map[string]any) { args[keyStream] = "stdout" },
		func(args map[string]any) { args["url"] = "https://provider.invalid" },
		func(args map[string]any) { args[keyStart] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339) },
		func(args map[string]any) {
			args[keyStart] = time.Now().Add(-6 * time.Minute).UTC().Format(time.RFC3339)
			args[keyEnd] = time.Now().UTC().Format(time.RFC3339)
		},
		func(args map[string]any) {
			args[keyStart] = time.Now().Add(-20 * time.Minute).UTC().Format(time.RFC3339)
			args[keyEnd] = time.Now().Add(-19 * time.Minute).UTC().Format(time.RFC3339)
		},
	} {
		args := agentArguments()
		mutate(args)
		raw, _ := json.Marshal(args)
		_, err = client.call(t.Context(), definition(toolAgentEvents), raw)
		require.Error(t, err)
	}
	raw, _ := json.Marshal(agentArguments())
	duplicate := strings.TrimSuffix(string(raw), "}") + `,"workspaceId":"` + fixtureWorkspaceID + `"}`
	_, err = client.call(t.Context(), definition(toolAgentEvents), json.RawMessage(duplicate))
	require.Error(t, err)
	require.Zero(t, calls.Load())
}

func TestAgentPagesRejectUnsafePayloadsAndSourceMismatches(t *testing.T) {
	for _, test := range []struct {
		name   string
		logs   bool
		mutate func(map[string]any)
	}{
		{"raw message", false, func(data map[string]any) { data[keyItems].([]any)[0].(map[string]any)["message"] = "token=private" }},
		{"raw fields", false, func(data map[string]any) {
			data[keyItems].([]any)[0].(map[string]any)["fields"] = map[string]any{"token": "private"}
		}},
		{"foreign namespace", false, func(data map[string]any) { data[keySource].(map[string]any)[keyNamespace] = "foreign" }},
		{"foreign resource", false, func(data map[string]any) { data[keySource].(map[string]any)[keyResourceID] = strings.Repeat("f", 64) }},
		{"requested hash with foreign resource name", false, func(data map[string]any) {
			data[keySource].(map[string]any)[keyResource].(map[string]any)[keyName] = "foreign-pod"
		}},
		{"duplicate event identity", false, func(data map[string]any) {
			raw, _ := json.Marshal(data[keyItems].([]any)[0])
			var other map[string]any
			_ = json.Unmarshal(raw, &other)
			other[keySequence] = float64(2)
			data[keyItems] = append(data[keyItems].([]any), other)
		}},
		{"foreign UID in item", false, func(data map[string]any) {
			raw, _ := json.Marshal(data[keySource])
			var other map[string]any
			_ = json.Unmarshal(raw, &other)
			other[keyResource].(map[string]any)["uid"] = "other-uid"
			data[keyItems].([]any)[0].(map[string]any)[keySource] = other
		}},
		{"current session mismatch", false, func(data map[string]any) {
			raw, _ := json.Marshal(data[keySource])
			var other map[string]any
			_ = json.Unmarshal(raw, &other)
			other[keySessionID] = fixtureLiteral423456789abcdef123456789
			data[keyItems].([]any)[0].(map[string]any)[keySource] = other
		}},
		{"unknown phase", false, func(data map[string]any) {
			data[keyItems].([]any)[0].(map[string]any)["state"].(map[string]any)[keyPhase] = "token=private"
		}},
		{"fractional count", false, func(data map[string]any) {
			data[keyItems].([]any)[0].(map[string]any)["state"].(map[string]any)["desiredReplicas"] = 1.5
		}},
		{"stale source", false, func(data map[string]any) { data[keyStale] = true }},
		{"old source stamp", false, func(data map[string]any) {
			data[keyReceivedAt] = time.Now().Add(-3 * time.Minute).UTC().Format(time.RFC3339)
		}},
		{"raw log line", true, func(data map[string]any) { data[keyItems].([]any)[0].(map[string]any)["text"] = "token=private" }},
		{"unsupported Job log source", true, func(data map[string]any) {
			resource := data[keySource].(map[string]any)[keyResource].(map[string]any)
			resource["group"], resource[keyResource] = "batch", "jobs"
		}},
		{"unknown log event", true, func(data map[string]any) { data[keyItems].([]any)[0].(map[string]any)["eventCode"] = "token=private" }},
		{"log untrusted false", true, func(data map[string]any) { data[keyItems].([]any)[0].(map[string]any)[keyUntrusted] = false }},
		{"log invalid duration", true, func(data map[string]any) { data[keyItems].([]any)[0].(map[string]any)["durationMs"] = 300001 }},
		{"log wrong data policy", true, func(data map[string]any) { data["dataPolicy"] = "raw" }},
		{"cursor mismatch", true, func(data map[string]any) { data[keyPageInfo].(map[string]any)[keyHasMore] = true }},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := agentFixture(test.logs, time.Now())
			test.mutate(data)
			_, err := callAgentFixture(t, test.logs, data)
			require.Error(t, err)
			require.NotContains(t, err.Error(), "token=private")
		})
	}
}

func TestAgentResponsesRejectDuplicateJSONAndExcessWireBytes(t *testing.T) {
	for _, body := range []string{`{"source":{},"source":{}}`, `{"source":{"uid":"first","uid":"second"}}`, strings.Repeat(" ", maxAgentResponseBytes+1)} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) }))
		client, err := NewClient(server.URL, fixtureToken, "")
		require.NoError(t, err)
		raw, _ := json.Marshal(agentArguments())
		_, err = client.call(t.Context(), definition(toolAgentEvents), raw)
		server.Close()
		require.Error(t, err)
	}
}
