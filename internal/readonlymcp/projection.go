package readonlymcp

import (
	"encoding/json"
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
		singular := map[string]string{keyWorkspaces: keyWorkspace, keyEnvironments: "environment", keyApplications: keyApplication, keyClusters: keyCluster}[kind]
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
		items, err := rows(data[keyItems], maxMetadataItems, func(row map[string]any) map[string]any { return metadata(keyResource, row) })
		if err != nil {
			return nil, err
		}
		return map[string]any{keyCluster: metadata(keyCluster, cluster), keyItems: items}, nil
	case keyContext:
		return contextProjection(data)
	case keyInsights:
		if err := validateInsights(data); err != nil {
			return nil, err
		}
		if data[keySchemaVersion] != keyKubeorchinsightsv1 || data[keyEngine] != "deterministic-evidence" {
			return nil, errResponse
		}
		ctx, ok := data[keyContext].(map[string]any)
		if !ok {
			return nil, errResponse
		}
		context, err := contextProjection(ctx)
		if err != nil {
			return nil, err
		}
		out := pick(data, keySchemaVersion, keyEngine, keyRulesVersion, keyMode)
		out[keyContext] = context
		for _, key := range []string{keyChecks, keyNotChecked} {
			values, err := stringList(data[key], maxPageSize)
			if err != nil {
				return nil, err
			}
			out[key] = values
		}
		provider, _ := data[keyProvider].(map[string]any)
		out[keyProvider] = pick(provider, keyStatus, keyReason)
		findings, err := rows(data[keyFindings], maxFindings, func(row map[string]any) map[string]any {
			finding := pick(row, keyCode, keySeverity, keySummary)
			for _, key := range []string{keyEvidenceRefs, keyNextChecks} {
				values, err := stringList(row[key], maxObservations)
				if err == nil {
					finding[key] = values
				}
			}
			return finding
		})
		if err != nil {
			return nil, err
		}
		out[keyFindings] = findings
		return out, nil
	case keyCosts:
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
		safeCosts["source"] = map[string]any{"queryWindow": pick(window, keyStart, keyEnd), keyRetrievedAt: pick(source, keyRetrievedAt)[keyRetrievedAt]}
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
	return nil, errResponse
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
	if data[keySchemaVersion] != keyKubeorchcontextv1 {
		return nil, errResponse
	}
	out := pick(data, keySchemaVersion, keyWorkspaceID, keyEnvironmentID, keyApplicationID, keyRevision, keyGeneratedAt, keyAvailability)
	out[keyApplicationName] = untrusted(data[keyApplicationName])
	for _, key := range []string{keyReasons, keyBoundaries} {
		list, err := stringList(data[key], maxPageSize)
		if err != nil {
			return nil, err
		}
		out[key] = list
	}
	components, err := rows(data[keyComponents], maxComponents, func(row map[string]any) map[string]any {
		component := pick(row, keyRef, keyKind, "desiredReplicas", keyStatus, keyReason)
		component[keyNodeID] = untrusted(row[keyNodeID])
		for _, key := range []string{keyName, keyNamespace} {
			if value, present := row[key]; present {
				component[key] = untrusted(value)
			}
		}
		return component
	})
	if err != nil {
		return nil, err
	}
	out[keyComponents] = components
	sources, err := rows(data[keySources], maxSources, func(row map[string]any) map[string]any {
		source := pick(row, keyRef, keyClusterID, keyStatus, keyStale, keyReceivedAt)
		source[keyNamespace] = untrusted(row[keyNamespace])
		return source
	})
	if err != nil {
		return nil, err
	}
	out[keySources] = sources
	observations, err := rows(data[keyObservations], maxObservations, func(row map[string]any) map[string]any {
		observation := pick(row, keyRef, keySourceRef, keyComponentRef, keyResource, keyObservedAt, keyStale)
		observation[keyName] = untrusted(row[keyName])
		observation[keyNamespace] = untrusted(row[keyNamespace])
		facts, _ := row[keyFacts].(map[string]any)
		safe := map[string]any{}
		for key, value := range facts {
			switch key {
			case keyPhase:
				phase, _ := value.(string)
				if stringsContains([]string{"Pending", "Running", "Succeeded", "Failed", "Unknown", "Bound", "Available", "Released", keyLost, "Active", "Terminating"}, phase) {
					safe[key] = phase
				}
			case keyReplicas, keyReadyReplicas, "availableReplicas", "updatedReplicas", "succeeded", "failed", "active", keyUnavailableReplicas, keyGeneration, keyObservedGeneration:
				if number, ok := value.(float64); ok && number >= 0 && number <= 100000 {
					safe[key] = number
				}
			}
		}
		observation[keyFacts] = safe
		return observation
	})
	if err != nil {
		return nil, err
	}
	out[keyObservations] = observations
	evidence, err := rows(data[keyEvidence], maxEvidence, func(row map[string]any) map[string]any { return pick(row, keyRef, keyType, keyOrigin) })
	if err != nil {
		return nil, err
	}
	out[keyEvidence] = evidence
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > 128<<10 {
		return nil, errResponse
	}
	return out, nil
}
func stringsContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
