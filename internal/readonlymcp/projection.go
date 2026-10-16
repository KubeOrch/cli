package readonlymcp

import (
	"encoding/json"
	"strings"
	"unicode/utf8"
)

func text(value any) map[string]any {
	s, _ := value.(string)
	return map[string]any{keyValue: s, keyTrust: keyUntrusted}
}
func pick(source map[string]any, keys ...string) map[string]any {
	result := map[string]any{}
	for _, key := range keys {
		if value, present := source[key]; present {
			switch value.(type) {
			case string, float64, bool, nil:
				result[key] = value
			}
		}
	}
	return result
}
func named(source map[string]any, keys ...string) map[string]any {
	out := pick(source, keys...)
	for _, key := range []string{keyName, keyNamespace} {
		if value, present := source[key]; present {
			out[key] = text(value)
		}
	}
	return out
}
func pageInfo(data map[string]any) map[string]any {
	value, _ := data[keyPageInfo].(map[string]any)
	return pick(value, keyHasMore, keyNextCursor)
}
func rows(value any, limit int, projector func(map[string]any) map[string]any) ([]any, error) {
	items, ok := value.([]any)
	if !ok || len(items) > limit {
		return nil, errResponse
	}
	result := make([]any, 0, len(items))
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok {
			return nil, errResponse
		}
		result = append(result, projector(row))
	}
	return result, nil
}
func metadata(kind string, row map[string]any) map[string]any {
	switch kind {
	case keyWorkspace:
		return named(row, keyID, keyRole, keyCreatedAt, keyUpdatedAt)
	case "environment":
		return named(row, keyID, keyWorkspaceID, keyCreatedAt, keyUpdatedAt)
	case keyApplication:
		return named(row, keyID, keyWorkspaceID, keyEnvironmentID, keyStatus, "archivedAt", keyCreatedAt, keyUpdatedAt)
	case keyCluster:
		return named(row, keyID, keyWorkspaceID, keyEnvironmentID, "transport", keyStatus, keyStale, "objectCount", keyReceivedAt)
	case keyResource:
		return named(row, keyID, "groupVersion", keyResource, "uid", "resourceVersion", keyObservedAt)
	}
	return map[string]any{}
}
func project(kind string, data map[string]any) (map[string]any, error) {
	switch kind {
	case keyWorkspaces, keyEnvironments, keyApplications, keyClusters:
		singular := map[string]string{keyWorkspaces: keyWorkspace,
			keyEnvironments: "environment",
			keyApplications: keyApplication,
			keyClusters:     keyCluster}[kind]
		items, err := rows(data[keyItems], maxPageSize, func(row map[string]any) map[string]any { return metadata(singular, row) })
		if err != nil {
			return nil, err
		}
		return map[string]any{keyItems: items, keyPageInfo: pageInfo(data)}, nil
	case keyWorkspace, keyApplication, keyResource:
		return metadata(kind, data), nil
	case keyInventory:
		cluster, ok := data[keyCluster].(map[string]any)
		if !ok {
			return nil, errResponse
		}
		items,
			err := rows(data[keyItems],
			maxMetadataItems,
			func(row map[string]any) map[string]any {
				return metadata(keyResource,
					row)
			})
		if err != nil {
			return nil, err
		}
		return map[string]any{keyCluster: metadata(keyCluster, cluster), keyItems: items}, nil
	case keyAgentEvents:
		return agentEventPageProjection(data)
	case keyAgentLogs:
		return agentLogPageProjection(data)
	case keyContext:
		return contextProjection(data)
	case keyInsights:
		return insightProjection(data)
	case keyCosts:
		return costProjection(data)
	}
	return nil, errResponse
}

func agentEventPageProjection(data map[string]any) (map[string]any, error) {
	items, err := rows(data[keyItems], maxPageSize, func(row map[string]any) map[string]any {
		if !hasFields(row, keyID, keyWorkspaceID, keyEnvironmentID, keyNamespace, keyRegistrationID, keySessionID, keySource, keySequence, keyKind, keyOccurredAt) {
			return map[string]any{"__invalid": true}
		}
		out := pick(row, keyID, keyWorkspaceID, keyEnvironmentID, keyRegistrationID, keySessionID, keySequence, keyOccurredAt)
		for _, field := range []struct {
			key string
			max int
		}{
			{keyNamespace, 253}, {keySource, 128}, {keyKind, 128}, {keyReason, 256}, {"message", 4096},
		} {
			key := field.key
			if value, present := row[key]; present {
				bounded, valid := boundedUntrusted(value, field.max)
				if !valid {
					return map[string]any{"__invalid": true}
				}
				out[key] = bounded
			}
		}
		if fields, ok := row["fields"].(map[string]any); ok {
			if len(fields) > 16 {
				return map[string]any{"__invalid": true}
			}
			safe := map[string]any{}
			for key, value := range fields {
				if key == "" || len(key) > 64 {
					return map[string]any{"__invalid": true}
				}
				bounded, valid := boundedUntrusted(value, 256)
				if !valid {
					return map[string]any{"__invalid": true}
				}
				safe[key] = bounded
			}
			out["fields"] = safe
		}
		return out
	})
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok {
			return nil, errResponse
		}
		if _, invalid := row["__invalid"]; invalid {
			return nil, errResponse
		}
	}
	return map[string]any{keySchemaVersion: "kubeorch.agent.events.v1", keyItems: items, keyPageInfo: pageInfo(data)}, nil
}

func agentLogPageProjection(data map[string]any) (map[string]any, error) {
	items, err := rows(data[keyItems], maxPageSize, func(row map[string]any) map[string]any {
		if !hasFields(row, keyID, keyWorkspaceID, keyEnvironmentID, keyNamespace, keyRegistrationID, keySessionID, keySource, keySequence, keyStream, "line", keyOccurredAt) {
			return map[string]any{"__invalid": true}
		}
		out := pick(row, keyID, keyWorkspaceID, keyEnvironmentID, keyRegistrationID, keySessionID, keySequence, keyOccurredAt)
		for _, field := range []struct {
			key string
			max int
		}{
			{keyNamespace, 253}, {keySource, 128}, {keyStream, 32}, {"line", 16 * 1024},
		} {
			key := field.key
			if value, present := row[key]; present {
				bounded, valid := boundedUntrusted(value, field.max)
				if !valid || key == keyStream && bounded[keyValue] != "stdout" && bounded[keyValue] != "stderr" {
					return map[string]any{"__invalid": true}
				}
				out[key] = bounded
			}
		}
		return out
	})
	if err != nil {
		return nil, err
	}
	for _, item := range items {
		row, ok := item.(map[string]any)
		if !ok {
			return nil, errResponse
		}
		if _, invalid := row["__invalid"]; invalid {
			return nil, errResponse
		}
	}
	return map[string]any{keySchemaVersion: "kubeorch.agent.logs.v1", keyItems: items, keyPageInfo: pageInfo(data)}, nil
}

func boundedUntrusted(value any, max int) (map[string]any, bool) {
	s, ok := value.(string)
	if !ok || len(s) > max || !utf8.ValidString(s) || strings.ContainsRune(s, '\x00') {
		return nil, false
	}
	return text(s), true
}

func hasFields(row map[string]any, keys ...string) bool {
	for _, key := range keys {
		if _, ok := row[key]; !ok {
			return false
		}
	}
	return true
}

func stringList(value any, limit int) ([]string, error) {
	items, ok := value.([]any)
	if !ok || len(items) > limit {
		return nil, errResponse
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item.(string)
		if !ok || len(text) > 1024 {
			return nil, errResponse
		}
		result = append(result, text)
	}
	return result, nil
}
func untrusted(value any) map[string]any {
	source, _ := value.(map[string]any)
	return text(source[keyValue])
}
func contextProjection(data map[string]any) (map[string]any, error) {
	if err := validateContext(data); err != nil {
		return nil, err
	}
	out := pick(data,
		keySchemaVersion,
		keyWorkspaceID,
		keyEnvironmentID,
		keyApplicationID,
		keyRevision,
		keyGeneratedAt,
		keyAvailability)
	out[keyApplicationName] = untrusted(data[keyApplicationName])
	for _, key := range []string{keyReasons, keyBoundaries} {
		list, _ := stringList(data[key], maxPageSize)
		out[key] = list
	}
	fields := []struct {
		projector func(map[string]any) map[string]any
		key       string
		limit     int
	}{
		{key: keyComponents, limit: maxComponents, projector: componentProjection},
		{key: keySources, limit: maxSources, projector: sourceProjection},
		{key: keyObservations, limit: maxObservations, projector: observationProjection},
		{key: keyEvidence, limit: maxEvidence, projector: evidenceProjection},
	}
	for _, field := range fields {
		items, rowErr := rows(data[field.key], field.limit, field.projector)
		if rowErr != nil {
			return nil, rowErr
		}
		out[field.key] = items
	}
	return boundedContextProjection(out)
}
func componentProjection(row map[string]any) map[string]any {
	component := pick(row, keyRef, keyKind, "desiredReplicas", keyStatus, keyReason)
	component[keyNodeID] = untrusted(row[keyNodeID])
	for _, key := range []string{keyName, keyNamespace} {
		if value, present := row[key]; present {
			component[key] = untrusted(value)
		}
	}
	return component
}
func sourceProjection(row map[string]any) map[string]any {
	source := pick(row, keyRef, keyClusterID, keyStatus, keyStale, keyReceivedAt)
	source[keyNamespace] = untrusted(row[keyNamespace])
	return source
}
func observationProjection(row map[string]any) map[string]any {
	observation := pick(row, keyRef, keySourceRef, keyComponentRef, keyResource, keyObservedAt, keyStale)
	observation[keyName] = untrusted(row[keyName])
	observation[keyNamespace] = untrusted(row[keyNamespace])
	facts := row[keyFacts].(map[string]any)
	safe := map[string]any{}
	for key, value := range facts {
		if key == keyPhase || stringsContains(numericFacts, key) {
			safe[key] = value
		}
	}
	observation[keyFacts] = safe
	return observation
}
func evidenceProjection(row map[string]any) map[string]any {
	return pick(row, keyRef, keyType, keyOrigin)
}

func stringsContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func insightProjection(data map[string]any) (map[string]any, error) {
	if err := validateInsights(data); err != nil {
		return nil, err
	}
	ctx := data[keyContext].(map[string]any)
	context, err := contextProjection(ctx)
	if err != nil {
		return nil, err
	}
	out := pick(data, keySchemaVersion, keyEngine, keyRulesVersion, keyMode)
	out[keyContext] = context
	for _, key := range []string{keyChecks, keyNotChecked} {
		values, listErr := stringList(data[key], maxPageSize)
		if listErr != nil {
			return nil, listErr
		}
		out[key] = values
	}
	provider, _ := data[keyProvider].(map[string]any)
	out[keyProvider] = pick(provider, keyStatus, keyReason)
	findings, err := rows(data[keyFindings], maxFindings, findingProjection)
	if err != nil {
		return nil, err
	}
	out[keyFindings] = findings
	return boundedContextProjection(out)
}
func costProjection(data map[string]any) (map[string]any, error) {
	costs, ok := data[keyCosts].(map[string]any)
	if !ok {
		return nil, errResponse
	}
	out := pick(data, keyWorkspaceID, keyApplicationID, keyEnvironmentID, keyIntegrationID, "unmappedComponentCount")
	summary, _ := costs[keySummary].(map[string]any)
	safeSummary := pick(summary, keyStatus, "totalCost", "currency", "requestCost", "usageCost", "allocationCount")
	eff, _ := summary["efficiency"].(map[string]any)
	safeSummary["efficiency"] = pick(eff, keyStatus, "totalEfficiency", "cpuEfficiency", "ramEfficiency", "requestCost", "usageCost")
	safeCosts := pick(costs, keyStatus, "currency")
	safeCosts[keySummary] = safeSummary
	source, _ := costs["source"].(map[string]any)
	if !timeString(source[keyRetrievedAt]) {
		return nil, errResponse
	}
	window, _ := source["queryWindow"].(map[string]any)
	if !timeString(window[keyStart]) || !timeString(window[keyEnd]) {
		return nil, errResponse
	}
	safeCosts["source"] = map[string]any{"queryWindow": pick(window,
		keyStart,
		keyEnd),
		keyRetrievedAt: pick(source,
			keyRetrievedAt)[keyRetrievedAt]}
	out[keyCosts] = safeCosts
	components, err := rows(data[keyComponents], maxComponents, func(row map[string]any) map[string]any {
		item := pick(row, keyStatus, "cost")
		item[keyNodeID] = text(row[keyNodeID])
		item["componentLabel"] = text(row["componentLabel"])
		return item
	})
	if err != nil {
		return nil, err
	}
	out[keyComponents] = components
	return out, nil
}
func findingProjection(row map[string]any) map[string]any {
	finding := pick(row, keyCode, keySeverity, keySummary)
	for _, key := range []string{keyEvidenceRefs, keyNextChecks} {
		values, _ := stringList(row[key], maxEvidence)
		finding[key] = values
	}
	return finding
}

func boundedContextProjection(out map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > 128<<10 {
		return nil, errResponse
	}
	return out, nil
}
