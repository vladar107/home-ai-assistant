package trip

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/vladar107/home-ai-assistant/internal/connectors/gmail"
)

const (
	mailWatchInterval = 15 * time.Minute
	mailWatchOverlap  = 5 * time.Minute
	// mailWatchReach bounds how far back a search goes after a long stop; the regular check reads
	// older mail.
	mailWatchReach = 24 * time.Hour
	// mailWatchTurns is how many model turns arrived mail may start for one trip in mailWatchDay.
	mailWatchTurns = 6
	mailWatchDay   = 24 * time.Hour
	// mailWatchBatch is how many arrived messages one turn reads.
	mailWatchBatch       = 5
	mailWatchSearchLimit = 20
	mailWatchFailures    = 2
	// maximumMailBackOff is the longest wait between searches while no turn answers.
	maximumMailBackOff = 2 * time.Hour
	// mailWatchAfterStart is how long after its start a flight or train is still searched for, so a
	// delayed one is and mail asking how it was is not. A booking has no end, so stays and rentals
	// are searched for until the trip ends.
	mailWatchAfterStart = 24 * time.Hour
	// maximumArrivedRunes bounds the text of one arrived message in the prompt.
	maximumArrivedRunes = 6000
	// minimumWatchedReference is the fewest letters and digits of a reference that is searched for;
	// a shorter one matches unrelated mail.
	minimumWatchedReference = 5
	// maximumWatchQueryRunes keeps each query inside the length SearchMail takes.
	maximumWatchQueryRunes = 450
)

// mailSearch is when a trip's mail was last searched, and how many times in a row since then no
// turn answered for what was found.
type mailSearch struct {
	at     time.Time
	missed int
}

func (s mailSearch) wait() time.Duration {
	return min(mailWatchInterval<<min(s.missed, 4), maximumMailBackOff)
}

// watchDue returns the trip whose mail was searched longest ago, if the wait since is over.
func (u *Updates) watchDue(ctx context.Context, now time.Time) (Trip, bool, error) {
	if u.arrived == nil {
		return Trip{}, false, nil
	}
	eligible, err := u.eligible(ctx, now)
	if err != nil {
		return Trip{}, false, err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	kept := make(map[string]mailSearch, len(eligible))
	var best Trip
	found := false
	for _, item := range eligible {
		last, searched := u.searched[item.ID]
		if searched {
			kept[item.ID] = last
		}
		if searched && now.Sub(last.at) < last.wait() || len(watchTerms(item, now)) == 0 {
			continue
		}
		if !found || last.at.Before(kept[best.ID].at) {
			best, found = item, true
		}
	}
	if found {
		kept[best.ID] = mailSearch{at: now, missed: kept[best.ID].missed}
	}
	u.searched = kept
	return best, found, nil
}

// watch searches the owner's mail for new messages that name one of the trip's bookings, without a
// model turn, and runs a check of this trip on the ones that may hold news.
func (u *Updates) watch(ctx context.Context, item Trip, now time.Time) {
	principalID := item.PrincipalID
	fail := func(stage string, err error) {
		if ctx.Err() == nil {
			u.logger.WarnContext(ctx, "trip.mail_watch.failed", "principal_id", principalID, "trip_id", item.ID, "stage", stage, "error", err)
		}
	}
	readable, err := u.access.MailReadable(ctx, principalID)
	if err != nil {
		fail("mail", err)
		return
	}
	if !readable {
		return
	}
	state, _, err := u.log.LoadUpdateState(ctx, principalID, item.ID)
	if err != nil {
		fail("state", err)
		return
	}
	from := state.MailWatchedAt
	if from.IsZero() {
		from = now.Add(-mailWatchInterval)
		// Kept before the search, so one that fails does not move where the next starts.
		if err := u.log.SaveMailWatch(ctx, principalID, item.ID, from, nil); err != nil {
			fail("save", err)
			return
		}
	}
	// Mail the regular check read since is not looked at again.
	from = latest(latest(from, state.MailReadAt), now.Add(-mailWatchReach))
	arrived, err := u.searchArrived(ctx, item, from.Add(-mailWatchOverlap), now)
	if err != nil {
		fail("search", err)
		return
	}
	sent, err := u.log.ListSentUpdates(ctx, principalID, item.ID, knownUpdates)
	if err != nil {
		fail("sent", err)
		return
	}

	watched := make(map[string]*WatchedMail, len(state.WatchedMail))
	turns := make(map[int64]bool)
	for index := range state.WatchedMail {
		entry := &state.WatchedMail[index]
		watched[entry.ID] = entry
		if entry.Turn.After(now.Add(-mailWatchDay)) {
			turns[entry.Turn.UnixNano()] = true
		}
	}
	for _, update := range sent {
		if update.Source != UpdateSourceMail {
			continue
		}
		if entry := watched[update.Reference]; entry != nil {
			entry.Done = true
		} else {
			watched[update.Reference] = &WatchedMail{ID: update.Reference, Done: true}
		}
	}
	var batch []gmail.Mail
	// Mail that has to wait for the next search keeps the horizon behind it.
	reach := now
	for _, ref := range arrived {
		entry := watched[ref.ID]
		if entry == nil {
			entry = &WatchedMail{ID: ref.ID}
			watched[ref.ID] = entry
		}
		entry.Received = ref.Received
		if entry.Done {
			continue
		}
		if len(turns) >= mailWatchTurns {
			u.logger.InfoContext(ctx, "trip.mail_watch.capped", "principal_id", principalID, "trip_id", item.ID)
			entry.Done = true
			continue
		}
		if len(batch) == mailWatchBatch {
			reach = earliest(reach, ref.Received)
			continue
		}
		mail, err := u.access.ReadMail(ctx, principalID, ref)
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, gmail.ErrMessageGone):
			entry.Done = true
		case gmail.AccountWide(err):
			fail("read", err)
			return
		case err != nil:
			fail("read", err)
			if entry.fail() {
				reach = earliest(reach, ref.Received)
			}
		case userKnows(mail):
			entry.Done = true
		default:
			batch = append(batch, mail)
		}
	}
	if len(batch) == 0 {
		u.answered(item.ID, true)
	} else {
		outcome := u.check(ctx, item, now, batch)
		if ctx.Err() != nil {
			return
		}
		u.answered(item.ID, outcome != checkUnavailable)
		for _, mail := range batch {
			entry := watched[mail.ID]
			switch {
			case outcome == checkRead:
				entry.Turn, entry.Done = now, true
			case outcome == checkUnavailable:
				reach = earliest(reach, mail.Received)
			default:
				entry.Turn = now
				if entry.fail() {
					reach = earliest(reach, mail.Received)
				}
			}
		}
	}

	var kept []WatchedMail
	for _, entry := range watched {
		if !entry.Received.Before(reach.Add(-mailWatchOverlap).Truncate(time.Second)) || entry.Turn.After(now.Add(-mailWatchDay)) {
			kept = append(kept, *entry)
		}
	}
	slices.SortFunc(kept, func(a, b WatchedMail) int { return strings.Compare(a.ID, b.ID) })
	if err := u.log.SaveMailWatch(ctx, principalID, item.ID, reach, kept); err != nil {
		fail("save", err)
	}
}

// answered records whether the trip's arrived mail, if any, got its turn, which sets the wait
// before the next search.
func (u *Updates) answered(tripID string, answered bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	last, found := u.searched[tripID]
	if !found {
		return
	}
	last.missed++
	if answered {
		last.missed = 0
	}
	u.searched[tripID] = last
}

// fail counts one failed reading and reports whether the message is tried again.
func (w *WatchedMail) fail() bool {
	w.Failures++
	w.Done = w.Failures >= mailWatchFailures
	return !w.Done
}

// searchArrived lists the messages that arrived after the instant and name one of the trip's
// bookings, oldest first.
func (u *Updates) searchArrived(ctx context.Context, item Trip, after, now time.Time) ([]gmail.MailRef, error) {
	var arrived []gmail.MailRef
	seen := make(map[string]bool)
	for _, query := range watchQueries(watchTerms(item, now), after) {
		refs, err := u.access.SearchMail(ctx, item.PrincipalID, query, mailWatchSearchLimit)
		if err != nil {
			return nil, err
		}
		for _, ref := range refs {
			if !seen[ref.ID] {
				seen[ref.ID] = true
				arrived = append(arrived, ref)
			}
		}
	}
	slices.SortStableFunc(arrived, func(a, b gmail.MailRef) int { return a.Received.Compare(b.Received) })
	return arrived, nil
}

// watchTerms are the phrases that name the trip's bookings in mail: each one's reference, and a
// flight's number as mail writes it.
func watchTerms(item Trip, now time.Time) []string {
	var terms []string
	add := func(term string) {
		if !slices.Contains(terms, term) {
			terms = append(terms, term)
		}
	}
	for _, booking := range item.Bookings {
		if (booking.Kind == KindFlight || booking.Kind == KindTrain) && now.After(booking.StartsAt.Add(mailWatchAfterStart)) {
			continue
		}
		reference, size := watchedReference(booking.Reference)
		if size >= minimumWatchedReference {
			add(reference)
		}
		if number := booking.FlightNumber; number != "" {
			for _, written := range flightNumberForms(number) {
				add(written)
			}
		}
	}
	return terms
}

// watchedReference is the reference as a quoted Gmail phrase can hold it, and how many letters and
// digits it has.
func watchedReference(reference string) (string, int) {
	size := 0
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			size++
			return r
		case strings.ContainsRune("-/._#", r):
			return r
		}
		return ' '
	}, reference)
	return strings.Join(strings.Fields(cleaned), " "), size
}

// flightNumberForms are the ways mail writes a normalised flight number: with and without a space
// after the airline's code, which is three letters or two characters, and with a number of fewer
// than four digits padded with zeros too.
func flightNumberForms(designator string) []string {
	code := 2
	if len(designator) > 3 && !strings.ContainsFunc(designator[:3], unicode.IsDigit) {
		code = 3
	}
	airline, number := designator[:code], designator[code:]
	forms := []string{airline + number, airline + " " + number}
	digits := len(strings.TrimRightFunc(number, unicode.IsLetter))
	if digits < 4 {
		padded := strings.Repeat("0", 4-digits) + number
		forms = append(forms, airline+padded, airline+" "+padded)
	}
	return forms
}

// watchQueries are the Gmail searches for any of the terms after the instant, each inside the
// length a search takes. Marketing often carries a booking's reference, so what Gmail files as
// promotions is left out, and the regular check still sees it.
func watchQueries(terms []string, after time.Time) []string {
	filter := " after:" + strconv.FormatInt(after.Unix(), 10) + " -category:promotions -in:sent"
	var queries, group []string
	size := 0
	flush := func() {
		if len(group) > 0 {
			queries = append(queries, "{"+strings.Join(group, " ")+"}"+filter)
		}
		group, size = nil, 0
	}
	for _, term := range terms {
		phrase := fmt.Sprintf(`"%s"`, term)
		length := len([]rune(phrase)) + 1
		if size+length+len(filter)+2 > maximumWatchQueryRunes {
			flush()
		}
		group = append(group, phrase)
		size += length
	}
	flush()
	return queries
}
