package personal

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Match is one occurrence of a saved detail in a text, as byte offsets into it.
type Match struct {
	Kind       Kind
	Start, End int
}

type span struct{ start, end int }

// Find returns every occurrence of the saved details in text, ordered by start. Matches of one kind
// never overlap; an address match can overlap a phone or email match written inside it.
func (d Details) Find(text string) []Match {
	var matches []Match
	for _, kind := range []Kind{Email, Phone, Address} {
		for _, s := range d.find(kind, text) {
			matches = append(matches, Match{Kind: kind, Start: s.start, End: s.end})
		}
	}
	slices.SortStableFunc(matches, func(a, b Match) int { return cmp.Compare(a.Start, b.Start) })
	return matches
}

// KindsIn returns the kinds of saved detail text holds, in the order email, phone, address.
func (d Details) KindsIn(text string) []Kind {
	var kinds []Kind
	for _, kind := range []Kind{Email, Phone, Address} {
		if len(d.find(kind, text)) > 0 {
			kinds = append(kinds, kind)
		}
	}
	return kinds
}

// Contains reports whether text holds any saved detail.
func (d Details) Contains(text string) bool {
	for _, kind := range []Kind{Email, Phone, Address} {
		if len(d.find(kind, text)) > 0 {
			return true
		}
	}
	return false
}

func (d Details) find(kind Kind, text string) []span {
	if !d.Has(kind) {
		return nil
	}
	switch kind {
	case Email:
		return findEmail(text, d.Email)
	case Phone:
		return findPhone(text, d.Phone)
	case Address:
		return findAddress(text, d.Address)
	}
	return nil
}

// findEmail finds the saved address in any case, with any of its characters percent-encoded, as in
// a mailto: link or a URL query.
func findEmail(text, email string) []span {
	var spans []span
	for i := 0; i < len(text); i++ {
		if text[i] != '%' && lowerByte(text[i]) != email[0] {
			continue
		}
		end, ok := matchEncoded(text, i, email)
		if !ok || !emailStarts(text, i) || !emailEnds(text, end) {
			continue
		}
		spans = append(spans, span{i, end})
		i = end - 1
	}
	return spans
}

func matchEncoded(text string, at int, want string) (int, bool) {
	p := at
	for k := 0; k < len(want); k++ {
		if p >= len(text) {
			return 0, false
		}
		if c, width := charAt(text, p); width == 3 && lowerByte(c) == want[k] {
			p += 3
			continue
		}
		if lowerByte(text[p]) != want[k] {
			return 0, false
		}
		p++
	}
	return p, true
}

// charAt returns the byte at p, decoding a %XX escape, and how many bytes of text it takes.
func charAt(text string, p int) (byte, int) {
	if text[p] == '%' && p+2 < len(text) && isHex(text[p+1]) && isHex(text[p+2]) {
		return unhex(text[p+1])<<4 | unhex(text[p+2]), 3
	}
	return text[p], 1
}

func emailStarts(text string, at int) bool {
	if at == 0 {
		return true
	}
	if at >= 3 && text[at-3] == '%' && isHex(text[at-2]) && isHex(text[at-1]) {
		return !isLocalPartByte(unhex(text[at-2])<<4 | unhex(text[at-1]))
	}
	before, _ := utf8.DecodeLastRuneInString(text[:at])
	return !isAlnum(before) && (before >= utf8.RuneSelf || !isLocalPartByte(byte(before)))
}

func emailEnds(text string, end int) bool {
	if end == len(text) {
		return true
	}
	c, width := charAt(text, end)
	if c >= utf8.RuneSelf {
		after, _ := utf8.DecodeRuneInString(text[end:])
		return !isAlnum(after)
	}
	switch {
	case isAlnumByte(c) || c == '-' || c == '_':
		return false
	case c == '.':
		if end+width == len(text) {
			return true
		}
		next, _ := charAt(text, end+width)
		return !isAlnumByte(next)
	}
	return true
}

func isLocalPartByte(c byte) bool {
	return isAlnumByte(c) || strings.IndexByte("._+-%", c) >= 0
}

// digitGroup is a run of digits. wide marks a group that phoneRuns joined to the one before it
// across a wide gap: a tab, a line break, several spaces or a lone comma.
type digitGroup struct {
	start, end int
	wide       bool
}

type phoneCandidate struct {
	start, end    int
	digits        string
	international bool
}

// findPhone finds the saved number written as any run of digit groups: with the country code after
// + or 00, as bare digits, or as the national number with or without its trunk 0. The groups can
// be joined by spaces, tabs, one line break, dots, dashes, one slash, a lone comma and brackets, as
// phoneGap allows, and a (0) after the country code is ignored. Each start group takes the longest
// run of groups that matches; a candidate holds at most three digits more than the saved number,
// for a 00 and a (0). In a part of a run that starts with a country code, a later number must start
// with a trunk 0, so the rest of +32 6 12345678 is not taken for a national number. A wide gap
// starts a new part, since it can end one number and start the next.
func findPhone(text, saved string) []span {
	digits := saved[1:]
	var spans []span
	for _, run := range phoneRuns(text, digitGroups(text)) {
		part, international, seen := 0, false, 0
		for i := 0; i < len(run); {
			// A part runs from its first group up to the next wide gap. i only grows, so seen keeps each
			// group to one look.
			for k := seen; k <= i; k++ {
				if k == 0 || run[k].wide {
					part, international = k, false
					if first, ok := readPhone(text, run[k:k+1]); ok {
						international = first.international
					}
				}
			}
			seen = i + 1
			if international && i > part && (i == part+1 || i == part+2 && trunkZero(text, run[part+1]) || text[run[i].start] != '0') {
				i++
				continue
			}
			best, count := -1, 0
			var found phoneCandidate
			for j := i; j < len(run); j++ {
				if count += run[j].end - run[j].start; count > len(digits)+3 {
					break
				}
				if candidate, ok := readPhone(text, run[i:j+1]); ok && phoneMatches(digits, candidate) {
					best, found = j, candidate
				}
			}
			if best < 0 {
				i++
				continue
			}
			spans = append(spans, span{found.start, found.end})
			i = best + 1
		}
	}
	return spans
}

// phoneMatches compares a candidate with the saved digits, and, written without a country code,
// with the saved national significant number, with or without a trunk 0.
func phoneMatches(saved string, candidate phoneCandidate) bool {
	if candidate.digits == saved {
		return true
	}
	if candidate.international {
		return false
	}
	national := saved[countryCodeLength(saved):]
	return len(national) >= 7 && (candidate.digits == national || candidate.digits == "0"+national)
}

// twoDigitCountryCodes holds the ITU calling codes of two digits. Calling codes are prefix-free: 1
// and 7 are the only one-digit codes, and every code not listed here is three digits.
var twoDigitCountryCodes = map[string]bool{
	"20": true, "27": true, "30": true, "31": true, "32": true, "33": true, "34": true, "36": true,
	"39": true, "40": true, "41": true, "43": true, "44": true, "45": true, "46": true, "47": true,
	"48": true, "49": true, "51": true, "52": true, "53": true, "54": true, "55": true, "56": true,
	"57": true, "58": true, "60": true, "61": true, "62": true, "63": true, "64": true, "65": true,
	"66": true, "81": true, "82": true, "84": true, "86": true, "90": true, "91": true, "92": true,
	"93": true, "94": true, "95": true, "98": true,
}

func countryCodeLength(digits string) int {
	switch {
	case digits[0] == '1' || digits[0] == '7':
		return 1
	case twoDigitCountryCodes[digits[:2]]:
		return 2
	}
	return 3
}

func digitGroups(text string) []digitGroup {
	var groups []digitGroup
	for i := 0; i < len(text); {
		if !isDigit(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && isDigit(text[i]) {
			i++
		}
		groups = append(groups, digitGroup{start: start, end: i})
	}
	return groups
}

// phoneRuns splits digit groups into runs of groups that a phone number could join.
func phoneRuns(text string, groups []digitGroup) [][]digitGroup {
	var runs [][]digitGroup
	for i := 0; i < len(groups); {
		j := i + 1
		for j < len(groups) {
			joins, wide := phoneGap(text[groups[j-1].end:groups[j].start])
			if !joins {
				break
			}
			groups[j].wide = wide
			j++
		}
		runs = append(runs, groups[i:j])
		i = j
	}
	return runs
}

// phoneGap reports whether the text between two digit groups can sit inside a phone number: at most
// one bracket of each side and one separator mark, with a space allowed on either side of a mark
// that is not a space itself, as in 030 - 12345678. A run of spaces and tabs with at most one line
// break counts as one space. A lone comma joins groups too, as in 06,12345678, but a comma with a
// space beside it separates the items of a list. wide reports a gap that joins only by these
// widened rules, which can also sit between two numbers on separate lines or in a list.
func phoneGap(gap string) (joins, wide bool) {
	if gap == "," {
		return true, true
	}
	var marks []rune
	opened, closed, breaks := 0, 0, 0
	for _, r := range gap {
		switch {
		case r == '(':
			opened++
		case r == ')':
			closed++
		case isPhoneSpace(r) || r == '\t' || r == '\r' || r == '\n':
			if r == '\n' {
				breaks++
			}
			if r == '\t' || r == '\r' || r == '\n' {
				wide = true
			}
			if len(marks) > 0 && marks[len(marks)-1] == ' ' {
				wide = true
				continue
			}
			if len(marks) == 3 {
				return false, false
			}
			marks = append(marks, ' ')
		case isPhoneSeparator(r):
			if len(marks) == 3 {
				return false, false
			}
			marks = append(marks, r)
		default:
			return false, false
		}
	}
	if breaks > 1 || opened > 1 || closed > 1 {
		return false, false
	}
	switch len(marks) {
	case 2:
		return isPhoneSpace(marks[0]) != isPhoneSpace(marks[1]), wide
	case 3:
		return isPhoneSpace(marks[0]) && !isPhoneSpace(marks[1]) && isPhoneSpace(marks[2]), wide
	}
	return true, wide
}

func isPhoneSeparator(r rune) bool {
	return isPhoneSpace(r) || r == '.' || r == '-' || r == '\u2013' || r == '\u2014' || r == '/'
}

func isPhoneSpace(r rune) bool { return r == ' ' || r == '\u00a0' || r == '\u202f' }

// readPhone reads the number the groups of a run spell, with a + (also %2B) or an opening bracket
// before the first group. It refuses a number written straight after or before a letter or digit.
func readPhone(text string, run []digitGroup) (phoneCandidate, bool) {
	first, last := run[0], run[len(run)-1]
	start, opened, international := first.start, false, false
	if start > 0 && text[start-1] == '(' {
		start, opened = start-1, true
	}
	switch {
	case start > 0 && text[start-1] == '+':
		start, international = start-1, true
	case start >= 3 && strings.EqualFold(text[start-3:start], "%2B"):
		start, international = start-3, true
	}
	if international && !opened && start > 0 && text[start-1] == '(' {
		start, opened = start-1, true
	}
	if before, _ := utf8.DecodeLastRuneInString(text[:start]); start > 0 && isAlnum(before) {
		return phoneCandidate{}, false
	}
	end := last.end
	if after, _ := utf8.DecodeRuneInString(text[end:]); end < len(text) && unicode.IsLetter(after) {
		return phoneCandidate{}, false
	}
	if opened && end < len(text) && text[end] == ')' && !strings.Contains(text[start:end], ")") {
		end++
	}

	doubleZero := !international && strings.HasPrefix(text[first.start:first.end], "00")
	international = international || doubleZero
	var digits strings.Builder
	for k, group := range run {
		if k == 1 && international && len(run) > 2 && trunkZero(text, group) {
			continue
		}
		digits.WriteString(text[group.start:group.end])
	}
	number := digits.String()
	if doubleZero {
		number = number[2:]
	}
	return phoneCandidate{start: start, end: end, digits: number, international: international}, true
}

func trunkZero(text string, group digitGroup) bool {
	return text[group.start:group.end] == "0" && group.start > 0 && text[group.start-1] == '(' &&
		group.end < len(text) && text[group.end] == ')'
}

const (
	postcodeRunesBefore = 60
	postcodeRunesAfter  = 20
)

// findAddress finds the saved address by its postcode with the house number near it, or by its
// street followed by the house number. Line breaks and the quote marks of a quoted mail count as
// one space, so an address split over quoted lines still matches.
func findAddress(text string, address PostalAddress) []span {
	if !strings.Contains(text, address.Postcode[:4]) && !containsFold(text, streetPrefix(address.Street)) {
		return nil
	}
	flat, starts, ends := flatten(text)
	var found []span
	for _, postcode := range findPostcode(flat, address.Postcode) {
		if number, ok := numberNear(flat, address.HouseNumber, postcode); ok {
			found = append(found, span{min(number.start, postcode.start), max(number.end, postcode.end)})
		}
	}
	if pattern := streetAndNumber(address); pattern != nil {
		for _, match := range pattern.FindAllStringSubmatchIndex(flat, -1) {
			found = append(found, span{match[2], match[3]})
		}
	}
	slices.SortFunc(found, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	var spans []span
	for _, s := range found {
		if n := len(spans); n > 0 && s.start < spans[n-1].end {
			spans[n-1].end = max(spans[n-1].end, s.end)
			continue
		}
		spans = append(spans, s)
	}
	for i, s := range spans {
		spans[i] = span{starts[s.start], ends[s.end-1]}
	}
	return spans
}

// flatten returns text with each run of white space collapsed to one space, dropping the > quote
// marks at the start of a line with it. starts and ends give, for each byte of the result, where
// the text it came from starts and ends in the original.
func flatten(text string) (string, []int, []int) {
	var flat strings.Builder
	flat.Grow(len(text))
	starts, ends := make([]int, 0, len(text)), make([]int, 0, len(text))
	lineStart := true
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		if unicode.IsSpace(r) || r == '>' && lineStart {
			j := i
			for j < len(text) {
				r, size := utf8.DecodeRuneInString(text[j:])
				if r == '\n' {
					lineStart = true
				}
				if !unicode.IsSpace(r) && (r != '>' || !lineStart) {
					break
				}
				j += size
			}
			flat.WriteByte(' ')
			starts, ends = append(starts, i), append(ends, j)
			i, lineStart = j, false
			continue
		}
		flat.WriteString(text[i : i+size])
		for range size {
			starts, ends = append(starts, i), append(ends, i+size)
		}
		i, lineStart = i+size, false
	}
	return flat.String(), starts, ends
}

// findPostcode finds the postcode in any case, with or without the space.
func findPostcode(flat, postcode string) []span {
	digits, letters := postcode[:4], postcode[4:]
	var spans []span
	for offset := 0; ; {
		at := strings.Index(flat[offset:], digits)
		if at < 0 {
			return spans
		}
		start := offset + at
		offset = start + 1
		end := start + len(digits)
		if end < len(flat) && flat[end] == ' ' {
			end++
		}
		if end+len(letters) > len(flat) || !strings.EqualFold(flat[end:end+len(letters)], letters) {
			continue
		}
		end += len(letters)
		if !standsAlone(flat, start, end) {
			continue
		}
		spans = append(spans, span{start, end})
	}
}

// numberNear finds the house number standing alone within the runes before or after the postcode,
// taking the one nearest to it.
func numberNear(flat, number string, postcode span) (span, bool) {
	low := postcode.start
	for range postcodeRunesBefore {
		if low == 0 {
			break
		}
		_, size := utf8.DecodeLastRuneInString(flat[:low])
		low -= size
	}
	high := postcode.end
	for range postcodeRunesAfter {
		if high == len(flat) {
			break
		}
		_, size := utf8.DecodeRuneInString(flat[high:])
		high += size
	}
	if before := houseNumbers(flat, number, low, postcode.start); len(before) > 0 {
		return before[len(before)-1], true
	}
	if after := houseNumbers(flat, number, postcode.end, high); len(after) > 0 {
		return after[0], true
	}
	return span{}, false
}

// houseNumbers finds the number within flat[low:high], not joined to a letter or digit before it
// or a digit after it, so 12 is found in 12B but not in 112 or A12, and not part of a time, price
// or decimal such as 12:30, 12.50 or 3,12.
func houseNumbers(flat, number string, low, high int) []span {
	var spans []span
	for offset := low; offset < high; {
		at := strings.Index(flat[offset:high], number)
		if at < 0 {
			break
		}
		start := offset + at
		end := start + len(number)
		offset = start + 1
		if before, _ := utf8.DecodeLastRuneInString(flat[:start]); start > 0 && isAlnum(before) {
			continue
		}
		if end < len(flat) && isDigit(flat[end]) || joinedNumber(flat, start, end) {
			continue
		}
		spans = append(spans, span{start, end})
	}
	return spans
}

func joinedNumber(flat string, start, end int) bool {
	const joiners = ":.,"
	return end+1 < len(flat) && strings.IndexByte(joiners, flat[end]) >= 0 && isDigit(flat[end+1]) ||
		start >= 2 && strings.IndexByte(joiners, flat[start-1]) >= 0 && isDigit(flat[start-2])
}

var wordPattern = regexp.MustCompile(`[\p{L}\p{N}]+`)

// streetPatterns caches each saved address's pattern by street and house number, so a search does
// not compile it again. It grows by one entry per address a user saves.
var streetPatterns sync.Map

// streetAndNumber matches the street followed by the house number, ignoring case and punctuation:
// a punctuation mark may stand between any two letters of a word, and up to three characters
// between words. Its first group spans the street and the number.
func streetAndNumber(address PostalAddress) *regexp.Regexp {
	key := address.Street + "\x00" + address.HouseNumber
	if cached, ok := streetPatterns.Load(key); ok {
		return cached.(*regexp.Regexp)
	}
	words := wordPattern.FindAllString(address.Street, -1)
	if len(words) == 0 || address.HouseNumber == "" {
		return nil
	}
	for i, word := range words {
		letters := make([]string, 0, len(word))
		for _, r := range word {
			letters = append(letters, regexp.QuoteMeta(string(r)))
		}
		words[i] = strings.Join(letters, `[^\p{L}\p{N}]?`)
	}
	pattern := regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(` + strings.Join(words, `[^\p{L}\p{N}]{0,3}`) +
		`[^\p{L}\p{N}]{0,5}` + regexp.QuoteMeta(address.HouseNumber) + `)(?:[^\p{N}]|$)`)
	cached, _ := streetPatterns.LoadOrStore(key, pattern)
	return cached.(*regexp.Regexp)
}

// streetPrefix returns the street's first three characters, which any text the street pattern
// matches holds in some case, or "" when they are not all ASCII letters.
func streetPrefix(street string) string {
	prefix := street[:min(3, len(street))]
	if strings.ContainsFunc(prefix, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') }) {
		return ""
	}
	return prefix
}

// containsFold reports whether text holds the ASCII prefix in any case. An empty prefix is always
// held.
func containsFold(text, prefix string) bool {
	if prefix == "" {
		return true
	}
	for i := 0; i+len(prefix) <= len(text); i++ {
		if lowerByte(text[i]) != lowerByte(prefix[0]) {
			continue
		}
		k := 1
		for k < len(prefix) && lowerByte(text[i+k]) == lowerByte(prefix[k]) {
			k++
		}
		if k == len(prefix) {
			return true
		}
	}
	return false
}

func standsAlone(text string, start, end int) bool {
	if before, _ := utf8.DecodeLastRuneInString(text[:start]); start > 0 && isAlnum(before) {
		return false
	}
	after, _ := utf8.DecodeRuneInString(text[end:])
	return end == len(text) || !isAlnum(after)
}

func isAlnum(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

func isAlnumByte(c byte) bool { return c < utf8.RuneSelf && isAlnum(rune(c)) }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHex(c byte) bool { return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

func unhex(c byte) byte {
	switch {
	case isDigit(c):
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}
