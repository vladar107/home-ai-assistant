package telegram

import (
	"strings"
	"testing"

	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

// A street address no listing showed, in a trip update, reaches the model's rewrite as written, and
// the user gets the update with the address.
func TestATripUpdatesNewAddressReachesTheRewriteAsWritten(t *testing.T) {
	t.Parallel()
	const address = "Lindenlaan 12, Westfield"
	h := newTripUpdateHarnessWith(t, harnessOptions{placeholders: true, web: true})
	h.write(1, 0, spanishSample)

	done := h.begin(mondayMorning)
	h.wantCheck(spanishSample, disruption("Example Air", "https://example.com/terminal", "The terminal is closed; check-in moves to "+address+"."))
	call := receive(t, h.ctx, h.runtime.calls)
	message := call.request.Message
	if !strings.HasPrefix(message, rewriteOpening) || !strings.Contains(message, "check-in moves to "+address+".\n---") || strings.Contains(message, "⟦address-") {
		t.Fatalf("rewrite run = %q, want the new address as written", message)
	}
	spanish := "Conference: noticias, sin verificar" + updateBullet + "Example Air (web): La terminal está cerrada; la facturación pasa a " + address + "."
	call.answer <- agentruntime.RunResult{Final: spanish}
	h.wantUpdate(spanish)
	receive(t, h.ctx, done)
}
