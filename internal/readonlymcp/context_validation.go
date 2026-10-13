package readonlymcp

import (
	"math"
	"regexp"
	"time"
)

var resourceKindPattern = regexp.MustCompile(`^(?:[a-z0-9.-]+/)?v[0-9]+(?:alpha[0-9]+|beta[0-9]+)?/[a-z][a-z0-9]*$`)

func boundedString(value any, allowEmpty bool) bool {
	text, ok := value.(string)
	return ok && len(text) <= 1024 && (allowEmpty || text != "")
}
func timeString(value any) bool {
	text, ok := value.(string)
	if !ok {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, text)
	return err == nil
}
func idString(value any) bool {
	text, ok := value.(string)
	return ok && idPattern.MatchString(text) && text != "000000000000000000000000"
}
func untrustedText(value any) bool {
	text, ok := value.(map[string]any)
	return ok && text[keyTrust] == keyUntrusted && boundedString(text[keyValue], true)
}
func count(value any) bool {
	number, ok := value.(float64)
	return ok && number >= 0 && number <= 100000 && math.Trunc(number) == number
}
func validateContext(data map[string]any) error {
	if data[keySchemaVersion] != keyKubeorchcontextv1 || !idString(data[keyWorkspaceID]) || !idString(data[keyEnvironmentID]) || !idString(data[keyApplicationID]) || !untrustedText(data[keyApplicationName]) || !boundedString(data[keyRevision], false) || !timeString(data[keyGeneratedAt]) {
		return errResponse
	}
	generatedAt, _ := time.Parse(time.RFC3339Nano, stringValue(data[keyGeneratedAt]))
	availability, _ := data[keyAvailability].(string)
	if !stringsContains([]string{keyAvailable, keyStale, keyUnavailable}, availability) {
		return errResponse
	}
	for _, key := range []string{keyReasons, keyBoundaries} {
		if _, err := stringList(data[key], maxPageSize); err != nil {
			return err
		}
	}
	refs, sources, components := map[string]bool{}, map[string]bool{}, map[string]bool{}
	sourceNamespaces := map[string]string{}
	sourceStale := map[string]bool{}
	componentNamespaces := map[string]string{}
	uniqueRef := func(row map[string]any) bool {
		ref, ok := row[keyRef].(string)
		if !ok || len(ref) > 1024 || ref == "" || refs[ref] {
			return false
		}
		refs[ref] = true
		return true
	}
	componentRows, ok := data[keyComponents].([]any)
	if !ok || len(componentRows) > maxComponents {
		return errResponse
	}
	for _, value := range componentRows {
		row, ok := value.(map[string]any)
		if !ok || !uniqueRef(row) || !untrustedText(row[keyNodeID]) || !boundedString(row[keyKind], false) || !stringsContains([]string{keyAvailable, keyUnavailable}, stringValue(row[keyStatus])) {
			return errResponse
		}
		components[stringValue(row[keyRef])] = true
		if ns, present := row[keyNamespace]; present {
			if text, valid := ns.(map[string]any); valid {
				componentNamespaces[stringValue(row[keyRef])] = stringValue(text[keyValue])
			}
		}
		for _, key := range []string{keyName, keyNamespace} {
			if value, present := row[key]; present && !untrustedText(value) {
				return errResponse
			}
		}
		if value, present := row["desiredReplicas"]; present && !count(value) {
			return errResponse
		}
		if value, present := row[keyReason]; present && !boundedString(value, true) {
			return errResponse
		}
	}
	sourceRows, ok := data[keySources].([]any)
	if !ok || len(sourceRows) > maxSources {
		return errResponse
	}
	for _, value := range sourceRows {
		row, ok := value.(map[string]any)
		if !ok || !uniqueRef(row) || !idString(row[keyClusterID]) || !untrustedText(row[keyNamespace]) || !boundedString(row[keyStatus], false) {
			return errResponse
		}
		if _, ok := row[keyStale].(bool); !ok {
			return errResponse
		}
		if value, present := row[keyReceivedAt]; present && !timeString(value) {
			return errResponse
		}
		if value, present := row[keyReceivedAt]; present {
			received, _ := time.Parse(time.RFC3339Nano, stringValue(value))
			if received.After(generatedAt) {
				return errResponse
			}
		}
		sources[stringValue(row[keyRef])] = true
		sourceNamespaces[stringValue(row[keyRef])] = stringValue(row[keyNamespace].(map[string]any)[keyValue])
		sourceStale[stringValue(row[keyRef])] = row[keyStale].(bool)
	}
	observationRows, ok := data[keyObservations].([]any)
	if !ok || len(observationRows) > maxObservations {
		return errResponse
	}
	for _, value := range observationRows {
		row, ok := value.(map[string]any)
		if !ok || !uniqueRef(row) || !sources[stringValue(row[keySourceRef])] || !untrustedText(row[keyName]) || !untrustedText(row[keyNamespace]) || !timeString(row[keyObservedAt]) || !resourceKindPattern.MatchString(stringValue(row[keyResource])) {
			return errResponse
		}
		if _, ok := row[keyStale].(bool); !ok {
			return errResponse
		}
		if value, present := row[keyComponentRef]; present && (!boundedString(value, true) || stringValue(value) != "" && !components[stringValue(value)]) {
			return errResponse
		}
		observed, _ := time.Parse(time.RFC3339Nano, stringValue(row[keyObservedAt]))
		if observed.After(generatedAt) {
			return errResponse
		}
		namespace := stringValue(row[keyNamespace].(map[string]any)[keyValue])
		if namespace != sourceNamespaces[stringValue(row[keySourceRef])] || row[keyStale] != sourceStale[stringValue(row[keySourceRef])] {
			return errResponse
		}
		if ref := stringValue(row[keyComponentRef]); ref != "" && componentNamespaces[ref] != namespace {
			return errResponse
		}
		facts, ok := row[keyFacts].(map[string]any)
		if !ok {
			return errResponse
		}
		for key, value := range facts {
			switch key {
			case keyReplicas, keyReadyReplicas, "availableReplicas", "updatedReplicas", keyUnavailableReplicas, "succeeded", "failed", "active", keyGeneration, keyObservedGeneration:
				if !count(value) {
					return errResponse
				}
			case keyPhase:
				if !stringsContains([]string{"Pending", "Running", "Succeeded", "Failed", "Unknown", "Bound", "Available", "Released", keyLost, "Active", "Terminating"}, stringValue(value)) {
					return errResponse
				}
			}
		}
	}
	evidenceRows, ok := data[keyEvidence].([]any)
	if !ok || len(evidenceRows) > maxEvidence {
		return errResponse
	}
	evidence := map[string]bool{}
	for _, value := range evidenceRows {
		row, ok := value.(map[string]any)
		if !ok || !refs[stringValue(row[keyRef])] || evidence[stringValue(row[keyRef])] || !stringsContains([]string{keySavedcomponent, keyObservationsource, keyObservedresource}, stringValue(row[keyType])) || !stringsContains([]string{keySavedapplication, keyAgentprojection}, stringValue(row[keyOrigin])) {
			return errResponse
		}
		ref := stringValue(row[keyRef])
		kind, origin := keyObservedresource, keyAgentprojection
		if components[ref] {
			kind = keySavedcomponent
			origin = keySavedapplication
		} else if sources[ref] {
			kind = keyObservationsource
		}
		if row[keyType] != kind || row[keyOrigin] != origin {
			return errResponse
		}
		evidence[stringValue(row[keyRef])] = true
	}
	if len(evidence) != len(refs) {
		return errResponse
	}
	return nil
}
func stringValue(value any) string { text, _ := value.(string); return text }
func validateInsights(data map[string]any) error {
	if data[keySchemaVersion] != keyKubeorchinsightsv1 || data[keyEngine] != "deterministic-evidence" || data[keyRulesVersion] != "1" || !stringsContains([]string{"explain", "diagnose"}, stringValue(data[keyMode])) {
		return errResponse
	}
	ctx, ok := data[keyContext].(map[string]any)
	if !ok {
		return errResponse
	}
	if err := validateContext(ctx); err != nil {
		return err
	}
	provider, ok := data[keyProvider].(map[string]any)
	if !ok || provider[keyStatus] != keyUnavailable || provider[keyReason] != keyNotconfigured {
		return errResponse
	}
	for _, key := range []string{keyChecks, keyNotChecked} {
		if _, err := stringList(data[key], maxPageSize); err != nil {
			return err
		}
	}
	known := map[string]bool{}
	for _, value := range ctx[keyEvidence].([]any) {
		known[stringValue(value.(map[string]any)[keyRef])] = true
	}
	findings, ok := data[keyFindings].([]any)
	if !ok || len(findings) > maxFindings {
		return errResponse
	}
	for _, value := range findings {
		row, ok := value.(map[string]any)
		if !ok || !boundedString(row[keyCode], false) || !boundedString(row[keySummary], false) || !stringsContains([]string{"info", "warning"}, stringValue(row[keySeverity])) {
			return errResponse
		}
		refs, err := stringList(row[keyEvidenceRefs], maxEvidence)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if !known[ref] {
				return errResponse
			}
		}
		if _, err = stringList(row[keyNextChecks], maxPageSize); err != nil {
			return err
		}
	}
	return nil
}
