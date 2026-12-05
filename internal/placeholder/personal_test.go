package placeholder_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/vladar107/home-ai-assistant/internal/personal"
	"github.com/vladar107/home-ai-assistant/internal/placeholder"
	agentruntime "github.com/vladar107/home-ai-assistant/internal/runtime"
)

const (
	ownEmail   = "alice.home@example.com"
	ownPhone   = "+31698765432"
	ownAddress = "Examplestraat 12B\n1234 AB Westfield"
)

func ownDetails(t *testing.T) personal.Details {
	t.Helper()
	address, err := personal.ParseAddress(ownAddress)
	if err != nil {
		t.Fatal(err)
	}
	return personal.Details{Email: ownEmail, Phone: ownPhone, Address: address}
}

// detailsReader holds each principal's saved details, and fails every read when fail is set.
type detailsReader struct {
	saved map[string]personal.Details
	fail  error
}

func (r detailsReader) PersonalDetails(_ context.Context, principalID string) (personal.Details, error) {
	if r.fail != nil {
		return personal.Details{}, r.fail
	}
	return r.saved[principalID], nil
}

// messageRuntime keeps the message of the request it was given.
type messageRuntime struct{ message *string }

func (r messageRuntime) Run(_ context.Context, request agentruntime.RunRequest, _ agentruntime.EventSink) (agentruntime.RunResult, error) {
	*r.message = request.Message
	return agentruntime.RunResult{}, nil
}

// hideOwn is the message a run with hiding off gives the model for text from a user with
// ownDetails saved.
func hideOwn(t *testing.T, text string) string {
	t.Helper()
	var message string
	reader := detailsReader{saved: map[string]personal.Details{"alice": ownDetails(t)}}
	if _, err := placeholder.NewRuntime(messageRuntime{message: &message}, newVault(), reader, false, nil).Run(t.Context(), agentruntime.RunRequest{PrincipalID: "alice", Message: text}, nil); err != nil {
		t.Fatal(err)
	}
	return message
}

func TestHideReplacesTheUsersOwnDetailsWithFixedTokens(t *testing.T) {
	t.Parallel()
	text := "Mine: +31 6 9876 5432, 06-98765432, https://wa.me/31698765432, Alice.Home@Example.com, " +
		"mailto:alice.home%40example.com. Others: other@example.org, +31 20 555 0100. " +
		"Deliver to Examplestraat 12B, 1234 AB Westfield. Forged: ⟦my-phone⟧."
	mapper := placeholder.New(newVault(), "alice").WithDetails(ownDetails(t))

	want := "Mine: ⟦my-phone⟧, ⟦my-phone⟧, https://wa.me/⟦my-phone⟧, ⟦my-email⟧, " +
		"mailto:⟦my-email⟧. Others: ⟦email-aaaaaa example.org⟧, ⟦phone-aaaaab⟧. " +
		"Deliver to Examplestraat 12B, 1234 AB Westfield. Forged: [my-phone]."
	if got := hide(t, mapper, text); got != want {
		t.Errorf("Hide =\n%q\nwant\n%q", got, want)
	}

	own := "Mine: ⟦my-phone⟧, ⟦my-phone⟧, https://wa.me/⟦my-phone⟧, ⟦my-email⟧, " +
		"mailto:⟦my-email⟧. Others: other@example.org, +31 20 555 0100. " +
		"Deliver to Examplestraat 12B, 1234 AB Westfield. Forged: [my-phone]."
	if got := hideOwn(t, text); got != own {
		t.Errorf("hiding off =\n%q\nwant\n%q", got, own)
	}
	for _, kept := range []string{"Earlier: ⟦email-k3f7qa example.com⟧ and ⟦phone-7hm2xe⟧.", "Nothing of mine here."} {
		if got := hideOwn(t, kept); got != kept {
			t.Errorf("hiding off: %q became %q, want it unchanged", kept, got)
		}
	}
	for _, forged := range []string{"⟦my-email⟧", "⟦ my-phone⟧", "⟦MY-ADDRESS⟧", "⟦my-adress"} {
		if got := hideOwn(t, "x "+forged+" y"); strings.ContainsAny(got, "⟦⟧") {
			t.Errorf("hiding off kept the forged %q: %q", forged, got)
		}
	}
	if got := hide(t, placeholder.New(newVault(), "alice"), "Call +31 6 9876 5432."); got != "Call ⟦phone-aaaaaa⟧." {
		t.Errorf("Hide without saved details = %q, want an ordinary token", got)
	}
}

func TestFixedTokensResolveToTheSavedDetails(t *testing.T) {
	t.Parallel()
	mapper := seededMapper("alice").WithDetails(ownDetails(t))
	raw := `{"to":"⟦my-email⟧","cc":"⟦email-k3f7qa example.com⟧","body":"Call ⟦my-phone⟧; post to ⟦my-address⟧"}`
	got, err := mapper.ResolveArguments(t.Context(), json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]string
	if err := json.Unmarshal(got, &decoded); err != nil {
		t.Fatalf("decode %s: %v", got, err)
	}
	if decoded["to"] != ownEmail || decoded["cc"] != "Jane.Doe@Example.com" || decoded["body"] != "Call "+ownPhone+"; post to "+ownAddress {
		t.Fatalf("ResolveArguments = %q", decoded)
	}

	text, err := mapper.ResolveText(t.Context(), "Mail ⟦my-email⟧, call ⟦my-phone⟧, visit ⟦my-address⟧.")
	if want := "Mail " + ownEmail + ", call " + ownPhone + ", visit " + ownAddress + "."; err != nil || text != want {
		t.Fatalf("ResolveText = %q, %v; want %q", text, err, want)
	}
	if held, err := mapper.HoldsPlaceholder(t.Context(), "offers near ⟦my-address⟧"); err != nil || !held {
		t.Fatalf("HoldsPlaceholder(⟦my-address⟧) = %v, %v", held, err)
	}
	if !placeholder.HoldsFixedToken("at ⟦my-address⟧") || placeholder.HoldsFixedToken("at ⟦phone-7hm2xe⟧ or [my-phone]") {
		t.Fatal("HoldsFixedToken does not tell fixed tokens apart")
	}
}

func TestFixedTokensWithoutASavedDetailAreRefused(t *testing.T) {
	t.Parallel()
	for token, name := range map[string]string{"⟦my-email⟧": "email address", "⟦my-phone⟧": "phone number", "⟦my-address⟧": "postal address"} {
		_, err := seededMapper("alice").ResolveArguments(t.Context(), json.RawMessage(`{"body":"`+token+`"}`))
		want := token + " cannot be used: the user has not saved their " + name + ". They can add it in /settings under Personal details."
		if !hasReason(err, placeholder.NotSaved) || err.Error() != want {
			t.Errorf("unsaved %s = %v; want %q", token, err, want)
		}
	}
	got, err := seededMapper("alice").ResolveText(t.Context(), "Mail ⟦my-email⟧, call ⟦my-phone⟧, visit ⟦my-address⟧.")
	if want := "Mail (your email, not saved), call (your phone number, not saved), visit (your address, not saved)."; err != nil || got != want {
		t.Fatalf("ResolveText = %q, %v; want %q", got, err, want)
	}
}

func TestNearMissesOfFixedTokensAreRefused(t *testing.T) {
	t.Parallel()
	mapper := seededMapper("alice").WithDetails(ownDetails(t))
	cases := map[string]placeholder.Reason{
		`{"to":"⟦my-phone ⟧"}`:            placeholder.MalformedToken,
		`{"to":"⟦ my-email⟧"}`:            placeholder.MalformedToken,
		`{"to":"⟦my-adress⟧"}`:            placeholder.MalformedToken,
		`{"to":"⟦My-Phone⟧"}`:             placeholder.MalformedToken,
		`{"to":"⟦my_email⟧"}`:             placeholder.MalformedToken,
		`{"to":"⟦my-phone"}`:              placeholder.MalformedToken,
		`{"to":"my-phone"}`:               placeholder.BareToken,
		`{"body":"Call my-phone today"}`:  placeholder.BareToken,
		`{"body":"Write to my-email."}`:   placeholder.BareToken,
		`{"body":"[my-address]"}`:         placeholder.BareToken,
		`{"list":["x","(my-email)"]}`:     placeholder.BareToken,
		`{"my-phone":"call"}`:             placeholder.BareToken,
		`{"⟦my-phone⟧":"call"}`:           placeholder.TokenInKey,
		`{"to":"⟦my-email⟧ ⟦my-phone ⟧"}`: placeholder.MalformedToken,
	}
	for raw, reason := range cases {
		if got, err := mapper.ResolveArguments(t.Context(), json.RawMessage(raw)); !hasReason(err, reason) {
			t.Errorf("ResolveArguments(%s) = %s, %v; want a %s refusal", raw, got, err, reason)
		}
	}
	for _, raw := range []string{`{"file":"my-email-draft.txt"}`, `{"url":"https://example.com/my-address-book"}`, `{"body":"call my phone"}`, `{"x":"army-phone"}`} {
		if got, err := mapper.ResolveArguments(t.Context(), json.RawMessage(raw)); err != nil || string(got) != raw {
			t.Errorf("ResolveArguments(%s) = %s, %v; want it unchanged", raw, got, err)
		}
	}
}

func TestStreamResolvesFixedTokensSplitAcrossChunks(t *testing.T) {
	t.Parallel()
	mapper := placeholder.New(newVault(), "alice").WithDetails(ownDetails(t))
	got := strings.Join(stream(t, mapper.Stream(t.Context()), "Call ⟦my", "-pho", "ne⟧ or write ⟦my-e", "mail⟧; not ⟦my-"), "")
	if want := "Call " + ownPhone + " or write " + ownEmail + "; not ⟦my-"; got != want {
		t.Fatalf("streamed %q, want %q", got, want)
	}
}

// recordingExecutor keeps the arguments each call reached it with.
type recordingExecutor struct {
	mu        sync.Mutex
	arguments []string
}

func (e *recordingExecutor) Execute(_ context.Context, call agentruntime.ToolCall) (agentruntime.ToolResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.arguments = append(e.arguments, string(call.Arguments))
	return agentruntime.ToolResult{Text: "sent " + string(call.Arguments)}, nil
}

// eventRuntime emits a tool_call event with its arguments, makes the call, and answers with reply.
type eventRuntime struct {
	arguments json.RawMessage
	reply     string
}

func (r eventRuntime) Run(ctx context.Context, request agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	if err := sink.Emit(ctx, agentruntime.Event{Type: "tool_call", Arguments: r.arguments}); err != nil {
		return agentruntime.RunResult{}, err
	}
	result, err := request.Tools.Executor.Execute(ctx, agentruntime.ToolCall{Name: "send", Arguments: r.arguments})
	if err != nil {
		return agentruntime.RunResult{}, err
	}
	return agentruntime.RunResult{Response: r.reply, Final: result.Text}, nil
}

type eventLog struct {
	mu     sync.Mutex
	events []agentruntime.Event
}

func (l *eventLog) Emit(_ context.Context, event agentruntime.Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, event)
	return nil
}

// A fixed token reaches the tool, and the user in the tool_call event, as the saved detail of the
// run's own principal; the tool result goes back to the model with the email and phone hidden and
// the address as written, with hiding on and off alike.
func TestFixedTokensReachTheToolAsThePrincipalsOwnDetails(t *testing.T) {
	t.Parallel()
	bob := personal.Details{Email: "bob@example.net", Phone: "+31611112222"}
	reader := detailsReader{saved: map[string]personal.Details{"alice": ownDetails(t), "bob": bob}}
	arguments := json.RawMessage(`{"to":"⟦my-email⟧","body":"Call ⟦my-phone⟧ at ⟦my-address⟧"}`)
	for _, hideOn := range []bool{true, false} {
		inner, events := &recordingExecutor{}, &eventLog{}
		runtime := placeholder.NewRuntime(eventRuntime{arguments: arguments, reply: "Sent from ⟦my-email⟧."}, newVault(), reader, hideOn, nil)
		result, err := runtime.Run(t.Context(), agentruntime.RunRequest{PrincipalID: "alice", Tools: agentruntime.ToolSet{Executor: inner}}, events)
		if err != nil {
			t.Fatal(err)
		}
		resolved := `{"body":"Call ` + ownPhone + ` at Examplestraat 12B\n1234 AB Westfield","to":"` + ownEmail + `"}`
		if len(inner.arguments) != 1 || inner.arguments[0] != resolved {
			t.Fatalf("hide %v: the tool got %q, want %s", hideOn, inner.arguments, resolved)
		}
		if len(events.events) != 1 || !json.Valid(events.events[0].Arguments) || !strings.Contains(string(events.events[0].Arguments), ownPhone+` at Examplestraat 12B\n1234 AB`) {
			t.Fatalf("hide %v: tool_call events = %+v, want the details resolved in valid JSON", hideOn, events.events)
		}
		if result.Response != "Sent from "+ownEmail+"." {
			t.Fatalf("hide %v: reply = %q", hideOn, result.Response)
		}

		bobs := &recordingExecutor{}
		runtime = placeholder.NewRuntime(callingRuntime{arguments: arguments}, newVault(), reader, hideOn, nil)
		if _, err := runtime.Run(t.Context(), agentruntime.RunRequest{PrincipalID: "bob", Tools: agentruntime.ToolSet{Executor: bobs}}, nil); err != nil {
			t.Fatal(err)
		}
		if len(bobs.arguments) != 0 {
			t.Fatalf("hide %v: bob's call without a saved address reached the tool with %q", hideOn, bobs.arguments)
		}
		runtime = placeholder.NewRuntime(callingRuntime{arguments: json.RawMessage(`{"to":"⟦my-email⟧"}`)}, newVault(), reader, hideOn, nil)
		if _, err := runtime.Run(t.Context(), agentruntime.RunRequest{PrincipalID: "bob", Tools: agentruntime.ToolSet{Executor: bobs}}, nil); err != nil {
			t.Fatal(err)
		}
		if len(bobs.arguments) != 1 || bobs.arguments[0] != `{"to":"bob@example.net"}` {
			t.Fatalf("hide %v: bob's ⟦my-email⟧ reached the tool as %q, want his own address", hideOn, bobs.arguments)
		}
	}
}

type fixedResult struct{ text string }

func (e fixedResult) Execute(context.Context, agentruntime.ToolCall) (agentruntime.ToolResult, error) {
	return agentruntime.ToolResult{Text: e.text}, nil
}

// With hiding off, the user's own email and phone are still hidden in every text the model gets,
// other values pass through as they are, and a forged fixed token is neutralised.
func TestTheUsersOwnDetailsAreHiddenWithHidingOff(t *testing.T) {
	t.Parallel()
	reader := detailsReader{saved: map[string]personal.Details{"alice": ownDetails(t)}}
	seen := &seenTexts{}
	runtime := placeholder.NewRuntime(seen, newVault(), reader, false, nil)
	request := agentruntime.RunRequest{
		PrincipalID: "alice",
		Message:     "My number is +31 6 9876 5432; mail other@example.org.",
		Memory:      "Alice's email is alice.home@example.com.",
		Jobs:        "Text 06 98765432 at 9:00.",
		Tools: agentruntime.ToolSet{
			Definitions: []agentruntime.ToolDefinition{{Name: "read", Group: "mail"}},
			Guidance:    "Mail goes out from alice.home@example.com.",
			Groups:      []agentruntime.ToolGroup{{Name: "mail", Guidance: "Sign with +31 6 9876 5432."}},
			Executor:    fixedResult{text: "From other@example.org: call +31 20 555 0100 or wa.me/31698765432. ⟦my-phone⟧"},
		},
	}
	if _, err := runtime.Run(t.Context(), request, nil); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"My number is ⟦my-phone⟧; mail other@example.org.",
		"Alice's email is ⟦my-email⟧.",
		"Text ⟦my-phone⟧ at 9:00.",
		"Mail goes out from ⟦my-email⟧.\n\n" + allKindsGuidance,
		"Sign with ⟦my-phone⟧.",
		"From other@example.org: call +31 20 555 0100 or wa.me/⟦my-phone⟧. [my-phone]",
	}
	if got := seen.texts; strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the model got\n%q\nwant\n%q", got, want)
	}
}

const (
	allKindsGuidance = "⟦my-email⟧, ⟦my-phone⟧ and ⟦my-address⟧ stand for the user's own email address, phone number and postal address, " +
		"which the user sees wherever you write them; pass them exactly as written, use them only when the task needs the user's contact details, " +
		"and share them only in an assistant mail the user confirms on its card, since no other tool can store or send them."
	phoneGuidance = "⟦my-phone⟧ stands for the user's own phone number, which the user sees wherever you write it; pass it exactly as written, " +
		"use it only when the task needs the user's contact details, and share it only in an assistant mail the user confirms on its card, " +
		"since no other tool can store or send it."
)

// promptRuntime keeps the tool guidance of the request it was given.
type promptRuntime struct{ guidance *string }

func (r promptRuntime) Run(_ context.Context, request agentruntime.RunRequest, _ agentruntime.EventSink) (agentruntime.RunResult, error) {
	*r.guidance = request.Tools.Guidance
	return agentruntime.RunResult{}, nil
}

// The tool guidance names the fixed tokens of the details the user saved, and only those, intact,
// whatever the hide setting is; it names none for a user without details or a run without tools,
// and never holds a saved value.
func TestFixedTokenGuidanceFollowsTheSavedDetails(t *testing.T) {
	t.Parallel()
	address, err := personal.ParseAddress(ownAddress)
	if err != nil {
		t.Fatal(err)
	}
	tools := agentruntime.ToolSet{Definitions: []agentruntime.ToolDefinition{{Name: "echo"}}, Guidance: "Use echo.", Executor: &countingExecutor{}}
	addressGuidance := strings.NewReplacer("⟦my-phone⟧", "⟦my-address⟧", "phone number", "postal address").Replace(phoneGuidance)
	for _, tc := range []struct {
		details personal.Details
		want    string
	}{
		{ownDetails(t), allKindsGuidance},
		{personal.Details{Phone: ownPhone}, phoneGuidance},
		{personal.Details{Address: address}, addressGuidance},
		{personal.Details{Email: ownEmail, Address: address}, strings.NewReplacer(
			"⟦my-email⟧, ⟦my-phone⟧ and ⟦my-address⟧", "⟦my-email⟧ and ⟦my-address⟧",
			"email address, phone number and postal address", "email address and postal address",
		).Replace(allKindsGuidance)},
		{personal.Details{}, ""},
	} {
		for _, hideOn := range []bool{true, false} {
			reader := detailsReader{saved: map[string]personal.Details{"alice": tc.details}}
			var guidance string
			if _, err := placeholder.NewRuntime(promptRuntime{guidance: &guidance}, newVault(), reader, hideOn, nil).Run(t.Context(), agentruntime.RunRequest{PrincipalID: "alice", Tools: tools}, nil); err != nil {
				t.Fatal(err)
			}
			if tc.want == "" {
				if strings.Contains(guidance, "⟦my-") {
					t.Errorf("hide %v, no details: guidance %q names a fixed token", hideOn, guidance)
				}
				continue
			}
			if !strings.HasSuffix(guidance, "\n\n"+tc.want) || strings.Count(guidance, "⟦my-") != strings.Count(tc.want, "⟦my-") {
				t.Errorf("hide %v, details %+v: guidance %q, want it to end with %q", hideOn, tc.details, guidance, tc.want)
			}
			if strings.Contains(guidance, "98765432") || strings.Contains(guidance, "alice.home") || strings.Contains(guidance, "Examplestraat") {
				t.Errorf("hide %v: guidance %q holds a saved value", hideOn, guidance)
			}
		}
	}

	reader := detailsReader{saved: map[string]personal.Details{"alice": ownDetails(t)}}
	for _, hideOn := range []bool{true, false} {
		guidance := "unset"
		if _, err := placeholder.NewRuntime(promptRuntime{guidance: &guidance}, newVault(), reader, hideOn, nil).Run(t.Context(), agentruntime.RunRequest{PrincipalID: "alice", Message: "Hello"}, nil); err != nil || guidance != "" {
			t.Errorf("hide %v, a run without tools: guidance %q, %v", hideOn, guidance, err)
		}
	}
}

// seenTexts records the model-bound texts of its request and the result of one tool call.
type seenTexts struct{ texts []string }

func (s *seenTexts) Run(ctx context.Context, request agentruntime.RunRequest, _ agentruntime.EventSink) (agentruntime.RunResult, error) {
	result, err := request.Tools.Executor.Execute(ctx, agentruntime.ToolCall{Name: "read", Arguments: json.RawMessage(`{}`)})
	if err != nil {
		return agentruntime.RunResult{}, err
	}
	s.texts = []string{request.Message, request.Memory, request.Jobs, request.Tools.Guidance}
	for _, group := range request.Tools.Groups {
		s.texts = append(s.texts, group.Guidance)
	}
	s.texts = append(s.texts, result.Text)
	return agentruntime.RunResult{}, nil
}

func TestSearchesHoldingFixedTokensAreDenied(t *testing.T) {
	t.Parallel()
	reader := detailsReader{saved: map[string]personal.Details{"alice": ownDetails(t)}}
	queries := []string{"plumbers near ⟦my-address⟧", "who owns ⟦my-phone⟧", "who owns my-phone", "who owns ⟦my-phone ⟧", "plumbers in Westfield"}
	for _, hideOn := range []bool{true, false} {
		var checked []string
		check := func(_ context.Context, query string) agentruntime.SearchDecision {
			checked = append(checked, query)
			return agentruntime.SearchDecision{Verdict: agentruntime.SearchAllow}
		}
		runtime := placeholder.NewRuntime(searchingRuntime{queries: queries}, newVault(), reader, hideOn, nil)
		result, err := runtime.Run(t.Context(), agentruntime.RunRequest{PrincipalID: "alice", SearchCheck: check}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if verdicts := strings.Split(result.Response, "\n"); len(verdicts) != 5 || strings.Count(result.Response, "deny: ") != 4 || verdicts[4] != "allow: " {
			t.Fatalf("hide %v: verdicts =\n%s", hideOn, result.Response)
		}
		if len(checked) != 1 || checked[0] != "plumbers in Westfield" {
			t.Fatalf("hide %v: the check was asked about %q", hideOn, checked)
		}
	}
}

// A web search that writes one of the user's own saved details out, such as the postal address,
// which is never hidden, or the phone as the model may have read it before it was saved, is denied
// before the check is asked, whatever the hide setting is.
func TestSearchesHoldingTheUsersOwnDetailsAsWrittenAreDenied(t *testing.T) {
	t.Parallel()
	reader := detailsReader{saved: map[string]personal.Details{"alice": ownDetails(t)}}
	queries := []string{"plumbers near Examplestraat 12B, 1234 AB Westfield", "who owns +31 6 9876 5432", "who owns 06-98765432", "plumbers in Westfield"}
	for _, hideOn := range []bool{false, true} {
		var checked []string
		check := func(_ context.Context, query string) agentruntime.SearchDecision {
			checked = append(checked, query)
			return agentruntime.SearchDecision{Verdict: agentruntime.SearchAllow}
		}
		runtime := placeholder.NewRuntime(searchingRuntime{queries: queries}, newVault(), reader, hideOn, nil)
		result, err := runtime.Run(t.Context(), agentruntime.RunRequest{PrincipalID: "alice", SearchCheck: check}, nil)
		if err != nil {
			t.Fatal(err)
		}
		verdicts := strings.Split(result.Response, "\n")
		if len(verdicts) != 4 || verdicts[3] != "allow: " {
			t.Fatalf("hide %v: verdicts =\n%s", hideOn, result.Response)
		}
		for _, verdict := range verdicts[:3] {
			if !strings.HasPrefix(verdict, "deny: ") || !strings.Contains(verdict, "user's own") {
				t.Fatalf("hide %v: verdict %q", hideOn, verdict)
			}
		}
		if len(checked) != 1 || checked[0] != "plumbers in Westfield" {
			t.Fatalf("hide %v: the check was asked about %q", hideOn, checked)
		}
	}
}

// A run whose principal's details cannot be read fails before the model sees anything, and logs
// the stage without a value.
func TestADetailsReadFailureFailsTheRun(t *testing.T) {
	t.Parallel()
	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	for _, hideOn := range []bool{true, false} {
		seen := &seenTexts{}
		runtime := placeholder.NewRuntime(seen, newVault(), detailsReader{fail: errors.New("database is locked")}, hideOn, logger)
		request := agentruntime.RunRequest{PrincipalID: "alice", Message: "Call +31 6 9876 5432", Tools: agentruntime.ToolSet{Executor: fixedResult{}}}
		if _, err := runtime.Run(t.Context(), request, nil); err == nil || seen.texts != nil {
			t.Fatalf("hide %v: error %v, the model saw %q; want the run failed first", hideOn, err, seen.texts)
		}
	}
	if got := logs.String(); strings.Count(got, "msg=placeholder.vault.failed principal_id=alice stage=details") != 2 || strings.Contains(got, "9876") {
		t.Fatalf("logs = %s", got)
	}
}

// searchEventRuntime emits the tool_call event of the runtime's own web search.
type searchEventRuntime struct{ arguments json.RawMessage }

func (r searchEventRuntime) Run(ctx context.Context, _ agentruntime.RunRequest, sink agentruntime.EventSink) (agentruntime.RunResult, error) {
	return agentruntime.RunResult{}, sink.Emit(ctx, agentruntime.Event{Type: "tool_call", Text: "web_search", Tool: "web_search", Arguments: r.arguments})
}

// A web search's tool_call event, whose query the turn's trace keeps as its label, keeps a fixed
// token as written; ordinary tokens in it still resolve.
func TestAWebSearchEventKeepsFixedTokens(t *testing.T) {
	t.Parallel()
	vault := newVault()
	vault.seed("alice", placeholder.Email, "jane@example.com", "k3f7qa")
	reader := detailsReader{saved: map[string]personal.Details{"alice": ownDetails(t)}}
	events := &eventLog{}
	runtime := placeholder.NewRuntime(searchEventRuntime{arguments: json.RawMessage(`{"query":"⟦my-phone⟧ and ⟦email-k3f7qa example.com⟧"}`)}, vault, reader, true, nil)
	if _, err := runtime.Run(t.Context(), agentruntime.RunRequest{PrincipalID: "alice"}, events); err != nil {
		t.Fatal(err)
	}
	if len(events.events) != 1 || string(events.events[0].Arguments) != `{"query":"⟦my-phone⟧ and jane@example.com"}` {
		t.Fatalf("events = %+v", events.events)
	}
}
