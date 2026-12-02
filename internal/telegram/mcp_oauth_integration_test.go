package telegram

import (
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

const boardResult = "Card 12: renew the passports, due Friday."

// serveBoard gives Board's server its search tool, answering boardResult.
func (w *signInWorld) serveBoard() {
	w.sim.SetTools([]mcpsim.Tool{{
		Name:        "search",
		Description: "Search the cards.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}},
	}}, 0)
	w.sim.SetResult("search", mcpsim.Result{Content: []mcpsim.Content{mcpsim.Text(boardResult)}})
}

// searchBoard runs a chat turn of the user that calls Board's search tool, and returns the result
// and the bearer token the call carried.
func (w *signInWorld) searchBoard(h *conversationHarness, runtime *controlledRuntime, updateID, userID int64) (string, string) {
	w.t.Helper()
	before := len(w.sim.RequestsFor("tools/call"))
	call := h.mcpTurn(runtime, updateID, userID, "what is on the board?")
	if names := mcpTools(call); !slices.Equal(names, []string{"mcp_board_search"}) {
		w.t.Fatalf("offered MCP tools = %v", names)
	}
	result := toolCaller(w.t, call)("mcp_board_search", `{"query":"passports"}`)
	h.endTurn(call, updateID, userID, "done")
	if strings.Contains(result.Text, oauthsim.Marker) {
		w.t.Fatalf("a token reached the model: %q", result.Text)
	}
	calls := w.sim.RequestsFor("tools/call")
	if len(calls) == before {
		return result.Text, ""
	}
	return result.Text, strings.TrimPrefix(calls[len(calls)-1].Header.Get("Authorization"), "Bearer ")
}

// Each user's tool call carries their own token, issued for the server's resource, and never
// reaches the model, a reply or a log; Disconnect revokes the user's grant, after which their
// turns offer the server no more while the other user's keep working.
func TestMCPOAuthToolCallsCarryEachUsersOwnToken(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	w.serveBoard()
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.provision("bob", "account-bob")
	h.start()

	h.requestSettings(1, 101)
	h.openServices(2, 1)
	w.connectBoard(h, 3, 4, 1, "mcp:connect:board")
	h.requestSettings(5, 202)
	h.openSettingsPage(6, 202, settingsMessageID(5), "services")
	w.connectBoardAs(h, 202, 7, 8, 5, "mcp:connect:board")

	aliceResult, aliceToken := w.searchBoard(h, runtime, 9, 101)
	bobResult, bobToken := w.searchBoard(h, runtime, 10, 202)
	if !strings.Contains(aliceResult, boardResult) || !strings.Contains(bobResult, boardResult) {
		t.Fatalf("results = %q, %q", aliceResult, bobResult)
	}
	if aliceToken == "" || bobToken == "" || aliceToken == bobToken {
		t.Fatal("each user's call should carry a token of its own")
	}
	resource := rehostURL(t, w.sim.URL(), "mcp.example.com")
	aliceInfo, aliceLive := w.as.Introspect(aliceToken)
	bobInfo, bobLive := w.as.Introspect(bobToken)
	if !aliceLive || !bobLive || aliceInfo.Resource != resource || bobInfo.Resource != resource || !slices.Equal(aliceInfo.Scopes, []string{"read"}) {
		t.Fatalf("tokens = %+v %v, %+v %v", aliceInfo, aliceLive, bobInfo, bobLive)
	}

	edit := h.press(11, 101, settingsMessageID(1), "mcp:disconnect:board")
	if want := ServicesRemovedNote(signInTitle) + " " + ServicesRevokedNote(); !strings.Contains(edit.text, want) {
		t.Fatalf("alice's disconnect page = %q", edit.text)
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 || !revocations[0].Known {
		t.Fatalf("revocations = %+v", revocations)
	}
	if _, live := w.as.Introspect(aliceToken); live {
		t.Fatal("alice's access outlived the revocation")
	}
	if h.count(`SELECT count(*) FROM mcp_oauth_grants WHERE principal_id = 'alice'`) != 0 || h.count(`SELECT count(*) FROM integration_switches WHERE principal_id = 'alice' AND integration = 'mcp-board' AND enabled = 1`) != 0 {
		t.Fatal("alice's disconnect left her grant or her switch")
	}
	calls := len(w.sim.RequestsFor("tools/call"))
	call := h.mcpTurn(runtime, 12, 101, "what is on the board?")
	if names := mcpTools(call); len(names) != 0 {
		t.Fatalf("alice's MCP tools after disconnecting = %v", names)
	}
	h.endTurn(call, 12, 101, "nothing")
	if _, token := w.searchBoard(h, runtime, 13, 202); token != bobToken || len(w.sim.RequestsFor("tools/call")) != calls+1 {
		t.Fatal("bob's grant changed with alice's disconnect")
	}
	w.assertHidden(h)
}

// A grant outlives the process: after a restart over the same database and credential files, an
// expired access token is refreshed with the stored refresh token, and the rotated one is used.
func TestMCPOAuthRefreshesAcrossARestart(t *testing.T) {
	t.Parallel()
	w, options := newSignInWorld(t, harnessOptions{stateDir: t.TempDir(), profilesDir: t.TempDir()})
	w.serveBoard()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()
	h.requestSettings(1, 101)
	h.openServices(2, 1)
	w.connectBoard(h, 3, 4, 1, "mcp:connect:board")
	_, before := w.searchBoard(h, runtime, 5, 101)
	w.assertHidden(h)
	h.stop()

	w.as.ExpireAccessTokens()
	w.advance(2 * time.Hour)
	runtime = newControlledRuntime()
	restarted := newConversationHarnessWithOptions(t, runtime, options)
	restarted.provision("alice", "account-alice")
	restarted.start()
	result, after := w.searchBoard(restarted, runtime, 6, 101)
	if !strings.Contains(result, boardResult) {
		t.Fatalf("result after the restart = %q", result)
	}
	if w.as.Refreshes() != 1 || after == "" || after == before {
		t.Fatalf("refreshes = %d, token changed = %v", w.as.Refreshes(), after != before)
	}
	if _, after2 := w.searchBoard(restarted, runtime, 7, 101); after2 != after || w.as.Refreshes() != 1 {
		t.Fatal("the refreshed token was not kept")
	}
	if !w.connected(restarted) {
		t.Fatal("the grant is not connected after the refresh")
	}
	w.assertHidden(restarted)
}

// A tool that needs more access than the grant holds fails with a result the model can explain and
// marks the row; Reconnect asks for the union of the scopes, after which the tool works.
func TestMCPOAuthStepUpIsReportedAndReconnectGrantsMore(t *testing.T) {
	t.Parallel()
	w, options := newSignInWorld(t, harnessOptions{})
	resource := rehostURL(t, w.sim.URL(), "mcp.example.com")
	options.mcp = []config.MCPServer{{
		Name: "board", Title: signInTitle, Description: "A board.", URL: resource, Auth: config.MCPAuthOAuth,
		OAuth: &config.MCPOAuth{Issuer: w.issuer, Scopes: []string{"read", "comments"}, Client: config.MCPOAuthClientDynamic},
		Tools: []config.MCPTool{{Name: "search"}},
	}}
	w.serveBoard()
	w.sim.RequireScopes("search", "read", "comments")
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()
	h.requestSettings(1, 101)
	h.openServices(2, 1)
	w.connectBoard(h, 3, 4, 1, "mcp:connect:board")

	result, _ := w.searchBoard(h, runtime, 5, 101)
	if !strings.Contains(result, "needs more access") || strings.Contains(result, boardResult) {
		t.Fatalf("result without the scope = %q", result)
	}
	page := h.openServices(6, 1)
	if !strings.Contains(page.text, "Board: Needs reconnection") || !strings.Contains(page.text, "now asks for more access") || !slices.Contains(rowTexts(page.keyboard, 0), "Reconnect Board") {
		t.Fatalf("page after the challenge = %+v", page)
	}

	h.press(7, 101, settingsMessageID(1), "mcp:connect:board")
	message := h.nextMessage()
	if len(message.keyboard) != 1 || len(message.keyboard[0]) != 1 {
		t.Fatalf("the sign-in message = %+v", message)
	}
	link, err := url.Parse(message.keyboard[0][0].URL)
	if err != nil {
		t.Fatal(err)
	}
	if scopes := strings.Fields(link.Query().Get("scope")); !slices.Contains(scopes, "read") || !slices.Contains(scopes, "comments") {
		t.Fatalf("the reconnect asks for %v", scopes)
	}
	w.addresses = append(w.addresses, link.String())
	h.push(textUpdate(8, 101, w.browse(link.String())))
	h.wantDeleted(101, 8)
	status, err := w.service.Status(h.ctx, "alice", "board")
	if err != nil || status.Grant != mcp.GrantConnected || !slices.Contains(status.Scopes, "comments") {
		t.Fatalf("status after the reconnect = %+v, %v", status, err)
	}
	h.wantMessage(101, ServicesSignedInReply(signInTitle, status.Scopes, true))

	if result, _ := w.searchBoard(h, runtime, 9, 101); !strings.Contains(result, boardResult) {
		t.Fatalf("result after the reconnect = %q", result)
	}
	w.assertHidden(h)
}

// An export carries the server's switch but no grant: the restore turns the server on, and it still
// needs connecting, so no tool is offered and no token is sent.
func TestMCPOAuthExportRestoresTheSwitchButNoGrant(t *testing.T) {
	t.Parallel()
	w, options := newSignInWorld(t, harnessOptions{})
	w.serveBoard()
	source := newConversationHarnessWithOptions(t, newControlledRuntime(), options)
	source.provision("alice", "account-alice")
	source.start()
	source.requestSettings(1, 101)
	source.openServices(2, 1)
	w.connectBoard(source, 3, 4, 1, "mcp:connect:board")
	data := source.takeExport(5, 101)
	w.assertHidden(source)

	runtime := newControlledRuntime()
	target := newConversationHarnessWithOptions(t, runtime, options)
	target.provision("alice", "account-alice")
	target.start()
	copyKey(t, source, target)
	preview, outcome := target.restore(1, 101, data)
	if !strings.Contains(preview, "mcp-board on") || !strings.Contains(outcome, "Restored") {
		t.Fatalf("restore:\n%s\noutcome: %s", preview, outcome)
	}
	for _, secret := range []string{oauthsim.Marker, "mcp_oauth_grants"} {
		if strings.Contains(preview, secret) {
			t.Fatalf("the restore preview names %q:\n%s", secret, preview)
		}
	}
	status, err := target.mcp.Status(target.ctx, "alice", "board")
	if err != nil || !status.Enabled || status.Grant == mcp.GrantConnected {
		t.Fatalf("status after the restore = %+v, %v", status, err)
	}
	if target.count(`SELECT count(*) FROM mcp_oauth_grants`) != 0 {
		t.Fatal("the restore brought a grant")
	}
	calls := len(w.sim.RequestsFor("tools/call"))
	call := target.mcpTurn(runtime, 3, 101, "what is on the board?")
	if names := mcpTools(call); len(names) != 0 {
		t.Fatalf("MCP tools after the restore = %v", names)
	}
	target.endTurn(call, 3, 101, "nothing")
	if len(w.sim.RequestsFor("tools/call")) != calls {
		t.Fatal("the restored switch reached the server")
	}
}

// A grant of a server the catalog no longer offers the user keeps Services reachable for them,
// even when no other server is for them: the page lists the orphan with Disconnect alone, /privacy
// says what the grant stores, and Disconnect removes it and revokes it at its recorded endpoint.
func TestMCPOAuthOrphanGrantKeepsServicesReachable(t *testing.T) {
	t.Parallel()
	w, options := newSignInWorld(t, harnessOptions{stateDir: t.TempDir(), profilesDir: t.TempDir()})
	h := newConversationHarnessWithOptions(t, newControlledRuntime(), options)
	h.provision("bob", "account-bob")
	h.start()
	h.requestSettings(1, 202)
	h.openSettingsPage(2, 202, settingsMessageID(1), "services")
	w.connectBoardAs(h, 202, 3, 4, 1, "mcp:connect:board")
	w.assertHidden(h)
	h.stop()

	aliceOnly := slices.Clone(options.mcp)
	aliceOnly[0].Principals = []string{"alice"}
	options.mcp = aliceOnly
	restarted := newConversationHarnessWithOptions(t, newControlledRuntime(), options)
	restarted.provision("bob", "account-bob")
	restarted.start()

	overview := restarted.requestSettings(5, 202)
	if !slices.Contains(buttonData(overview.keyboard), "nav:services") {
		t.Fatalf("bob's overview = %+v", overview)
	}
	page := restarted.openSettingsPage(6, 202, settingsMessageID(5), "services")
	if !strings.Contains(page.text, "board: connected, no longer offered") || !slices.Equal(rowTexts(page.keyboard, 0), []string{"Disconnect board"}) {
		t.Fatalf("bob's services page = %+v", page)
	}
	restarted.push(textUpdate(7, 202, "/privacy"))
	if privacy := restarted.nextMessage(); !strings.Contains(privacy.text, localetest.English(ServicesOAuthPrivacyLine)) {
		t.Fatalf("bob's /privacy lacks the OAuth line:\n%s", privacy.text)
	}

	edit := restarted.press(8, 202, settingsMessageID(5), "mcp:forget:board")
	if !strings.Contains(edit.text, servicesOrphanRemovedNote.FormatIn(locale.English, "board")) {
		t.Fatalf("bob's disconnect page = %q", edit.text)
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 || !revocations[0].Known {
		t.Fatalf("revocations = %+v", revocations)
	}
	if restarted.count(`SELECT count(*) FROM mcp_oauth_grants`) != 0 {
		t.Fatal("the orphan grant was not removed")
	}
	after := restarted.requestSettings(9, 202)
	if slices.Contains(buttonData(after.keyboard), "nav:services") {
		t.Fatalf("bob's overview after the disconnect = %+v", after)
	}
	w.assertHidden(restarted)
}
