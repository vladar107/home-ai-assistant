package telegram

import (
	"strings"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/locale/localetest"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
	"github.com/vladar107/home-ai-assistant/internal/testutil/notionsim"
	"github.com/vladar107/home-ai-assistant/internal/thread"
)

func TestBurstOfTextsInATabIsOneTurn(t *testing.T) {
	t.Parallel()
	runtime := newControlledRuntime()
	h := newConversationHarnessWithOptions(t, runtime, harnessOptions{topics: true, notion: notionsim.New(t)})
	h.provision("alice", "acct-alice")
	if _, err := h.store.AddTab(h.ctx, "alice", 71, "Reports", thread.NamedByFixed); err != nil {
		t.Fatal(err)
	}
	h.start()
	receive(t, h.ctx, h.registrations)
	receive(t, h.ctx, h.registrations)

	h.push(
		tabMessage(10, 71, "first"), tabMessage(11, 71, "second"), tabMessage(12, 71, "third"),
		tabMessage(13, 71, aliceNotionToken), tabMessage(14, 71, "/status"),
	)
	call := receive(t, h.ctx, runtime.calls)
	if call.request.Message != "first\n\nsecond\n\nthird" {
		t.Fatalf("runtime received %q, want the three texts joined", call.request.Message)
	}
	if deleted := h.nextDelete(); deleted.messageID != requestMessageID(13) {
		t.Fatalf("token deletion = %+v", deleted)
	}
	h.wantMessage(101, localetest.English(NotionTokenGuardReply))
	h.wantStatusReply(101, 14)
	h.waitOffset(15)

	call.answer <- agentruntime.RunResult{Response: "all three"}
	h.wantReply(101, 12, "all three")
	h.waitState(12, "delivered")
	if requests := h.count(`SELECT count(*) FROM conversation_requests`); requests != 1 {
		t.Fatalf("persisted %d requests, want 1", requests)
	}
	h.stop()
	select {
	case extra := <-runtime.calls:
		t.Fatalf("a message that stood alone reached the runtime: %+v", extra.request)
	default:
	}
}

// The ways a secret can follow a photo.
var secretUpdates = map[string]func(h *conversationHarness, id int64, secret string) Update{
	"in a caption": func(h *conversationHarness, id int64, secret string) Update { return h.photo(id, 101, secret) },
	"typed":        func(_ *conversationHarness, id int64, secret string) Update { return textUpdate(id, 101, secret) },
	"forwarded": func(_ *conversationHarness, id int64, secret string) Update {
		return forwarded(textUpdate(id, 101, secret))
	},
}

func TestSecretAfterAPhotoStandsAlone(t *testing.T) {
	t.Parallel()
	for name, secretUpdate := range secretUpdates {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runtime := newControlledRuntime()
			h := newConversationHarnessWithOptions(t, runtime, harnessOptions{notion: notionsim.New(t)})
			h.provision("alice", "acct-alice")
			h.start()

			h.push(h.photo(10, 101, "the label"), secretUpdate(h, 11, aliceNotionToken))
			call := receive(t, h.ctx, runtime.calls)
			wantImages(t, call, 10)
			if !strings.Contains(call.request.Message, "the label") || strings.Contains(call.request.Message, aliceNotionToken) {
				t.Fatalf("turn message = %q, want the first caption without the token", call.request.Message)
			}
			if deleted := h.nextDelete(); deleted.messageID != requestMessageID(11) {
				t.Fatalf("token deletion = %+v", deleted)
			}
			h.wantMessage(101, localetest.English(NotionTokenGuardReply))
			call.answer <- agentruntime.RunResult{Response: "amber honey"}
			h.wantReply(101, 10, "amber honey")
		})
	}
}

func TestMessageDuringAnIntakeStandsAlone(t *testing.T) {
	t.Parallel()
	for name, secretUpdate := range secretUpdates {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			prices := newListingsServer(t)
			prices.RequireHeader("Authorization", "Bearer "+aliceMCPKey)
			runtime := newControlledRuntime()
			h := newConversationHarnessWithOptions(t, runtime, harnessOptions{mcp: []config.MCPServer{keyedServer("prices", prices)}})
			h.provision("alice", "acct-alice")
			h.start()
			h.requestSettings(1, 101)
			h.press(2, 101, settingsMessageID(1), "mcp:connect:prices")
			h.nextMessage()

			h.push(h.photo(3, 101, ""), secretUpdate(h, 4, aliceMCPKey))
			call := receive(t, h.ctx, runtime.calls)
			wantImages(t, call, 3)
			h.wantDeleted(101, 4)
			h.wantMessage(101, ServicesConnectedReply("Prices prices"))
			call.answer <- agentruntime.RunResult{Response: "a jar"}
			h.wantReply(101, 3, "a jar")
			h.assertMCPKeysHidden(aliceMCPKey)
		})
	}
}
