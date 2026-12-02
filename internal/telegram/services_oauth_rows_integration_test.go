package telegram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/connectors/mcp"
	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	"github.com/vladar107/home-ai-assistant/internal/testutil/mcpsim"
	"github.com/vladar107/home-ai-assistant/internal/testutil/oauthsim"
)

func rowTexts(keyboard InlineKeyboard, row int) []string {
	texts := make([]string, 0, len(keyboard[row]))
	for _, button := range keyboard[row] {
		texts = append(texts, button.Text)
	}
	return texts
}

func (h *conversationHarness) setGrant(column, value, server string) {
	h.t.Helper()
	if _, err := h.db.ExecContext(h.ctx, `UPDATE mcp_oauth_grants SET `+column+` = ? WHERE principal_id = 'alice' AND server = ?`, value, server); err != nil {
		h.t.Fatal(err)
	}
}

// openServices opens Services on the settings message of settingsUpdate with the press of
// pressUpdate and returns the page.
func (h *conversationHarness) openServices(pressUpdate, settingsUpdate int64) editedMessage {
	h.t.Helper()
	return h.openSettingsPage(pressUpdate, 101, settingsMessageID(settingsUpdate), "services")
}

// connectBoard presses Connect, takes the message with the sign-in button, and pastes the address
// the browser ends on.
func (w *signInWorld) connectBoard(h *conversationHarness, pressUpdate, pasteUpdate, settingsUpdate int64, data string) sentMessage {
	w.t.Helper()
	return w.connectBoardAs(h, 101, pressUpdate, pasteUpdate, settingsUpdate, data)
}

func (w *signInWorld) connectBoardAs(h *conversationHarness, userID, pressUpdate, pasteUpdate, settingsUpdate int64, data string) sentMessage {
	w.t.Helper()
	h.press(pressUpdate, userID, settingsMessageID(settingsUpdate), data)
	message := h.nextMessage()
	if len(message.keyboard) != 1 || len(message.keyboard[0]) != 1 || message.keyboard[0][0].URL == "" || message.keyboard[0][0].CallbackData != "" {
		w.t.Fatalf("the sign-in message = %+v", message)
	}
	w.addresses = append(w.addresses, message.keyboard[0][0].URL)
	address := w.browse(message.keyboard[0][0].URL)
	h.push(textUpdate(pasteUpdate, userID, address))
	h.wantDeleted(userID, pasteUpdate)
	h.wantMessage(userID, signedInBoard)
	return message
}

// Each state of an oauth row has its explanation and buttons, an orphan grant has a Disconnect
// alone, and Connect sends the consent link as a button that the paste then completes.
func TestServicesPageShowsOAuthRowsInEachState(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()
	if _, err := w.service.SetEnabled(h.ctx, "alice", "board", true); err != nil {
		t.Fatal(err)
	}

	h.requestSettings(1, 101)
	page := h.openServices(2, 1)
	if !strings.Contains(page.text, "Board: Needs connecting\nA board.") || !slices.Equal(rowTexts(page.keyboard, 0), []string{"Turn off Board", "Connect Board"}) {
		t.Fatalf("not connected page = %+v", page)
	}

	message := w.connectBoard(h, 3, 4, 1, "mcp:connect:board")
	if strings.Contains(message.text, "http") || message.text != servicesSignInSteps.FormatIn(locale.English, signInTitle) {
		t.Fatalf("the sign-in text = %q", message.text)
	}
	if !strings.Contains(message.text, "expires in ten minutes") || !strings.Contains(message.text, "paste it here") {
		t.Fatalf("the sign-in text lacks its instructions: %q", message.text)
	}
	page = h.openServices(5, 1)
	if !strings.Contains(page.text, "Board: On\nA board.\nAccess granted: read.") || !slices.Equal(rowTexts(page.keyboard, 0), []string{"Turn off Board", "Disconnect Board"}) {
		t.Fatalf("connected page = %+v", page)
	}

	update := int64(6)
	for _, step := range []struct {
		column, value string
		label, detail string
		buttons       []string
	}{
		{"state", "needs_more_access", "Needs reconnection", "now asks for more access", []string{"Turn off Board", "Reconnect Board", "Disconnect Board"}},
		{"state", "reconnect", "Needs reconnection", "stopped working", []string{"Reconnect Board", "Disconnect Board"}},
		{"state", "refused", "Problem", "asked for more access too often", []string{"Reconnect Board", "Disconnect Board"}},
		{"state", "active", "On", "Access granted: read.", []string{"Turn off Board", "Disconnect Board"}},
		{"resource", "https://other.example.com/mcp", "Needs reconnection", "changed how it signs in", []string{"Reconnect Board", "Disconnect Board"}},
	} {
		h.setGrant(step.column, step.value, "board")
		page = h.openServices(update, 1)
		update++
		if !strings.Contains(page.text, "Board: "+step.label+"\nA board.") || !strings.Contains(page.text, step.detail) || !slices.Equal(rowTexts(page.keyboard, 0), step.buttons) {
			t.Fatalf("%s page = %+v", step.value, page)
		}
	}

	if _, err := h.db.ExecContext(h.ctx, `INSERT INTO mcp_oauth_grants (principal_id, server, resource, issuer, client_id, client_auth_method, scopes, token_endpoint, private_network, allowed_origins, state, connected_at)
		SELECT principal_id, 'gone', resource, issuer, client_id, client_auth_method, scopes, token_endpoint, private_network, allowed_origins, 'active', connected_at FROM mcp_oauth_grants WHERE server = 'board'`); err != nil {
		t.Fatal(err)
	}
	page = h.openServices(update, 1)
	update++
	if !strings.Contains(page.text, "gone: connected, no longer offered\n") || !slices.Equal(rowTexts(page.keyboard, 1), []string{"Disconnect gone"}) || page.keyboard[1][0].CallbackData != "mcp:forget:gone" {
		t.Fatalf("orphan page = %+v", page)
	}
	if edit := h.press(update, 101, settingsMessageID(1), "mcp:forget:gone"); !strings.Contains(edit.text, servicesOrphanRemovedNote.FormatIn(locale.English, "gone")) || strings.Contains(edit.text, "gone: connected") {
		t.Fatalf("orphan disconnect page = %+v", edit)
	}
	h.assertNothingReachedTheModel(runtime, update+1)
	w.assertHidden(h)
}

// A grant of many long scopes is told on one clipped line, so the page stays within Telegram's
// message limit.
func TestServicesOAuthRowWithManyLongScopesFits(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()
	h.requestSettings(1, 101)
	w.connectBoard(h, 2, 3, 1, "mcp:connect:board")

	scopes := make([]string, 30)
	for i := range scopes {
		scopes[i] = fmt.Sprintf("%02d", i) + strings.Repeat("s", 126)
	}
	encoded, err := json.Marshal(scopes)
	if err != nil {
		t.Fatal(err)
	}
	h.setGrant("scopes", string(encoded), "board")
	page := h.openServices(4, 1)
	if units := utf16Length(page.text); units > messageLimit {
		t.Fatalf("page of %d UTF-16 units", units)
	}
	detail := servicesGrantedLine.FormatIn(locale.English, strings.Join(scopes, ", "))
	clipped := clipUTF16(detail, serviceDescriptionUnits)
	if !strings.HasSuffix(clipped, "…") || !strings.Contains(page.text, "Board: On\nA board.\n"+clipped) {
		t.Fatalf("the scopes line is not clipped:\n%s", page.text)
	}
}

// Disconnect says whether the service revoked the access, could not be asked to, or did not
// confirm, and turns the service off.
func TestServicesDisconnectOAuthTellsHowRevocationWent(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()

	h.requestSettings(1, 101)
	h.openServices(2, 1)
	w.connectBoard(h, 3, 4, 1, "mcp:connect:board")
	edit := h.press(5, 101, settingsMessageID(1), "mcp:disconnect:board")
	if want := ServicesRemovedNote(signInTitle) + " " + ServicesRevokedNote(); !strings.Contains(edit.text, want) {
		t.Fatalf("revoked page = %q, want %q", edit.text, want)
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 {
		t.Fatalf("revocations = %d", len(revocations))
	}
	if status, err := w.service.Status(h.ctx, "alice", "board"); err != nil || status.Enabled || status.Scopes != nil {
		t.Fatalf("status after disconnect = %+v", status)
	}
	if edit := h.press(6, 101, settingsMessageID(1), "mcp:disconnect:board"); strings.Contains(edit.text, ServicesRemovedNote(signInTitle)) {
		t.Fatalf("a second disconnect reported a removal: %q", edit.text)
	}

	w.as.SetRevocationStatus(http.StatusBadRequest)
	w.connectBoard(h, 7, 8, 1, "mcp:connect:board")
	edit = h.press(9, 101, settingsMessageID(1), "mcp:disconnect:board")
	if want := ServicesRemovedNote(signInTitle) + " " + ServicesRevokeFailedNote(); !strings.Contains(edit.text, want) {
		t.Fatalf("failed page = %q, want %q", edit.text, want)
	}

	w.as.SetRevocationStatus(0)
	w.as.EditMetadata(func(m *oauthsim.Metadata) { m.RevocationEndpoint = "" })
	w.connectBoard(h, 10, 11, 1, "mcp:connect:board")
	edit = h.press(12, 101, settingsMessageID(1), "mcp:disconnect:board")
	if want := ServicesRemovedNote(signInTitle) + " " + ServicesUnrevokedNote(); !strings.Contains(edit.text, want) {
		t.Fatalf("unsupported page = %q, want %q", edit.text, want)
	}
	h.assertNothingReachedTheModel(runtime, 13)
	w.assertHidden(h)
}

// A press binds to the one who made it: Disconnect removes and revokes only the presser's own
// grant, and a press for a service that is not there does nothing.
func TestServicesOAuthPressesBindToThePresser(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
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
	if h.count(`SELECT count(*) FROM mcp_oauth_grants WHERE server = 'board'`) != 2 {
		t.Fatal("both users should hold a grant")
	}

	edit := h.press(9, 202, settingsMessageID(5), "mcp:disconnect:board")
	if want := ServicesRemovedNote(signInTitle) + " " + ServicesRevokedNote(); !strings.Contains(edit.text, want) {
		t.Fatalf("bob's disconnect page = %q", edit.text)
	}
	if revocations := w.as.Revocations(); len(revocations) != 1 {
		t.Fatalf("revocations = %d, want only bob's", len(revocations))
	}
	if h.count(`SELECT count(*) FROM mcp_oauth_grants WHERE principal_id = 'bob'`) != 0 || h.count(`SELECT count(*) FROM mcp_oauth_grants WHERE principal_id = 'alice'`) != 1 {
		t.Fatal("bob's disconnect did not remove exactly his own grant")
	}
	if !w.connected(h) {
		t.Fatal("bob's press removed alice's grant")
	}
	for update, data := range []string{"mcp:forget:board", "mcp:forget:gone", "mcp:disconnect:gone"} {
		if edit := h.press(int64(10+update), 101, settingsMessageID(1), data); strings.Contains(edit.text, "no longer") {
			t.Fatalf("alice's press of %s = %+v", data, edit)
		}
	}
	h.wantNoMessage()
	if !w.connected(h) || len(w.as.Revocations()) != 1 {
		t.Fatal("a press for a service that is not there changed alice's grant")
	}
	h.assertNothingReachedTheModel(runtime, 13)
	w.assertHidden(h)
}

// A grant of an entry that now signs in with a key is an orphan under the entry's title: its
// Disconnect removes the grant and leaves the key and the switch alone.
func TestServicesOrphanGrantOfAKeyedEntryLeavesTheKey(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	shop := newListingsServer(t)
	w, options := newSignInWorld(t, harnessOptions{}, keyedServer("prices", shop, "alice"))
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()
	if _, err := w.service.Connect(h.ctx, "alice", "prices", aliceMCPKey); err != nil {
		t.Fatal(err)
	}
	if _, err := h.db.ExecContext(h.ctx, `INSERT INTO mcp_oauth_grants (principal_id, server, resource, issuer, client_id, client_auth_method, scopes, token_endpoint, private_network, allowed_origins, state, connected_at)
		VALUES ('alice', 'prices', 'https://mcp.example.com', 'https://auth.example.org', 'client', 'none', '["read"]', 'https://auth.example.org/token', 0, '[]', 'active', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}

	h.requestSettings(1, 101)
	page := h.openServices(2, 1)
	if !strings.Contains(page.text, "Prices prices: connected, no longer offered") || !slices.Equal(rowTexts(page.keyboard, 1), []string{"Disconnect Prices prices"}) || page.keyboard[1][0].CallbackData != "mcp:forget:prices" {
		t.Fatalf("page = %+v", page)
	}
	edit := h.press(3, 101, settingsMessageID(1), "mcp:forget:prices")
	if !strings.Contains(edit.text, servicesOrphanRemovedNote.FormatIn(locale.English, "Prices prices")) || strings.Contains(edit.text, "no longer offered") {
		t.Fatalf("forget page = %q", edit.text)
	}
	if status, err := w.service.Status(h.ctx, "alice", "prices"); err != nil || status.Key != mcp.KeyConnected {
		t.Fatalf("the key after forgetting the grant = %+v, %v", status, err)
	}
	h.assertNothingReachedTheModel(runtime, 4)
}

// A sign-in that cannot start is told without the service's words or any address, and a Reconnect
// starts the sign-in the same way as Connect.
func TestServicesConnectRefusalsAreToldPlainly(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	w, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()

	h.requestSettings(1, 101)
	h.openServices(2, 1)
	w.as.EditMetadata(func(m *oauthsim.Metadata) { m.Issuer = "https://other.example.org" })
	if edit := h.press(3, 101, settingsMessageID(1), "mcp:connect:board"); !strings.Contains(edit.text, servicesChangedNote.FormatIn(locale.English, signInTitle)) {
		t.Fatalf("changed sign-in page = %q", edit.text)
	}
	h.wantNoMessage()

	w.as.EditMetadata(func(m *oauthsim.Metadata) { m.Issuer = w.issuer })
	w.connectBoard(h, 4, 5, 1, "mcp:connect:board")
	h.setGrant("state", "needs_more_access", "board")
	h.openServices(6, 1)
	w.connectBoard(h, 7, 8, 1, "mcp:connect:board")

	h.setGrant("state", "reconnect", "board")
	overview := h.requestSettings(9, 101)
	if want := attentionMark + " Reconnect Board in Services."; !strings.Contains(overview.text, want) || strings.Contains(overview.text, "Connect your key again") {
		t.Fatalf("overview = %q", overview.text)
	}
	h.assertNothingReachedTheModel(runtime, 10)
	w.assertHidden(h)
}

// Each class of refusal at Connect has its note, which names no address and none of the service's
// words.
func TestServicesConnectRefusalNotesByClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arm  func(w *signInWorld)
		want locale.Text
	}{
		{"scope exceeded", func(w *signInWorld) {
			w.sim.EnableOAuth(mcpsim.OAuth{
				Server: w.as, Resource: rehostURL(w.t, w.sim.URL(), "mcp.example.com"), AuthorizationServers: []string{w.issuer},
				ScopesSupported: []string{"read"}, ResourceMetadataURL: rehostURL(w.t, w.sim.PRMURL(), "mcp.example.com"), Scopes: []string{"admin"},
			})
		}, servicesExceededNote},
		{"operator setup", func(w *signInWorld) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.RegistrationEndpoint = "" })
		}, servicesOperatorNote},
		{"unavailable", func(w *signInWorld) {
			w.as.EditMetadata(func(m *oauthsim.Metadata) { m.RegistrationEndpoint = "https://auth.example.org:1/register" })
		}, servicesUnavailableNote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runtime := newControlledRuntime()
			w, options := newSignInWorld(t, harnessOptions{})
			h := newConversationHarnessWithOptions(t, runtime, options)
			h.provision("alice", "account-alice")
			h.start()

			h.requestSettings(1, 101)
			h.openServices(2, 1)
			if tc.name == "scope exceeded" {
				w.connectBoard(h, 3, 4, 1, "mcp:connect:board")
			}
			tc.arm(w)
			edit := h.press(5, 101, settingsMessageID(1), "mcp:connect:board")
			if want := tc.want.FormatIn(locale.English, signInTitle); !strings.Contains(edit.text, want) {
				t.Fatalf("page = %q, want %q", edit.text, want)
			}
			h.wantNoMessage()
			w.assertHidden(h)
		})
	}
}

// /privacy names what an OAuth grant stores and where.
func TestServicesPrivacyNamesWhatAnOAuthGrantStores(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	_, options := newSignInWorld(t, harnessOptions{})
	h := newConversationHarnessWithOptions(t, runtime, options)
	h.provision("alice", "account-alice")
	h.start()

	h.push(textUpdate(1, 101, "/privacy"))
	reply := h.nextMessage()
	line := localetest.English(ServicesOAuthPrivacyLine)
	for _, want := range []string{line, "refresh tokens", "who granted it", "credential file", "database", "revoke"} {
		if !strings.Contains(reply.text, want) {
			t.Fatalf("/privacy lacks %q:\n%s", want, reply.text)
		}
	}
}
