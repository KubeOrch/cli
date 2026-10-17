package readonlymcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxAgentPageSize      = 50
	defaultAgentPageSize  = 20
	maxAgentCursorBytes   = 4096
	maxAgentResponseBytes = 64 << 10
	maxAgentSequence      = 9e15
	agentEventsSchema     = "kubeorch.agent.events-page.v1"
	agentLogsSchema       = "kubeorch.agent.logs-page.v1"
	agentEventSchema      = "kubeorch.agent.event.v1"
	workloadLogPolicy     = "kubeorch.workload-log.v1"
)

var namespacePattern = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?$`)
var resourceNamePattern = regexp.MustCompile(`^[a-z0-9](?:[-a-z0-9.]{0,251}[a-z0-9])?$`)
var agentEventIDPattern = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func isAgentPage(def toolDefinition) bool {
	return def.projection == keyAgentEvents || def.projection == keyAgentLogs
}

func validateAgentWindow(args Arguments) error {
	if !namespacePattern.MatchString(args.Namespace) || args.ResourceID == strings.Repeat("0", 64) {
		return errResponse
	}
	if args.Start == "" && args.End == "" {
		return nil
	}
	start, first := time.Parse(time.RFC3339, args.Start)
	end, second := time.Parse(time.RFC3339, args.End)
	now := time.Now()
	if first != nil || second != nil || !end.After(start) || end.Sub(start) > 5*time.Minute || start.Before(now.Add(-15*time.Minute)) || end.After(now.Add(5*time.Second)) {
		return errResponse
	}
	return nil
}

func projectAgentPage(def toolDefinition, data map[string]any, args Arguments, now time.Time) (map[string]any, error) {
	keys := []string{keySchemaVersion, keySource, keyReceivedAt, keyStale, keyItems, keyPageInfo}
	schema := agentEventsSchema
	if def.projection == keyAgentLogs {
		keys = append(keys, "dataPolicy")
		schema = agentLogsSchema
	}
	if !closedObject(data, keys, nil) || data[keySchemaVersion] != schema || data[keyStale] != false {
		return nil, errResponse
	}
	if def.projection == keyAgentLogs && data["dataPolicy"] != workloadLogPolicy {
		return nil, errResponse
	}
	receivedAt, ok := boundedTime(data[keyReceivedAt], now)
	if !ok || receivedAt.Before(now.Add(-2*time.Minute)) || receivedAt.After(now.Add(5*time.Second)) {
		return nil, errResponse
	}
	source, ok := data[keySource].(map[string]any)
	if !ok || !validAgentSource(source, args) {
		return nil, errResponse
	}
	if def.projection == keyAgentLogs && source[keyResource].(map[string]any)[keyResource] != "pods" {
		return nil, errResponse
	}
	page, ok := data[keyPageInfo].(map[string]any)
	if !ok || !closedObject(page, []string{keyHasMore, keyNextCursor}, nil) {
		return nil, errResponse
	}
	more, ok := page[keyHasMore].(bool)
	if !ok {
		return nil, errResponse
	}
	cursor := page[keyNextCursor]
	if cursor != nil {
		value, valid := cursor.(string)
		if !valid || value == "" || len(value) > maxAgentCursorBytes || strings.ContainsAny(value, " \t\r\n") || value == args.Cursor {
			return nil, errResponse
		}
	}
	if more != (cursor != nil) {
		return nil, errResponse
	}
	items, ok := data[keyItems].([]any)
	if !ok || len(items) > args.Limit || len(items) > maxAgentPageSize || more && len(items) == 0 {
		return nil, errResponse
	}
	projected := make([]any, 0, len(items))
	seen := map[float64]bool{}
	eventIDs := map[string]bool{}
	for _, value := range items {
		row, valid := value.(map[string]any)
		if !valid {
			return nil, errResponse
		}
		sequence, valid := boundedInteger(row[keySequence], 1, maxAgentSequence)
		if !valid || seen[sequence] {
			return nil, errResponse
		}
		seen[sequence] = true
		var out map[string]any
		if def.projection == keyAgentEvents {
			out, valid = projectAgentEvent(row, source, args, now)
			if id, ok := row["eventId"].(string); ok {
				if eventIDs[id] {
					return nil, errResponse
				}
				eventIDs[id] = true
			}
		} else {
			out, valid = projectAgentLog(row, args, now)
		}
		if !valid {
			return nil, errResponse
		}
		projected = append(projected, out)
	}
	out := map[string]any{keySchemaVersion: schema, keySource: projectAgentSource(source), keyReceivedAt: data[keyReceivedAt], keyStale: false, keyItems: projected, keyPageInfo: pick(page, keyHasMore, keyNextCursor)}
	if def.projection == keyAgentLogs {
		out["dataPolicy"] = workloadLogPolicy
	}
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > maxAgentResponseBytes {
		return nil, errResponse
	}
	return out, nil
}

func validAgentSource(source map[string]any, args Arguments) bool {
	if !closedObject(source, []string{keyRegistrationID, keySessionID, keyWorkspaceID, keyEnvironmentID, keyNamespace, keyResourceID, keyResource}, nil) {
		return false
	}
	if source[keyWorkspaceID] != args.WorkspaceID || source[keyRegistrationID] != args.RegistrationID || source[keyEnvironmentID] != args.EnvironmentID || source[keyNamespace] != args.Namespace || source[keyResourceID] != args.ResourceID || !canonicalID(source[keySessionID]) {
		return false
	}
	resource, ok := source[keyResource].(map[string]any)
	if !ok || !closedObject(resource, []string{"version", keyResource, keyName, "uid"}, []string{"group"}) || resource["version"] != "v1" {
		return false
	}
	group, _ := resource["group"].(string)
	if value, present := resource["group"]; present {
		if _, valid := value.(string); !valid {
			return false
		}
	}
	if resource[keyResource] != "pods" && resource[keyResource] != "jobs" || resource[keyResource] == "pods" && group != "" || resource[keyResource] == "jobs" && group != "batch" {
		return false
	}
	name, ok := resource[keyName].(string)
	uid, uidOK := resource["uid"].(string)
	if !ok || !uidOK || !resourceNamePattern.MatchString(name) || !boundedIdentity(uid, 128) {
		return false
	}
	for _, label := range strings.Split(name, ".") {
		if !namespacePattern.MatchString(label) {
			return false
		}
	}
	groupVersion := resource["version"].(string)
	if group != "" {
		groupVersion = group + "/" + groupVersion
	}
	hash := sha256.Sum256([]byte(groupVersion + "\x00" + resource[keyResource].(string) + "\x00" + args.Namespace + "\x00" + name))
	return hex.EncodeToString(hash[:]) == args.ResourceID
}

func projectAgentSource(source map[string]any) map[string]any {
	out := pick(source, keyRegistrationID, keySessionID, keyWorkspaceID, keyEnvironmentID, keyResourceID)
	out[keyNamespace] = text(source[keyNamespace])
	resource := source[keyResource].(map[string]any)
	out[keyResource] = pick(resource, "group", "version", keyResource, "uid")
	out[keyResource].(map[string]any)[keyName] = text(resource[keyName])
	return out
}

func projectAgentEvent(row, source map[string]any, args Arguments, now time.Time) (map[string]any, bool) {
	if !closedObject(row, []string{keySchemaVersion, "eventId", keySequence, keyOccurredAt, keySource, keyKind, "state"}, nil) || row[keySchemaVersion] != agentEventSchema || !canonicalAgentEventID(row["eventId"]) || !oneOf(row[keyKind], "ADDED", "MODIFIED", "DELETED", "STATUS") || !agentRowTime(row[keyOccurredAt], args, now) {
		return nil, false
	}
	rowSource, ok := row[keySource].(map[string]any)
	if !ok || !validAgentSource(rowSource, args) || !equalJSONObjects(rowSource, source) {
		return nil, false
	}
	state, ok := row["state"].(map[string]any)
	if !ok || !closedObject(state, []string{keyPhase}, []string{"ready", "reasonCode", "desiredReplicas", "availableReplicas", keyObservedGeneration}) {
		return nil, false
	}
	if phase, present := state[keyPhase]; present && !oneOf(phase, "Pending", "Running", "Succeeded", "Failed", "Unknown", "Active", "Terminating") {
		return nil, false
	}
	if reason, present := state["reasonCode"]; present && !oneOf(reason, "Ready", "NotReady", "Completed", "Failed", "Active", "Unknown") {
		return nil, false
	}
	if ready, present := state["ready"]; present {
		if _, ok := ready.(bool); !ok {
			return nil, false
		}
	}
	for _, key := range []string{"desiredReplicas", "availableReplicas", keyObservedGeneration} {
		if value, present := state[key]; present {
			max := float64(1e6)
			if key == keyObservedGeneration {
				max = maxAgentSequence
			}
			if _, valid := boundedInteger(value, 0, max); !valid {
				return nil, false
			}
		}
	}
	out := pick(row, keySchemaVersion, "eventId", keySequence, keyOccurredAt, keyKind)
	out[keySource], out["state"] = projectAgentSource(rowSource), pick(state, keyPhase, "ready", "reasonCode", "desiredReplicas", "availableReplicas", keyObservedGeneration)
	return out, true
}

func projectAgentLog(row map[string]any, args Arguments, now time.Time) (map[string]any, bool) {
	if !closedObject(row, []string{keySequence, "timestamp", "level", "eventCode", "count", "durationMs", keyUntrusted}, nil) || row[keyUntrusted] != true || !oneOf(row["level"], "debug", "info", "warn", "error") || !oneOf(row["eventCode"], "STARTED", "READY", "RETRY", "SUCCEEDED", "FAILED", "STOPPED") || !agentRowTime(row["timestamp"], args, now) {
		return nil, false
	}
	if _, valid := boundedInteger(row["count"], 0, 1e6); !valid {
		return nil, false
	}
	if _, valid := boundedInteger(row["durationMs"], 0, 300000); !valid {
		return nil, false
	}
	out := pick(row, keySequence, "timestamp", "level", "eventCode", "count", "durationMs", keyUntrusted)
	labels := map[string]string{"STARTED": "Workload started", "READY": "Workload ready", "RETRY": "Workload retry", "SUCCEEDED": "Workload succeeded", "FAILED": "Workload failed", "STOPPED": "Workload stopped"}
	out["text"] = text(labels[row["eventCode"].(string)])
	return out, true
}

func agentRowTime(value any, args Arguments, now time.Time) bool {
	at, ok := boundedTime(value, now)
	if !ok || at.Before(now.Add(-15*time.Minute)) {
		return false
	}
	if args.Start != "" {
		start, _ := time.Parse(time.RFC3339, args.Start)
		end, _ := time.Parse(time.RFC3339, args.End)
		return !at.Before(start) && !at.After(end)
	}
	return true
}

func boundedTime(value any, now time.Time) (time.Time, bool) {
	raw, ok := value.(string)
	if !ok || len(raw) > 64 {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	return at, err == nil && !at.IsZero() && !at.After(now.Add(5*time.Second))
}

func closedObject(value map[string]any, required, optional []string) bool {
	allowed := map[string]bool{}
	for _, key := range append(append([]string{}, required...), optional...) {
		allowed[key] = true
	}
	for _, key := range required {
		if _, present := value[key]; !present {
			return false
		}
	}
	for key, item := range value {
		if !allowed[key] || item == nil && key != keyNextCursor {
			return false
		}
	}
	return true
}

func canonicalID(value any) bool {
	raw, ok := value.(string)
	return ok && idPattern.MatchString(raw) && raw != strings.Repeat("0", 24)
}

func boundedInteger(value any, min, max float64) (float64, bool) {
	number, ok := value.(float64)
	return number, ok && !math.IsNaN(number) && !math.IsInf(number, 0) && number == math.Trunc(number) && number >= min && number <= max
}

func oneOf(value any, allowed ...string) bool {
	raw, ok := value.(string)
	return ok && stringsContains(allowed, raw)
}

func canonicalAgentEventID(value any) bool {
	raw, ok := value.(string)
	return ok && agentEventIDPattern.MatchString(raw) && raw != "00000000-0000-0000-0000-000000000000"
}

func boundedIdentity(raw string, max int) bool {
	return raw != "" && len(raw) <= max && utf8.ValidString(raw) && !strings.ContainsAny(raw, "\x00*/\\ \t\r\n")
}

func equalJSONObjects(first, second map[string]any) bool {
	a, errA := json.Marshal(first)
	b, errB := json.Marshal(second)
	return errA == nil && errB == nil && string(a) == string(b)
}
