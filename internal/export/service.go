package export

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/approval"
	"github.com/vladar107/home-ai-assistant/internal/delivery"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

const (
	RestoreTool     = "export_restore"
	RestoreLifetime = 15 * time.Minute

	fileLayout = "2006-01-02"
)

var (
	RestoreHeading = locale.T("Restore from your export", "Восстановление из твоего экспорта")
)

var (
	refusedNewer      = locale.T("made by a newer version of the assistant", "создан более новой версией ассистента")
	refusedUnknown    = locale.T("not known to this version of the assistant", "неизвестен этой версии ассистента")
	skipUnknownTable  = locale.N("%d records of %[2]s", "%d records of %[2]s", "%d запись из %[2]s", "%d записи из %[2]s", "%d записей из %[2]s")
	skipNoSuchRecords = locale.T("this version keeps no such records", "эта версия не хранит таких записей")
	skipRecordOf      = locale.T("a record of %s", "запись раздела %s")
	skipUnknownField  = locale.T("it holds a field this version does not know", "в ней есть поле, которого эта версия не знает")
)

type Files interface {
	SendFile(ctx context.Context, principalID string, file delivery.File) error
}

type Offers interface {
	Offer(ctx context.Context, principalID string, chatID, threadID int64, heading string, lifetime time.Duration, proposals []approval.Proposal) ([]approval.Record, error)
}

type Config struct {
	KeyPath  string
	Location *time.Location
	Now      func() time.Time
	Lifetime time.Duration
}

type Service struct {
	cfg       Config
	store     Store
	files     Files
	offers    Offers
	logger    *slog.Logger
	exporters []Exporter
	guards    map[string]func(ctx context.Context, principalID string, ids []string, store func() error) error

	mu   sync.Mutex
	key  []byte
	held map[string]heldFile
	// restoring serializes restores, so two confirmations never plan against each other's writes.
	restoring sync.Mutex
}

type heldFile struct {
	digest    string
	data      []byte
	additions string
	expires   time.Time
}

var (
	_ approval.Executor = (*Service)(nil)
)

func NewService(cfg Config, store Store, files Files, offers Offers, logger *slog.Logger) (*Service, error) {
	switch {
	case cfg.KeyPath == "":
		return nil, errors.New("export key path is required")
	case store == nil || files == nil || offers == nil:
		return nil, errors.New("export store, files, and offers are required")
	case logger == nil:
		return nil, errors.New("export logger is required")
	}
	if cfg.Location == nil {
		cfg.Location = time.UTC
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Lifetime <= 0 {
		cfg.Lifetime = RestoreLifetime
	}
	return &Service{
		cfg: cfg, store: store, files: files, offers: offers, logger: logger, held: make(map[string]heldFile),
		guards: make(map[string]func(context.Context, string, []string, func() error) error),
	}, nil
}

// Sections restore in the order they are registered, so register a section after every section
// whose records it refers to.
func (s *Service) Register(exporter Exporter) error {
	if exporter == nil {
		return errors.New("export section is nil")
	}
	section := exporter.Section()
	if section.Name == "" || section.Label == "" || section.Version < 1 || len(section.Tables) == 0 {
		return fmt.Errorf("export section %q is incomplete", section.Name)
	}
	if !entryName.MatchString(section.Name+".json") || section.Name+".json" == manifestName {
		return fmt.Errorf("export section %q has no valid name", section.Name)
	}
	for _, registered := range s.exporters {
		if registered.Section().Name == section.Name {
			return fmt.Errorf("export section %q is registered twice", section.Name)
		}
		for _, table := range registered.Section().Tables {
			for _, added := range section.Tables {
				if table.Name == added.Name {
					return fmt.Errorf("table %s is exported by two sections", table.Name)
				}
			}
		}
	}
	s.exporters = append(s.exporters, exporter)
	return nil
}

func (s *Service) Sections() []Section {
	sections := make([]Section, 0, len(s.exporters))
	for _, exporter := range s.exporters {
		sections = append(sections, exporter.Section())
	}
	return sections
}

func (s *Service) loadKey(create bool) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.key != nil {
		return s.key, nil
	}
	key, err := loadKey(s.cfg.KeyPath, create)
	if err != nil {
		return nil, err
	}
	s.key = key
	return key, nil
}

type File struct {
	Name string
	Data []byte
}

func (s *Service) Export(ctx context.Context, principalID string) (File, error) {
	key, err := s.loadKey(true)
	if err != nil {
		return File{}, err
	}
	at := s.cfg.Now()
	sections := make([]sectionFile, 0, len(s.exporters))
	for _, exporter := range s.exporters {
		section := exporter.Section()
		tables := make(Tables, len(section.Tables))
		for _, table := range section.Tables {
			rows, err := s.store.ExportRows(ctx, table.Name, principalID, table.Omit)
			if err != nil {
				return File{}, fmt.Errorf("export %s: %w", table.Name, err)
			}
			kept := make([]Row, 0, len(rows))
			for _, row := range rows {
				if exporter.Keep(table.Name, row) {
					kept = append(kept, row)
				}
			}
			tables[table.Name] = kept
		}
		sections = append(sections, sectionFile{Section: section.Name, Version: section.Version, Tables: tables})
	}
	data, err := writeArchive(key, principalID, at, sections)
	if err != nil {
		return File{}, err
	}
	s.logger.InfoContext(ctx, "export.created", "principal_id", principalID, "sections", len(sections), "size_bytes", len(data))
	return File{Name: "home-assistant-export-" + at.In(s.cfg.Location).Format(fileLayout) + ".zip", Data: data}, nil
}

func (s *Service) SendExport(ctx context.Context, principalID string) error {
	file, err := s.Export(ctx, principalID)
	if err != nil {
		return err
	}
	return s.files.SendFile(ctx, principalID, delivery.File{Name: file.Name, Size: int64(len(file.Data)), Body: io.NopCloser(bytes.NewReader(file.Data))})
}

func (s *Service) open(principalID string, data []byte) (*archive, []byte, error) {
	key, err := s.loadKey(false)
	if errors.Is(err, errNoKey) {
		// Without a key nothing here was ever exported, so the file cannot be from here; the limits
		// are still checked first, as for any other file, and no signature verifies without a key.
		_, err := readArchive(data, nil, principalID)
		return nil, nil, err
	}
	if err != nil {
		return nil, nil, err
	}
	a, err := readArchive(data, key, principalID)
	return a, key, err
}

// Keyed with the export key, so restoring the same file again finds the ID, and nobody without the
// key can tell which ID it will be.
func derive(key []byte, principalID string) func(table, id string, attempt int) string {
	return func(table, id string, attempt int) string {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte("export-id\x00" + principalID + "\x00" + table + "\x00" + id + "\x00" + strconv.Itoa(attempt)))
		length := min(max(len(id), 8), 64)
		return hex.EncodeToString(mac.Sum(nil))[:length]
	}
}

type Report struct {
	ExportedAt time.Time
	Sections   []SectionResult
}

func (r Report) Additions() int {
	total := 0
	for _, section := range r.Sections {
		if section.Refused == "" && !section.Failed {
			total += len(section.Added)
		}
	}
	return total
}

// Each section restores in its own transaction right after it is planned, so the sections after a
// failed one see its records as missing and nothing refers to them dangling.
func (s *Service) run(ctx context.Context, principalID string, a *archive, key []byte, apply bool) (Report, error) {
	report := Report{ExportedAt: a.manifest.ExportedAt}
	known := map[string]map[string]string{}
	derive := derive(key, principalID)
	now := s.cfg.Now()
	seen := map[string]bool{}
	for _, exporter := range s.exporters {
		section := exporter.Section()
		file, found := a.sections[section.Name]
		if !found {
			continue
		}
		seen[section.Name] = true
		if file.Version > section.Version {
			report.Sections = append(report.Sections, SectionResult{Section: section.Name, Label: section.Label, Refused: refusedNewer.Format(ctx)})
			continue
		}
		planning := newPlanning(principalID, now, s.store, known, derive, section, apply)
		tables, err := s.readable(ctx, planning, section, file.Tables)
		if err == nil {
			err = exporter.Plan(ctx, planning, file.Version, tables)
		}
		if err != nil {
			if !apply {
				return Report{}, fmt.Errorf("plan restoring %s: %w", section.Name, err)
			}
			s.logger.WarnContext(ctx, "export.restore.section_failed", "principal_id", principalID, "section", section.Name, "stage", "plan", "error", err)
			report.Sections = append(report.Sections, SectionResult{Section: section.Name, Label: section.Label, Failed: true})
			continue
		}
		result := planning.result
		if apply && len(planning.writes) > 0 {
			if err := s.write(ctx, principalID, planning); err != nil {
				s.logger.WarnContext(ctx, "export.restore.section_failed", "principal_id", principalID, "section", section.Name, "stage", "write", "error", err)
				result.Failed = true
			} else if restorer, ok := exporter.(Restorer); ok {
				restorer.Restored(ctx, principalID)
			}
		}
		merge(known, planning.present)
		merge(known, planning.dropped)
		if !result.Failed {
			merge(known, planning.added)
		}
		report.Sections = append(report.Sections, result)
	}
	for _, name := range a.sectionNames() {
		if !seen[name] {
			report.Sections = append(report.Sections, SectionResult{Section: name, Label: name, Refused: refusedUnknown.Format(ctx)})
		}
	}
	return report, nil
}

// Unreadable records are skipped one by one, so one of them never fails the whole section.
func (s *Service) readable(ctx context.Context, plan *Planning, section Section, tables Tables) (Tables, error) {
	result := make(Tables, len(tables))
	for table, rows := range tables {
		if !slices.ContainsFunc(section.Tables, func(known Table) bool { return known.Name == table }) {
			plan.Skip(skipUnknownTable.Format(ctx, len(rows), table), skipNoSuchRecords.Format(ctx))
			continue
		}
		columns, err := s.store.Columns(ctx, table)
		if err != nil {
			return nil, err
		}
		kept := make([]Row, 0, len(rows))
		for _, row := range rows {
			fits := true
			for column, value := range row {
				switch value.(type) {
				case nil, string, json.Number, int64, float64:
				default:
					fits = false
				}
				if !slices.Contains(columns, column) {
					fits = false
				}
			}
			if !fits {
				plan.Skip(skipRecordOf.Format(ctx, labelNamed(ctx, section.Name, section.Label)), skipUnknownField.Format(ctx))
				continue
			}
			kept = append(kept, row)
		}
		result[table] = kept
	}
	return result, nil
}

func (s *Service) write(ctx context.Context, principalID string, plan *Planning) error {
	store := func() error { return s.store.RestoreRows(ctx, principalID, plan.writes, plan.limits) }
	kinds := make([]string, 0, len(plan.guards))
	for kind := range plan.guards {
		kinds = append(kinds, kind)
	}
	slices.Sort(kinds)
	for _, kind := range kinds {
		guard, found := s.guards[kind]
		if !found {
			continue
		}
		ids, inner := plan.guards[kind], store
		store = func() error { return guard(ctx, principalID, ids, inner) }
	}
	return store()
}

// guard must run store while the records cannot be deleted, and fail without running it when one is
// gone.
func (s *Service) SetGuard(kind string, guard func(ctx context.Context, principalID string, ids []string, store func() error) error) {
	s.guards[kind] = guard
}

func merge(into, from map[string]map[string]string) {
	for kind, refs := range from {
		if into[kind] == nil {
			into[kind] = map[string]string{}
		}
		for old, id := range refs {
			into[kind][old] = id
		}
	}
}

type Preview struct {
	// These must be sent as plain text.
	Pages     []string
	Summary   string
	Additions int
	digest    string
	additions string
	data      []byte
}

func (s *Service) PreviewRestore(ctx context.Context, principalID string, data []byte) (Preview, error) {
	a, key, err := s.open(principalID, data)
	if err != nil {
		var refusal *Refusal
		if errors.As(err, &refusal) {
			s.logger.InfoContext(ctx, "export.restore.refused", "principal_id", principalID, "reason", refusal.Reason)
		}
		return Preview{}, err
	}
	s.restoring.Lock()
	report, err := s.run(ctx, principalID, a, key, false)
	s.restoring.Unlock()
	if err != nil {
		return Preview{}, err
	}
	s.logger.InfoContext(ctx, "export.restore.previewed", "principal_id", principalID, "additions", report.Additions())
	return Preview{
		Pages: pages(s.previewText(ctx, report)), Summary: s.summaryText(s.inUserLanguage(ctx, principalID), report), Additions: report.Additions(),
		digest: digest(data), additions: report.fingerprint(), data: data,
	}, nil
}

// A confirmation compares this to tell that the file still adds what the user was shown.
func (r Report) fingerprint() string {
	hash := sha256.New()
	for _, section := range r.Sections {
		if section.Refused != "" || section.Failed {
			continue
		}
		for _, added := range section.Added {
			fmt.Fprintf(hash, "%q %q %q\n", section.Section, added.Title, added.Text)
		}
	}
	return hex.EncodeToString(hash.Sum(nil))
}

type restoreArguments struct {
	Digest string `json:"digest"`
}

// The file is held in memory only, one per principal, until its confirmation can no longer come.
func (s *Service) OfferRestore(ctx context.Context, principalID string, chatID, threadID int64, preview Preview) error {
	if preview.Additions == 0 || preview.digest == "" {
		return errors.New("the preview adds nothing to confirm")
	}
	arguments, err := json.Marshal(restoreArguments{Digest: preview.digest})
	if err != nil {
		return err
	}
	held := heldFile{digest: preview.digest, data: preview.data, additions: preview.additions, expires: s.cfg.Now().Add(s.cfg.Lifetime + time.Minute)}
	s.mu.Lock()
	s.held[principalID] = held
	s.mu.Unlock()
	time.AfterFunc(s.cfg.Lifetime+time.Minute, func() { s.release(principalID, held.digest) })
	records, err := s.offers.Offer(ctx, principalID, chatID, threadID, RestoreHeading.Format(s.inUserLanguage(ctx, principalID)), s.cfg.Lifetime, []approval.Proposal{{
		Tool: RestoreTool, Arguments: arguments, Summary: preview.Summary,
		Intent: approval.Intent{Verb: "restore", TargetKind: "export"},
	}})
	if records == nil {
		s.release(principalID, held.digest)
		return err
	}
	if err != nil {
		// The confirmation is stored, and the approval sweep sends it until it expires.
		s.logger.WarnContext(ctx, "export.restore.offer_undelivered", "principal_id", principalID, "error", err)
	}
	return nil
}

// An offer without a request cannot take the language from the update.
func (s *Service) inUserLanguage(ctx context.Context, principalID string) context.Context {
	withLanguage, err := locale.ForPrincipal(ctx, s.store, principalID)
	if err != nil {
		s.logger.WarnContext(ctx, "export.restore.language_unread", "principal_id", principalID, "error", err)
	}
	return withLanguage
}

func (s *Service) release(principalID, digest string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, found := s.held[principalID]; found && held.digest == digest {
		delete(s.held, principalID)
	}
}

func (s *Service) ActionTools() []string { return []string{RestoreTool} }

// The file is kept in memory only, so a restart forgets it and the user sends it again. One that
// would no longer add exactly what the preview showed is not restored.
func (s *Service) ExecuteApproved(ctx context.Context, record approval.Record) (approval.Outcome, error) {
	if record.Tool != RestoreTool {
		return approval.Outcome{}, &approval.ActionError{Reason: "unavailable", Text: "That action is no longer available."}
	}
	var arguments restoreArguments
	if err := json.Unmarshal(record.Arguments, &arguments); err != nil || arguments.Digest == "" {
		return approval.Outcome{}, &approval.ActionError{Reason: "malformed", Text: "The confirmed restore could not be read; nothing was restored."}
	}
	s.mu.Lock()
	held, found := s.held[record.PrincipalID]
	s.mu.Unlock()
	if !found || held.digest != arguments.Digest || !s.cfg.Now().Before(held.expires) {
		return approval.Outcome{}, &approval.ActionError{Reason: "gone", Text: RestoreGoneText.In(locale.English), UserText: RestoreGoneText.Format(ctx)}
	}
	s.release(record.PrincipalID, held.digest)
	report, err := s.restore(ctx, record.PrincipalID, held.data, held.additions)
	if err != nil {
		var refusal *Refusal
		if errors.As(err, &refusal) {
			return approval.Outcome{}, &approval.ActionError{Reason: refusal.Reason, Text: refusal.Text, UserText: refusal.Message.Format(ctx)}
		}
		return approval.Outcome{}, err
	}
	return approval.Outcome{Text: restoredText(locale.With(ctx, locale.English), report), UserText: restoredText(ctx, report)}, nil
}

var RestoreGoneText = locale.T("I no longer hold that file, so nothing was restored; send it again with /restore.", "Этого файла у меня больше нет, поэтому ничего не восстановлено; отправь его снова с /restore.")

var ErrChanged = newRefusal("changed", locale.T("What this file would add changed since you saw the preview, so nothing was restored; send it again with /restore to see what it adds now.", "То, что добавит этот файл, изменилось с момента предпросмотра, поэтому ничего не восстановлено; отправь его снова с /restore, чтобы увидеть, что он добавит теперь."))

func (s *Service) Restore(ctx context.Context, principalID string, data []byte) (Report, error) {
	return s.restore(ctx, principalID, data, "")
}

func (s *Service) restore(ctx context.Context, principalID string, data []byte, additions string) (Report, error) {
	a, key, err := s.open(principalID, data)
	if err != nil {
		return Report{}, err
	}
	s.restoring.Lock()
	defer s.restoring.Unlock()
	if additions != "" {
		planned, err := s.run(ctx, principalID, a, key, false)
		if err != nil {
			return Report{}, err
		}
		if planned.fingerprint() != additions {
			s.logger.InfoContext(ctx, "export.restore.refused", "principal_id", principalID, "reason", ErrChanged.Reason)
			return Report{}, ErrChanged
		}
	}
	report, err := s.run(ctx, principalID, a, key, true)
	if err != nil {
		return Report{}, err
	}
	failed := 0
	for _, section := range report.Sections {
		if section.Failed {
			failed++
		}
	}
	s.logger.InfoContext(ctx, "export.restore.done", "principal_id", principalID, "additions", report.Additions(), "failed_sections", failed)
	return report, nil
}
