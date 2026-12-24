package readonlymcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// syncBuffer collects subprocess stderr. os/exec writes to it from its own
// goroutine until Wait returns, so reads while the process runs need the lock.
type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// A helper subprocess runs the same SDK stdio transport as orchcli mcp without
// invoking legacy CLI setup side effects or sharing in-memory transports.
func TestMCPServerProcess(t *testing.T) {
	if os.Getenv("ORCHCLI_MCP_TEST_HELPER") != fixtureLiteral1 {
		return
	}
	client, err := ConfigFromEnvironment()
	if err != nil {
		os.Exit(2)
	}
	err = NewServer(client, keyFixture).Run(context.Background(), NewStdioTransport())
	if err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}
func helperCommand(t *testing.T, core, token string) *exec.Cmd {
	t.Helper()
	command := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestMCPServerProcess$")
	command.Env = append(os.Environ(), "ORCHCLI_MCP_TEST_HELPER=1", "KUBEORCH_CORE_URL="+core, "KUBEORCH_API_TOKEN="+token, "KUBEORCH_API_TOKEN_FILE=")
	return command
}

func toolNames(tools []*mcp.Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestActualStdioSDKToolCatalogCallsAndCancellation(t *testing.T) {
	entered, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get(keyCursor) == "cancel-test" {
			entered <- struct{}{}
			<-r.Context().Done()
			canceled <- struct{}{}
			return
		}
		w.Write([]byte(`{"items":[{"id":"123456789abcdef123456789","name":"untrusted workspace","role":"viewer"}],"pageInfo":{"hasMore":false,"nextCursor":null}}`))
	}))
	defer server.Close()
	command := helperCommand(t, server.URL, fixtureToken)
	var diagnostics syncBuffer
	command.Stderr = &diagnostics
	client := mcp.NewClient(&mcp.Implementation{Name: "stdio-test", Version: fixtureLiteral1}, &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	require.NoError(t, err)
	defer session.Close()
	list, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, list.Tools, 15)
	for _, tool := range list.Tools {
		require.True(t, tool.Annotations.ReadOnlyHint)
		require.NotContains(t, tool.Name, "exec")
		require.NotContains(t, tool.Name, "apply")
	}
	require.Contains(t, toolNames(list.Tools), toolAgentEvents)
	require.Contains(t, toolNames(list.Tools), toolAgentLogs)
	require.Contains(t, toolNames(list.Tools), toolDeploymentRollout)
	result, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: keyKubeorchlistworkspaces, Arguments: map[string]any{}})
	require.NoError(t, callErr)
	require.False(t, result.IsError)
	encoded, _ := json.Marshal(result)
	require.Contains(t, string(encoded), "untrusted workspace")
	require.Contains(t, string(encoded), `\"trust\":\"untrusted\"`)
	require.NotContains(t, string(encoded), fixtureToken)
	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "kubeorch_apply", Arguments: map[string]any{}})
	require.Error(t, err)
	bad, err := session.CallTool(ctx, &mcp.CallToolParams{Name: keyKubeorchlistworkspaces, Arguments: map[string]any{"url": "https://evil"}})
	require.NoError(t, err)
	require.True(t, bad.IsError)
	callCtx, callCancel := context.WithCancel(ctx)
	completed := make(chan error, 1)
	go func() {
		_, err := session.CallTool(callCtx, &mcp.CallToolParams{Name: keyKubeorchlistworkspaces, Arguments: map[string]any{keyCursor: "cancel-test"}})
		completed <- err
	}()
	<-entered
	callCancel()
	select {
	case <-completed:
	case <-time.After(3 * time.Second):
		t.Fatal("MCP call cancellation stalled")
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("MCP cancellation did not reach Core")
	}
	require.NotContains(t, diagnostics.String(), fixtureToken)
}
func TestActualLegacyInitializeHandshakeAndMalformedJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":"123456789abcdef123456789","name":"fixture","role":"viewer"}`))
	}))
	defer server.Close()
	command := helperCommand(t, server.URL, fixtureToken)
	stdin, err := command.StdinPipe()
	require.NoError(t, err)
	stdout, err := command.StdoutPipe()
	require.NoError(t, err)
	var diagnostics syncBuffer
	command.Stderr = &diagnostics
	require.NoError(t, command.Start())
	defer command.Process.Kill()
	scanner := bufio.NewScanner(stdout)
	send := func(value string) { _, err = fmt.Fprintln(stdin, value); require.NoError(t, err) }
	read := func() map[string]any {
		require.True(t, scanner.Scan(), diagnostics.String())
		var result map[string]any
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &result))
		return result
	}
	send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw-fixture","version":"1"}}}`)
	initialized := read()
	require.EqualValues(t, 1, initialized[keyID])
	require.NotNil(t, initialized[keyResult])
	send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	send(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
	require.NotNil(t, read()[keyResult])
	send(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"kubeorch_get_workspace","arguments":{"workspaceId":"123456789abcdef123456789"}}}`)
	require.NotNil(t, read()[keyResult])
	send(`{malformed-json-secret`)
	_ = stdin.Close()
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("invalid JSON did not close stdio")
	}
	require.NotContains(t, diagnostics.String(), "malformed-json-secret")
	require.NotContains(t, diagnostics.String(), fixtureToken)
}

func TestActualStdioRejectsDuplicateProtocolKeys(t *testing.T) {
	command := helperCommand(t, "http://127.0.0.1:1", fixtureToken)
	stdin, err := command.StdinPipe()
	require.NoError(t, err)
	var diagnostics syncBuffer
	command.Stderr = &diagnostics
	require.NoError(t, command.Start())
	defer command.Process.Kill()
	_, err = fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","method":"private-duplicate-secret","params":{}}`)
	require.NoError(t, err)
	require.NoError(t, stdin.Close())
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("ambiguous JSON did not close stdio")
	}
	require.NotContains(t, diagnostics.String(), "private-duplicate-secret")
	require.NotContains(t, diagnostics.String(), fixtureToken)
}

func TestActualStdioAgentPagesAndCancellation(t *testing.T) {
	entered, canceled := make(chan struct{}, 1), make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get(keyCursor) == "cancel-agent-page" {
			entered <- struct{}{}
			<-r.Context().Done()
			canceled <- struct{}{}
			return
		}
		_ = json.NewEncoder(w).Encode(agentFixture(strings.HasSuffix(r.URL.Path, "/logs"), time.Now()))
	}))
	defer server.Close()
	command := helperCommand(t, server.URL, fixtureToken)
	var diagnostics syncBuffer
	command.Stderr = &diagnostics
	client := mcp.NewClient(&mcp.Implementation{Name: "agent-stdio-test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	require.NoError(t, err)
	defer session.Close()
	for _, name := range []string{toolAgentEvents, toolAgentLogs} {
		result, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: agentArguments()})
		require.NoError(t, callErr)
		require.False(t, result.IsError)
		encoded, _ := json.Marshal(result)
		require.NotContains(t, string(encoded), fixtureToken)
		require.Contains(t, string(encoded), fixtureAgentResourceID)
	}
	bad := agentArguments()
	bad["follow"] = true
	rejected, err := session.CallTool(ctx, &mcp.CallToolParams{Name: toolAgentLogs, Arguments: bad})
	require.NoError(t, err)
	require.True(t, rejected.IsError)
	_, err = session.CallTool(ctx, &mcp.CallToolParams{Name: "kubeorch_pod_logs", Arguments: agentArguments()})
	require.Error(t, err)
	callCtx, callCancel := context.WithCancel(ctx)
	completed := make(chan error, 1)
	args := agentArguments()
	args[keyCursor] = "cancel-agent-page"
	go func() {
		_, callErr := session.CallTool(callCtx, &mcp.CallToolParams{Name: toolAgentLogs, Arguments: args})
		completed <- callErr
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("Agent page did not reach Core")
	}
	callCancel()
	select {
	case <-completed:
	case <-time.After(3 * time.Second):
		t.Fatal("Agent page MCP cancellation stalled")
	}
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("Agent page cancellation did not reach Core")
	}
	require.NotContains(t, diagnostics.String(), fixtureToken)
}

// Parent-owned live acceptance supplies an already built CLI and a private
// explicit scoped API-token fixture. This test never bootstraps accounts or
// changes a workspace, registration, token or Kubernetes resource.
func TestActualCLIStdioAgentEvidenceFixture(t *testing.T) {
	file, binary := os.Getenv("MCP_AGENT_TEST_FIXTURE_FILE"), os.Getenv("MCP_AGENT_TEST_BINARY")
	if file == "" || binary == "" {
		t.Skip("set MCP_AGENT_TEST_FIXTURE_FILE and MCP_AGENT_TEST_BINARY for real Core Agent evidence acceptance")
	}
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	var fixture struct {
		CoreURL        string `json:"coreUrl"`
		Token          string `json:"token"`
		WorkspaceID    string `json:"workspaceId"`
		EnvironmentID  string `json:"environmentId"`
		RegistrationID string `json:"registrationId"`
		Namespace      string `json:"namespace"`
		ResourceID     string `json:"resourceId"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	tokenFile := filepath.Join(t.TempDir(), "agent-evidence-token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(fixture.Token), 0600))
	command := exec.CommandContext(t.Context(), binary, "mcp")
	command.Env = append(os.Environ(), "KUBEORCH_CORE_URL="+fixture.CoreURL, "KUBEORCH_API_TOKEN=", "KUBEORCH_API_TOKEN_FILE="+tokenFile)
	var diagnostics syncBuffer
	command.Stderr = &diagnostics
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "actual-agent-evidence-fixture", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	require.NoError(t, err)
	defer session.Close()
	args := map[string]any{keyWorkspaceID: fixture.WorkspaceID, keyEnvironmentID: fixture.EnvironmentID, keyRegistrationID: fixture.RegistrationID, keyNamespace: fixture.Namespace, keyResourceID: fixture.ResourceID}
	expectDenied := os.Getenv("MCP_AGENT_TEST_EXPECT_DENIED") == "1"
	for _, name := range []string{toolAgentEvents, toolAgentLogs} {
		result, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, callErr)
		require.Equal(t, expectDenied, result.IsError, name)
		encoded, _ := json.Marshal(result)
		require.NotContains(t, string(encoded), fixture.Token)
		if !expectDenied {
			require.Contains(t, string(encoded), fixture.ResourceID)
			require.Contains(t, string(encoded), `untrusted`)
			structured, ok := result.StructuredContent.(map[string]any)
			require.True(t, ok, name)
			page, ok := structured["data"].(map[string]any)
			require.True(t, ok, name)
			items, ok := page[keyItems].([]any)
			require.True(t, ok, name)
			require.NotEmpty(t, items, "live fixture must contain actual Agent evidence")
		}
	}
	if !expectDenied {
		args[keyNamespace] = "mcp-denied-namespace"
		for _, name := range []string{toolAgentEvents, toolAgentLogs} {
			result, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
			require.NoError(t, callErr)
			require.True(t, result.IsError, name)
		}
	}
	require.NotContains(t, diagnostics.String(), fixture.Token)
	require.NotContains(t, diagnostics.String(), "Bearer")
}

// Optional live acceptance uses the root-owned local fixture without printing
// its token. Run after the current Core/context candidate is started.
func TestActualCLIStdioCoreFixture(t *testing.T) {
	file := os.Getenv("MCP_TEST_FIXTURE_FILE")
	if file == "" {
		t.Skip("set MCP_TEST_FIXTURE_FILE and MCP_TEST_CORE_URL for actual Core stdio acceptance")
	}
	raw, err := os.ReadFile(file)
	require.NoError(t, err)
	var fixture struct {
		WorkspaceA         string `json:"workspace_a"`
		WorkspaceB         string `json:"workspace_b"`
		EnvironmentAllowed string `json:"environment_allowed"`
		ApplicationAllowed string `json:"application_allowed"`
		ApplicationDenied  string `json:"application_namespace_denied"`
		Restricted         struct {
			Token string `json:"token"`
		} `json:"restricted"`
		AgentAllowed struct {
			Registration struct {
				ID        string `json:"id"`
				Namespace string `json:"namespace"`
			} `json:"registration"`
		} `json:"agent_allowed"`
	}
	require.NoError(t, json.Unmarshal(raw, &fixture))
	// Mint a disposable explicitly read-only credential through the actual Core API.
	fixtureURL := strings.TrimSuffix(os.Getenv("MCP_TEST_CORE_URL"), "/")
	scopes := []string{"environments:read", "applications:read", "clusters:read", "resources:read"}
	if os.Getenv("MCP_TEST_CONTEXT") == fixtureLiteral1 {
		scopes = append(scopes, "context:read", "insights:read")
	}
	requestBody, _ := json.Marshal(map[string]any{keyName: "MCP stdio acceptance", "scopes": scopes, "environmentIds": []string{fixture.EnvironmentAllowed}, "namespaces": []string{fixture.AgentAllowed.Registration.Namespace}, "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)})
	createRequest, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fixtureURL+"/v1/api/workspaces/"+fixture.WorkspaceA+"/api-tokens", bytes.NewReader(requestBody))
	require.NoError(t, err)
	createRequest.Header.Set(keyAuthorization, fixtureLiteralBearer+fixture.Restricted.Token)
	createRequest.Header.Set("Content-Type", "application/json")
	created, err := http.DefaultClient.Do(createRequest)
	require.NoError(t, err)
	defer created.Body.Close()
	require.Equal(t, http.StatusCreated, created.StatusCode)
	var credential struct {
		Secret string `json:"secret"`
		Token  struct {
			ID string `json:"id"`
		} `json:"token"`
	}
	require.NoError(t, json.NewDecoder(created.Body).Decode(&credential))
	require.NotEmpty(t, credential.Secret)
	revoke := func() {
		request, requestErr := http.NewRequestWithContext(t.Context(), http.MethodPost, fixtureURL+"/v1/api/workspaces/"+fixture.WorkspaceA+"/api-tokens/"+credential.Token.ID+"/revoke", nil)
		require.NoError(t, requestErr)
		request.Header.Set(keyAuthorization, fixtureLiteralBearer+fixture.Restricted.Token)
		response, responseErr := http.DefaultClient.Do(request)
		require.NoError(t, responseErr)
		response.Body.Close()
		require.Equal(t, http.StatusNoContent, response.StatusCode)
	}
	defer revoke()

	tokenFile := filepath.Join(t.TempDir(), keyToken)
	require.NoError(t, os.WriteFile(tokenFile, []byte(credential.Secret), 0600))
	binary := filepath.Join(t.TempDir(), "orchcli.exe")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "../..")
	output, err := build.CombinedOutput()
	require.NoError(t, err, string(output))
	command := exec.CommandContext(t.Context(), binary, "mcp")
	command.Env = append(os.Environ(), "KUBEORCH_CORE_URL="+os.Getenv("MCP_TEST_CORE_URL"), "KUBEORCH_API_TOKEN=", "KUBEORCH_API_TOKEN_FILE="+tokenFile)
	var diagnostics syncBuffer
	command.Stderr = &diagnostics
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "live-fixture", Version: fixtureLiteral1}, nil)
	session, err := client.Connect(ctx, &mcp.CommandTransport{Command: command}, nil)
	require.NoError(t, err)
	defer session.Close()
	tools, err := session.ListTools(ctx, nil)
	require.NoError(t, err)
	require.Len(t, tools.Tools, 15)
	for _, test := range []struct {
		args   map[string]any
		name   string
		denied bool
	}{{name: keyKubeorchlistenvironments, args: map[string]any{keyWorkspaceID: fixture.WorkspaceA}, denied: false}, {name: keyKubeorchgetapplication, args: map[string]any{keyWorkspaceID: fixture.WorkspaceA, keyApplicationID: fixture.ApplicationAllowed}, denied: false}, {name: keyKubeorchgetapplication, args: map[string]any{keyWorkspaceID: fixture.WorkspaceA, keyApplicationID: fixture.ApplicationDenied}, denied: true}, {name: keyKubeorchlistenvironments, args: map[string]any{keyWorkspaceID: fixture.WorkspaceB}, denied: true}, {name: "kubeorch_list_clusters", args: map[string]any{keyWorkspaceID: fixture.WorkspaceA}, denied: false}} {
		result, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: test.name, Arguments: test.args})
		require.NoError(t, callErr)
		require.Equal(t, test.denied, result.IsError, test.name)
		encoded, _ := json.Marshal(result)
		require.NotContains(t, string(encoded), fixture.Restricted.Token)
		require.NotContains(t, string(encoded), keyDesiredState)
	}
	if os.Getenv("MCP_TEST_CONTEXT") == fixtureLiteral1 {
		for _, name := range []string{keyKubeorchapplicationcontext, "kubeorch_application_explain", toolDiagnose} {
			result, callErr := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{keyWorkspaceID: fixture.WorkspaceA, keyApplicationID: fixture.ApplicationAllowed}})
			require.NoError(t, callErr)
			require.False(t, result.IsError, name)
		}
	}
	revoke()
	rejected, err := session.CallTool(ctx, &mcp.CallToolParams{Name: keyKubeorchlistenvironments, Arguments: map[string]any{keyWorkspaceID: fixture.WorkspaceA}})
	require.NoError(t, err)
	require.True(t, rejected.IsError)
	require.NotContains(t, diagnostics.String(), credential.Secret)
	require.NotContains(t, diagnostics.String(), fixture.Restricted.Token)
	require.False(t, strings.Contains(diagnostics.String(), "Bearer"))
}
