package readonlymcp

import (
	"math"
	"time"
)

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

type contextValidator struct {
	refs, sources, components, evidence   map[string]bool
	sourceNamespaces, componentNamespaces map[string]string
	sourceStale                           map[string]bool
	generatedAt                           time.Time
}

func allChecks(checks ...bool) bool {
	for _, valid := range checks {
		if !valid {
			return false
		}
	}
	return true
}
func validRows(value any, limit int, validate func(map[string]any) bool) bool {
	items, ok := value.([]any)
	if !ok || len(items) > limit {
		return false
	}
	for _, item := range items {
		row, valid := item.(map[string]any)
		if !valid || !validate(row) {
			return false
		}
	}
	return true
}
func validateContext(data map[string]any) error {
	if !validContextHeader(data) {
		return errResponse
	}
	generated, _ := time.Parse(time.RFC3339Nano, stringValue(data[keyGeneratedAt]))
	validator := contextValidator{refs: map[string]bool{}, sources: map[string]bool{}, components: map[string]bool{},
		evidence: map[string]bool{}, sourceNamespaces: map[string]string{}, componentNamespaces: map[string]string{},
		sourceStale: map[string]bool{}, generatedAt: generated}
	checks := []struct {
		value    any
		validate func(map[string]any) bool
		limit    int
	}{
		{value: data[keyComponents], limit: maxComponents, validate: validator.component},
		{value: data[keySources], limit: maxSources, validate: validator.source},
		{value: data[keyObservations], limit: maxObservations, validate: validator.observation},
		{value: data[keyEvidence], limit: maxEvidence, validate: validator.evidenceRow},
	}
	for _, check := range checks {
		if !validRows(check.value, check.limit, check.validate) {
			return errResponse
		}
	}
	if !validAvailability(data) {
		return errResponse
	}
	if len(validator.refs) != len(validator.evidence) {
		return errResponse
	}
	return nil
}
func validContextHeader(data map[string]any) bool {
	if !allChecks(data[keySchemaVersion] == keyKubeorchcontextv1, idString(data[keyWorkspaceID]),
		idString(data[keyEnvironmentID]), idString(data[keyApplicationID]), untrustedText(data[keyApplicationName]),
		boundedString(data[keyRevision], false), timeString(data[keyGeneratedAt]),
		stringsContains([]string{keyAvailable, keyStale, keyUnavailable}, stringValue(data[keyAvailability]))) {
		return false
	}
	for _, key := range []string{keyReasons, keyBoundaries} {
		if !validStringEnums(data[key], contextLists[key]) {
			return false
		}
	}
	return true
}
func (v *contextValidator) uniqueRef(row map[string]any) bool {
	ref := stringValue(row[keyRef])
	if !boundedString(row[keyRef], false) || v.refs[ref] {
		return false
	}
	v.refs[ref] = true
	return true
}
func optionalValues(row map[string]any, keys []string, validate func(any) bool) bool {
	for _, key := range keys {
		if value, present := row[key]; present && !validate(value) {
			return false
		}
	}
	return true
}
func (v *contextValidator) component(row map[string]any) bool {
	if !allChecks(v.uniqueRef(row), untrustedText(row[keyNodeID]), stringsContains(componentKinds, stringValue(row[keyKind])),
		stringsContains([]string{keyAvailable, keyUnavailable}, stringValue(row[keyStatus])),
		optionalValues(row, []string{keyName, keyNamespace}, untrustedText),
		optionalValues(row, []string{"desiredReplicas"}, count),
		optionalValues(row,
			[]string{keyReason},
			func(value any) bool {
				return boundedString(value, true) && stringsContains(componentReasons, stringValue(value))
			})) {
		return false
	}
	if row[keyStatus] == keyUnavailable && !boundedString(row[keyReason], false) {
		return false
	}
	if row[keyStatus] == keyAvailable && (!untrustedText(row[keyName]) || !untrustedText(row[keyNamespace])) {
		return false
	}
	ref := stringValue(row[keyRef])
	v.components[ref] = true
	if ns, present := row[keyNamespace]; present {
		v.componentNamespaces[ref] = stringValue(ns.(map[string]any)[keyValue])
	}
	return true
}
func (v *contextValidator) source(row map[string]any) bool {
	stale, valid := row[keyStale].(bool)
	if !allChecks(v.uniqueRef(row), idString(row[keyClusterID]), untrustedText(row[keyNamespace]),
		boundedString(row[keyStatus], false), valid, optionalValues(row, []string{keyReceivedAt}, v.notFuture)) {
		return false
	}
	if !validSourceStatus(stringValue(row[keyStatus]), stale) {
		return false
	}
	ref := stringValue(row[keyRef])
	v.sources[ref] = true
	v.sourceStale[ref] = stale
	v.sourceNamespaces[ref] = stringValue(row[keyNamespace].(map[string]any)[keyValue])
	return true
}
func (v *contextValidator) notFuture(value any) bool {
	if !timeString(value) {
		return false
	}
	timestamp, _ := time.Parse(time.RFC3339Nano, stringValue(value))
	return !timestamp.After(v.generatedAt)
}
func (v *contextValidator) observation(row map[string]any) bool {
	_, validStale := row[keyStale].(bool)
	if !allChecks(v.uniqueRef(row), v.sources[stringValue(row[keySourceRef])],
		untrustedText(row[keyName]), untrustedText(row[keyNamespace]), v.notFuture(row[keyObservedAt]), validStale,
		stringsContains(observedResources, stringValue(row[keyResource]))) {
		return false
	}
	if !v.observationMapping(row) {
		return false
	}
	facts, valid := row[keyFacts].(map[string]any)
	return valid && validFacts(facts)
}
func (v *contextValidator) observationMapping(row map[string]any) bool {
	namespace := stringValue(row[keyNamespace].(map[string]any)[keyValue])
	source := stringValue(row[keySourceRef])
	if namespace != v.sourceNamespaces[source] || row[keyStale] != v.sourceStale[source] {
		return false
	}
	component, present := row[keyComponentRef]
	if !present {
		return true
	}
	if !boundedString(component, true) {
		return false
	}
	ref := stringValue(component)
	return ref == "" || v.components[ref] && v.componentNamespaces[ref] == namespace
}

var numericFacts = []string{keyReplicas, keyReadyReplicas, "availableReplicas", "updatedReplicas", keyUnavailableReplicas,
	"succeeded", "failed", "active", keyGeneration, keyObservedGeneration}
var phases = []string{"Pending",
	"Running",
	"Succeeded",
	"Failed",
	"Unknown",
	"Bound",
	"Available",
	"Released",
	keyLost,
	"Active",
	"Terminating"}

func validFacts(facts map[string]any) bool {
	for key, value := range facts {
		if stringsContains(numericFacts, key) && !count(value) {
			return false
		}
		if key == keyPhase && !stringsContains(phases, stringValue(value)) {
			return false
		}
	}
	return true
}
func (v *contextValidator) evidenceRow(row map[string]any) bool {
	ref := stringValue(row[keyRef])
	if !v.refs[ref] || v.evidence[ref] {
		return false
	}
	kind, origin := keyObservedresource, keyAgentprojection
	if v.components[ref] {
		kind = keySavedcomponent
		origin = keySavedapplication
	} else if v.sources[ref] {
		kind = keyObservationsource
	}
	if row[keyType] != kind || row[keyOrigin] != origin {
		return false
	}
	v.evidence[ref] = true
	return true
}
func stringValue(value any) string { text, _ := value.(string); return text }
func validateInsights(data map[string]any) error {
	if !allChecks(data[keySchemaVersion] == keyKubeorchinsightsv1, data[keyEngine] == engineDeterministic,
		data[keyRulesVersion] == "1", stringsContains([]string{"explain", modeDiagnose}, stringValue(data[keyMode]))) {
		return errResponse
	}
	ctx, valid := data[keyContext].(map[string]any)
	if !valid {
		return errResponse
	}
	if err := validateContext(ctx); err != nil {
		return err
	}
	if !validInsightProvider(data[keyProvider]) {
		return errResponse
	}
	for _, key := range []string{keyChecks, keyNotChecked} {
		if !validStringEnums(data[key], insightLists[key]) {
			return errResponse
		}
	}
	known := map[string]bool{}
	for _, value := range ctx[keyEvidence].([]any) {
		known[stringValue(value.(map[string]any)[keyRef])] = true
	}
	if !validRows(data[keyFindings],
		maxFindings,
		func(row map[string]any) bool {
			return validFinding(row,
				known) &&
				findingSupported(row,
					data)
		}) {
		return errResponse
	}
	return nil
}
func validInsightProvider(value any) bool {
	provider, ok := value.(map[string]any)
	return ok && provider[keyStatus] == keyUnavailable && provider[keyReason] == keyNotconfigured
}
func validFinding(row map[string]any, known map[string]bool) bool {
	if !allChecks(boundedString(row[keyCode], false), boundedString(row[keySummary], false),
		stringsContains([]string{severityInfo, "warning"}, stringValue(row[keySeverity]))) {
		return false
	}
	refs, err := stringList(row[keyEvidenceRefs], maxEvidence)
	if err != nil {
		return false
	}
	for _, ref := range refs {
		if !known[ref] {
			return false
		}
	}
	_, err = stringList(row[keyNextChecks], maxPageSize)
	return err == nil
}

var contextLists = map[string][]string{
	keyReasons: {"observation_unavailable",
		"no_authorized_observation_source",
		"no_canonical_observations",
		"stale_observation",
		"component_summary_unavailable"},
	keyBoundaries: {"read_only",
		"untrusted_text_is_data",
		"positive_allowlist",
		"no_secret_values",
		"no_provider_call",
		"observation_is_not_root_cause"},
}
var componentReasons = []string{"",
	"unsupported_component",
	"ambiguous_component",
	"invalid_manifest_kind",
	"invalid_manifest_version",
	"invalid_manifest_identity",
	"ambiguous_template_namespace",
	"invalid_or_unavailable_component_identity"}
var insightLists = map[string][]string{
	keyChecks: {"saved_component_identity",
		"canonical_observation_mapping",
		"source_freshness",
		"known_observed_phases",
		"observed_replica_counts"},
	keyNotChecked: {"root_cause", "logs", "secret_values", "network_connectivity", "provider_reasoning", "execution"},
}

func validStringEnums(value any, allowed []string) bool {
	values, err := stringList(value, maxPageSize)
	if err != nil {
		return false
	}
	for _, value := range values {
		if !stringsContains(allowed, value) {
			return false
		}
	}
	return true
}
func validAvailability(data map[string]any) bool {
	observations := data[keyObservations].([]any)
	availability := keyUnavailable
	if len(observations) > 0 {
		availability = keyAvailable
		for _, item := range observations {
			if item.(map[string]any)[keyStale] == true {
				availability = keyStale
				break
			}
		}
	}
	return data[keyAvailability] == availability
}
func validSourceStatus(status string, stale bool) bool {
	if !stringsContains([]string{"pending", "active", "revoked", "connected", "disconnected"}, status) {
		return false
	}
	return stale == (status != "connected")
}
func findingSupported(finding, data map[string]any) bool {
	code := stringValue(finding[keyCode])
	ctx := data[keyContext].(map[string]any)
	refs, _ := stringList(finding[keyEvidenceRefs], maxEvidence)
	switch code {
	case "observation_unavailable":
		return finding[keySeverity] == severityInfo && ctx[keyAvailability] == keyUnavailable && len(refs) == 0
	case "saved_component":
		return findingMatches(refs,
			ctx[keyComponents],
			func(row map[string]any) bool { return row[keyStatus] == keyAvailable }) &&
			finding[keySeverity] == severityInfo
	case "source_stale":
		return findingMatches(refs,
			ctx[keySources],
			func(row map[string]any) bool { return row[keyStale] == true }) &&
			finding[keySeverity] == severityInfo
	case "observed_failure_phase", "observed_replicas_not_ready":
		return data[keyMode] == modeDiagnose &&
			finding[keySeverity] == "warning" &&
			findingMatches(refs,
				ctx[keyObservations],
				func(row map[string]any) bool {
					return diagnosticSupported(code,
						row)
				})
	}
	return false
}
func findingMatches(refs []string, rows any, support func(map[string]any) bool) bool {
	if len(refs) != 1 {
		return false
	}
	for _, value := range rows.([]any) {
		row := value.(map[string]any)
		if row[keyRef] == refs[0] {
			return support(row)
		}
	}
	return false
}
func diagnosticSupported(code string, observation map[string]any) bool {
	if observation[keyStale] != false {
		return false
	}
	facts := observation[keyFacts].(map[string]any)
	if code == "observed_failure_phase" {
		return facts[keyPhase] == "Failed" || facts[keyPhase] == keyLost
	}
	replicas, hasReplicas := facts[keyReplicas].(float64)
	ready, hasReady := facts[keyReadyReplicas].(float64)
	return hasReplicas && hasReady && ready < replicas
}

var componentKinds = []string{
	"Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob", "Service", "Ingress",
	"ConfigMap", "Secret", "PersistentVolumeClaim", "HorizontalPodAutoscaler", "NetworkPolicy", "Unknown",
}
var observedResources = []string{
	"v1/pods", "v1/services", "v1/configmaps", "v1/secrets", "v1/persistentvolumeclaims", "v1/endpoints", "v1/events",
	"apps/v1/deployments", "apps/v1/replicasets", "apps/v1/statefulsets", "apps/v1/daemonsets",
	"batch/v1/jobs", "batch/v1/cronjobs", "networking.k8s.io/v1/ingresses",
}
