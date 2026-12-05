package telegram

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/vladar107/home-ai-assistant/internal/locale"
	"github.com/vladar107/home-ai-assistant/internal/memory"
	"github.com/vladar107/home-ai-assistant/internal/personal"
)

const (
	personalSectionPrefix = "personal"
	personalSetVerb       = "set"
	personalClearVerb     = "clear"

	// personalIntakeLifetime is how long the page waits for a detail after its button is pressed.
	personalIntakeLifetime = 10 * time.Minute

	personalMask = "•••"
)

// personalKindTexts are the words of one detail on the page and in the replies.
type personalKindTexts struct {
	line, unset, set locale.Text
	setButton        locale.Text
	changeButton     locale.Text
	clearButton      locale.Text
	ask              locale.Text
	saved            locale.Text
	cleared          locale.Text
}

// personalKinds is the page's details in the order it shows them.
var personalKinds = []personal.Kind{personal.Email, personal.Phone, personal.Address}

var personalTexts = map[personal.Kind]personalKindTexts{
	personal.Email: {
		line:         locale.T("Email: %s", "Почта: %s"),
		unset:        locale.T("Email: not set", "Почта: не указана"),
		set:          locale.T("Email: set", "Почта: указана"),
		setButton:    locale.T("Set email", "Указать почту"),
		changeButton: locale.T("Change email", "Изменить почту"),
		clearButton:  locale.T("Clear email", "Удалить почту"),
		ask:          locale.T("Send your email address as your next message within %d minutes. I will delete that message right away, and it never reaches the model.", "Пришли свой адрес почты следующим сообщением в течение %d мин. Я сразу удалю это сообщение, и модель его не увидит."),
		saved:        locale.T("Email saved: %s.", "Почта сохранена: %s."),
		cleared:      locale.T("Email removed.", "Почта удалена."),
	},
	personal.Phone: {
		line:         locale.T("Phone: %s", "Телефон: %s"),
		unset:        locale.T("Phone: not set", "Телефон: не указан"),
		set:          locale.T("Phone: set", "Телефон: указан"),
		setButton:    locale.T("Set phone", "Указать телефон"),
		changeButton: locale.T("Change phone", "Изменить телефон"),
		clearButton:  locale.T("Clear phone", "Удалить телефон"),
		ask:          locale.T("Send your phone number with its country code, written as + or 00, as your next message within %d minutes. I will delete that message right away, and it never reaches the model.", "Пришли свой номер телефона с кодом страны, записанным через + или 00, следующим сообщением в течение %d мин. Я сразу удалю это сообщение, и модель его не увидит."),
		saved:        locale.T("Phone number saved: %s.", "Номер телефона сохранён: %s."),
		cleared:      locale.T("Phone number removed.", "Номер телефона удалён."),
	},
	personal.Address: {
		line:         locale.T("Address: %s", "Адрес: %s"),
		unset:        locale.T("Address: not set", "Адрес: не указан"),
		set:          locale.T("Address: set", "Адрес: указан"),
		setButton:    locale.T("Set address", "Указать адрес"),
		changeButton: locale.T("Change address", "Изменить адрес"),
		clearButton:  locale.T("Clear address", "Удалить адрес"),
		ask:          locale.T("Send your postal address as your next message within %d minutes: the street with the house number and the postcode, on one line or several, such as Examplestreet 12B, 1234 AB Town. I will delete that message right away, and it never reaches the model.", "Пришли свой почтовый адрес следующим сообщением в течение %d мин.: улицу с номером дома и почтовый индекс, в одну строку или в несколько, например Examplestreet 12B, 1234 AB Town. Я сразу удалю это сообщение, и модель его не увидит."),
		saved:        locale.T("Address saved: %s.", "Адрес сохранён: %s."),
		cleared:      locale.T("Address removed.", "Адрес удалён."),
	},
}

var (
	personalName       = locale.T("Personal details", "Личные данные")
	personalState      = locale.T("%d of %d saved", "сохранено %d из %d")
	personalLine       = locale.T("Your own email, phone number and postal address. I share them only in a mail you confirm on its card, and your model sees the email and phone only as placeholders. Memory, jobs and other tools cannot store them.", "Твои собственные почта, номер телефона и почтовый адрес. Я передаю их только в письме, которое ты подтверждаешь на его карточке, а твоя модель видит почту и телефон только как заменители. Память, задания и другие инструменты не могут их сохранить.")
	personalRetry      = locale.T("Nothing was saved. Send it again, or send any command to stop.", "Ничего не сохранено. Пришли ещё раз или отправь любую команду, чтобы остановиться.")
	personalFailed     = locale.T("I could not save it. Send it again; I am still waiting for it.", "Не удалось сохранить. Пришли ещё раз; я всё ещё жду.")
	personalSavedPlain = locale.T("Saved. Open Personal details in /settings to see it.", "Сохранено. Посмотреть можно в разделе «Личные данные» в /settings.")
	personalGuard      = locale.T("That was one of your saved personal details on its own, so I deleted it and did not send it to the model. To change it, use Personal details in /settings.", "Это были только твои сохранённые личные данные, поэтому сообщение удалено и модели не отправлено. Чтобы изменить их, открой «Личные данные» в /settings.")
	personalVoice      = locale.T("I am waiting for that detail as a text message, so I deleted the voice message without transcribing it. Send it as text.", "Я жду эти данные текстовым сообщением, поэтому удалил голосовое сообщение, не расшифровывая его. Пришли их текстом.")
	personalInMemory   = locale.T("An entry in /memory holds it too; delete that entry there to keep it out of memory.", "Запись в /memory тоже содержит эти данные; удали её там, чтобы их не было в памяти.")
)

// personalHints name what is wrong with a detail the user sent, by the validation error.
var personalHints = []struct {
	err  error
	hint locale.Text
}{
	{personal.ErrInvalidEmail, locale.T("That is not one plain email address, such as name@example.com.", "Это не один простой адрес почты вроде name@example.com.")},
	{personal.ErrNoCountryCode, locale.T("The phone number needs its country code, written as + or 00, such as +31 6 12345678.", "Номеру телефона нужен код страны, записанный через + или 00, например +31 6 12345678.")},
	{personal.ErrInvalidPhone, locale.T("That is not a phone number.", "Это не номер телефона.")},
	{personal.ErrNoPostcode, locale.T("The address needs a postcode of four digits and two letters, such as 1234 AB.", "В адресе нужен почтовый индекс из четырёх цифр и двух букв, например 1234 AB.")},
	{personal.ErrNoHouseNumber, locale.T("The address needs a street with a house number, such as Examplestreet 12B.", "В адресе нужна улица с номером дома, например Examplestreet 12B.")},
	{personal.ErrAddressTooLong, locale.T("The address is too long.", "Адрес слишком длинный.")},
}

// PersonalDetailsStore keeps a principal's own contact details, and lists their memory entries and
// procedures so the page can warn when one holds a saved detail.
type PersonalDetailsStore interface {
	personal.Reader
	SetPersonalDetail(ctx context.Context, principalID string, kind personal.Kind, text string) error
	ClearPersonalDetail(ctx context.Context, principalID string, kind personal.Kind) error
	ListMemory(ctx context.Context, principalID string) ([]memory.Entry, error)
	ListProcedures(ctx context.Context, principalID string) ([]memory.Procedure, error)
}

// NewPersonalSection is the page where a principal saves and clears their own email, phone number
// and postal address. It takes a detail in the principal's next message after its button is
// pressed, before any model run, and deletes that message.
func NewPersonalSection(store PersonalDetailsStore, logger *slog.Logger, telemetry Telemetry) Section {
	return &personalSection{store: store, logger: logger, telemetry: telemetryOrNoop(telemetry), asked: make(map[string]personalIntake), consumed: make(map[string]personalConsumed)}
}

type personalIntake struct {
	kind  personal.Kind
	until time.Time
}

// personalConsumed is the last message an intake took, by digest, with what it was answered. A
// retried update finds the intake closed, so it is answered the same way again instead of going to
// the model, until a message with other text arrives.
type personalConsumed struct {
	digest [sha256.Size]byte
	result interception
	until  time.Time
}

type personalSection struct {
	store     PersonalDetailsStore
	logger    *slog.Logger
	telemetry Telemetry

	mu       sync.Mutex
	asked    map[string]personalIntake
	consumed map[string]personalConsumed
}

var (
	_ messageInterceptor = (*personalSection)(nil)
	_ intakeSection      = (*personalSection)(nil)
	_ commandEndedIntake = (*personalSection)(nil)
)

func (p *personalSection) prefix() string { return personalSectionPrefix }

func (p *personalSection) helpTopic() string { return "personal_details" }

func (p *personalSection) summary(ctx context.Context, principalID string) (settingsSummary, error) {
	details, err := p.store.PersonalDetails(ctx, principalID)
	if err != nil {
		return settingsSummary{}, err
	}
	saved := 0
	for _, kind := range personalKinds {
		if details.Has(kind) {
			saved++
		}
	}
	return settingsSummary{name: personalName.Format(ctx), state: personalState.Format(ctx, saved, len(personalKinds))}, nil
}

// render shows each detail masked, or only whether it is set when app_help reads the page for the
// model.
func (p *personalSection) render(ctx context.Context, principalID string) (settingsView, error) {
	details, err := p.store.PersonalDetails(ctx, principalID)
	if err != nil {
		return settingsView{}, err
	}
	view := settingsView{lines: []string{personalLine.Format(ctx), ""}}
	for _, kind := range personalKinds {
		texts := personalTexts[kind]
		switch {
		case !details.Has(kind):
			view.lines = append(view.lines, texts.unset.Format(ctx))
			view.rows = append(view.rows, []InlineButton{{Text: texts.setButton.Format(ctx), CallbackData: personalCallback(personalSetVerb, kind)}})
			continue
		case ctx.Value(helpViewKey{}) != nil:
			view.lines = append(view.lines, texts.set.Format(ctx))
		default:
			view.lines = append(view.lines, texts.line.Format(ctx, maskPersonal(details, kind)))
		}
		view.rows = append(view.rows, []InlineButton{
			{Text: texts.changeButton.Format(ctx), CallbackData: personalCallback(personalSetVerb, kind)},
			{Text: texts.clearButton.Format(ctx), CallbackData: personalCallback(personalClearVerb, kind)},
		})
	}
	return view, nil
}

func personalCallback(verb string, kind personal.Kind) string {
	return personalSectionPrefix + ":" + verb + "-" + string(kind)
}

// personalAsk is what a detail's Set button sends.
func personalAsk(kind personal.Kind) func(context.Context) string {
	return func(ctx context.Context) string {
		return personalTexts[kind].ask.Format(ctx, int(personalIntakeLifetime.Minutes()))
	}
}

// maskPersonal shows a saved detail as little as recognises it: the email's first letter and
// domain, the phone's last two digits, and the street's first letter with the postcode's digits.
// A local part shorter than three characters shows none of its letters.
func maskPersonal(details personal.Details, kind personal.Kind) string {
	switch kind {
	case personal.Email:
		local, domain, _ := strings.Cut(details.Email, "@")
		if utf8.RuneCountInString(local) < 3 {
			return personalMask + "@" + domain
		}
		first, _ := utf8.DecodeRuneInString(local)
		return string(first) + personalMask + "@" + domain
	case personal.Phone:
		return personalMask + details.Phone[max(len(details.Phone)-2, 0):]
	case personal.Address:
		first, _ := utf8.DecodeRuneInString(details.Address.Street)
		return string(first) + personalMask + ", " + details.Address.Postcode[:min(4, len(details.Address.Postcode))] + " ••"
	}
	return ""
}

func (p *personalSection) act(ctx context.Context, principalID string, _ int64, action string) (settingsOutcome, error) {
	verb, name, _ := strings.Cut(action, "-")
	kind := personal.Kind(name)
	texts, known := personalTexts[kind]
	if !known {
		return settingsOutcome{}, errUnknownSettingsAction
	}
	logger := p.telemetry.ContextLogger(ctx, p.logger)
	switch verb {
	case personalSetVerb:
		p.mu.Lock()
		p.asked[principalID] = personalIntake{kind: kind, until: time.Now().Add(personalIntakeLifetime)}
		p.mu.Unlock()
		logger.InfoContext(ctx, "personal.intake.started", "principal_id", principalID, "kind", string(kind))
		return settingsOutcome{message: personalAsk(kind)(ctx)}, nil
	case personalClearVerb:
		details, err := p.store.PersonalDetails(ctx, principalID)
		if err != nil {
			return settingsOutcome{}, err
		}
		if !details.Has(kind) {
			return settingsOutcome{}, nil
		}
		if err := p.store.ClearPersonalDetail(ctx, principalID, kind); err != nil {
			return settingsOutcome{}, err
		}
		p.mu.Lock()
		delete(p.consumed, principalID)
		p.mu.Unlock()
		logger.InfoContext(ctx, "personal.detail.cleared", "principal_id", principalID, "kind", string(kind))
		return settingsOutcome{note: texts.cleared.Format(ctx)}, nil
	default:
		return settingsOutcome{}, errUnknownSettingsAction
	}
}

func (p *personalSection) pending(principalID string) (personal.Kind, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	intake, asked := p.asked[principalID]
	if asked && !time.Now().Before(intake.until) {
		delete(p.asked, principalID)
		return "", false
	}
	return intake.kind, asked
}

func (p *personalSection) forget(principalID string) {
	p.mu.Lock()
	delete(p.asked, principalID)
	p.mu.Unlock()
}

func (p *personalSection) awaiting(principalID string) bool {
	_, asked := p.pending(principalID)
	return asked
}

// claims takes any text while the intake waits: a detail has no shape of its own, and a message
// meant as one must never go to the model. The card guard still runs before every intake.
func (p *personalSection) claims(principalID, _ string) bool { return p.awaiting(principalID) }

func (p *personalSection) yield(principalID string) { p.forget(principalID) }

// endOnCommand ends the intake when the principal sends a command, since it keeps waiting after
// invalid input and must not take a message sent after the user moved on. The command is a later
// message, so it ends the replay too.
func (p *personalSection) endOnCommand(principalID string) {
	p.mu.Lock()
	delete(p.asked, principalID)
	delete(p.consumed, principalID)
	p.mu.Unlock()
}

// guard keeps a message that is one saved detail and nothing else out of the model. A failed read
// lets the message go on, where hiding fails the run if the details still cannot be read.
func (p *personalSection) guard(ctx context.Context, principalID, text string) interception {
	details, err := p.store.PersonalDetails(ctx, principalID)
	if err != nil {
		p.telemetry.ContextLogger(ctx, p.logger).WarnContext(ctx, "personal.guard.read_failed", "principal_id", principalID, "error", err)
		return interception{}
	}
	if !holdsOnly(details, text) {
		return interception{}
	}
	return interception{handled: true, remove: true, reply: personalGuard.Format(ctx), reason: "personal_detail_guard"}
}

// holdsOnly reports whether text, without surrounding space, is one saved detail and nothing else.
func holdsOnly(details personal.Details, text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	for _, match := range details.Find(text) {
		if match.Start == 0 && match.End == len(text) {
			return true
		}
	}
	return details.Has(personal.Address) && strings.EqualFold(strings.Join(strings.Fields(text), " "), strings.Join(strings.Fields(details.Address.Text), " "))
}

// refuseVoice deletes a voice message while the intake waits, before it is transcribed: a transcript
// cannot be the detail, and must not reach the model. The intake stays open for the text.
func (p *personalSection) refuseVoice(ctx context.Context, principalID string) (interception, bool) {
	if !p.awaiting(principalID) {
		return interception{}, false
	}
	return interception{handled: true, remove: true, reply: personalVoice.Format(ctx), reason: "personal_detail_voice"}, true
}

// intercept takes the message after a Set button as that detail, deletes it, and stores it when it
// is valid. A retry of a message it took is answered again the same way. The text is never logged.
func (p *personalSection) intercept(ctx context.Context, principalID, text string) (interception, error) {
	replayed, retried := p.replay(principalID, text)
	kind, asked := p.pending(principalID)
	if !asked {
		if retried {
			return replayed, nil
		}
		return p.guard(ctx, principalID, text), nil
	}
	logger := p.telemetry.ContextLogger(ctx, p.logger)
	err := p.store.SetPersonalDetail(ctx, principalID, kind, text)
	// Invalid input keeps the intake waiting, so the corrected detail is taken too; a retry of the
	// same update is refused the same way again.
	if hint, invalid := personalHint(err); invalid {
		return interception{handled: true, remove: true, reply: hint.Format(ctx) + " " + personalRetry.Format(ctx), reason: "personal_detail_invalid"}, nil
	}
	if err != nil {
		logger.WarnContext(ctx, "personal.detail.save_failed", "principal_id", principalID, "kind", string(kind), "error", err)
		return interception{handled: true, remove: true, reply: personalFailed.Format(ctx), reason: "personal_detail_failed"}, nil
	}
	logger.InfoContext(ctx, "personal.detail.saved", "principal_id", principalID, "kind", string(kind))
	saved := interception{handled: true, remove: true, reply: personalSavedPlain.Format(ctx), reason: "personal_detail_saved"}
	details, err := p.store.PersonalDetails(ctx, principalID)
	if err != nil {
		logger.WarnContext(ctx, "personal.detail.read_failed", "principal_id", principalID, "kind", string(kind), "error", err)
		return p.consume(principalID, text, saved), nil
	}
	saved.reply = personalTexts[kind].saved.Format(ctx, maskPersonal(details, kind))
	if p.inMemory(ctx, principalID, details, kind) {
		saved.reply += " " + personalInMemory.Format(ctx)
	}
	return p.consume(principalID, text, saved), nil
}

// consume ends the intake and remembers the message it took with its answer.
func (p *personalSection) consume(principalID, text string, result interception) interception {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.asked, principalID)
	p.consumed[principalID] = personalConsumed{digest: sha256.Sum256([]byte(text)), result: result, until: time.Now().Add(personalIntakeLifetime)}
	return result
}

// replay answers a retry of the message the intake took the way it was answered. Telegram retries
// an update before it hands out the principal's next one, so a message with any other text ends
// the replay.
func (p *personalSection) replay(principalID, text string) (interception, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	consumed, found := p.consumed[principalID]
	if !found {
		return interception{}, false
	}
	if !time.Now().Before(consumed.until) || consumed.digest != sha256.Sum256([]byte(text)) {
		delete(p.consumed, principalID)
		return interception{}, false
	}
	return consumed.result, true
}

func personalHint(err error) (locale.Text, bool) {
	for _, known := range personalHints {
		if errors.Is(err, known.err) {
			return known.hint, true
		}
	}
	return locale.Text{}, false
}

// inMemory reports whether one of the principal's memory entries or procedures holds the saved
// detail in any format; a failed read only leaves the warning out.
func (p *personalSection) inMemory(ctx context.Context, principalID string, details personal.Details, kind personal.Kind) bool {
	logger := p.telemetry.ContextLogger(ctx, p.logger)
	entries, err := p.store.ListMemory(ctx, principalID)
	if err != nil {
		logger.WarnContext(ctx, "personal.memory_check.failed", "principal_id", principalID, "error", err)
		return false
	}
	procedures, err := p.store.ListProcedures(ctx, principalID)
	if err != nil {
		logger.WarnContext(ctx, "personal.memory_check.failed", "principal_id", principalID, "error", err)
		return false
	}
	texts := make([]string, 0, len(entries)+2*len(procedures))
	for _, entry := range entries {
		texts = append(texts, entry.Text)
	}
	for _, procedure := range procedures {
		texts = append(texts, procedure.Title, procedure.Steps)
	}
	return slices.ContainsFunc(texts, func(text string) bool { return slices.Contains(details.KindsIn(text), kind) })
}
