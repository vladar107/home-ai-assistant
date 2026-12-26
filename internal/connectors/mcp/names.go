package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vladar107/home-ai-assistant/internal/clip"
	"github.com/vladar107/home-ai-assistant/internal/config"
	"github.com/vladar107/home-ai-assistant/internal/locale"
)

const (
	maximumItemNames  = 1000
	itemNameLifetime  = 24 * time.Hour
	itemNameRunes     = 80
	maximumItemIDSize = 256
	// Shorter IDs, such as row numbers, repeat between the kinds of items of one server, so a name
	// found by one could belong to another item.
	minimumItemIDSize = 8
)

var userNameUnknown = locale.T("name unknown", "название неизвестно")

type itemName struct {
	name string
	seen time.Time
}

// Keeps what a server called its items, so a card can name what an opaque ID stands for.
type itemNames struct {
	mu    sync.Mutex
	items map[string]itemName
	// Tools and IDs the model was already asked to read first.
	asked map[string]bool
}

func (n *itemNames) remember(texts []string, now time.Time) {
	found := make(map[string]string)
	for _, text := range texts {
		var value any
		if json.Unmarshal([]byte(text), &value) == nil {
			collectNames(value, found)
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	for id, name := range found {
		n.items[id] = itemName{name: name, seen: now}
	}
	if len(n.items) <= maximumItemNames {
		return
	}
	ids := make([]string, 0, len(n.items))
	for id := range n.items {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int { return n.items[b].seen.Compare(n.items[a].seen) })
	for _, id := range ids[maximumItemNames:] {
		delete(n.items, id)
	}
}

func (n *itemNames) lookup(id string, now time.Time) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	item, found := n.items[id]
	if !found || now.Sub(item.seen) >= itemNameLifetime {
		return "", false
	}
	return item.name, true
}

// Goes level by level, so the outermost object names its item: what is nested may be older or come
// from elsewhere.
func collectNames(value any, found map[string]string) {
	for level := []any{value}; len(level) > 0; {
		var next []any
		for _, value := range level {
			switch value := value.(type) {
			case []any:
				next = append(next, value...)
			case map[string]any:
				collectName(value, found)
				for _, element := range value {
					next = append(next, element)
				}
			}
		}
		level = next
	}
}

func collectName(object map[string]any, found map[string]string) {
	id, _ := object["id"].(string)
	if _, named := found[id]; named || len(id) < minimumItemIDSize || len(id) > maximumItemIDSize {
		return
	}
	for _, field := range []string{"title", "name", "content"} {
		text, _ := object[field].(string)
		if name := cardName(text); name != "" {
			found[id] = name
			return
		}
	}
}

// One line without double quotes, which the card puts around it.
func cardName(text string) string {
	line := strings.Join(strings.Fields(printable(lineBreaks.Replace(text), true)), " ")
	return strings.ReplaceAll(clip.Runes(line, itemNameRunes), `"`, "'")
}

func (s *Service) namesFor(principalID, server string) *itemNames {
	key := sessionKey{server: server, principal: principalID}
	s.mu.Lock()
	defer s.mu.Unlock()
	names := s.names[key]
	if names == nil {
		names = &itemNames{items: make(map[string]itemName), asked: make(map[string]bool)}
		s.names[key] = names
	}
	return names
}

// Collects what one call's arguments say about the items they name.
type itemNotes struct {
	names   *itemNames
	now     time.Time
	unknown string
	found   []string
	missing []string
}

func (p *provider) itemNotes(ctx context.Context, principalID string) *itemNotes {
	return &itemNotes{names: p.service.namesFor(principalID, p.server.Name), now: p.service.now(), unknown: userNameUnknown.Format(ctx)}
}

// Returns what follows an argument's value on the card, or nothing for a value that names no item.
func (n *itemNotes) note(key string, value json.RawMessage) string {
	var ids []string
	var single string
	var number json.Number
	var numbers []json.Number
	switch {
	case json.Unmarshal(value, &single) == nil:
		ids = []string{single}
	case json.Unmarshal(value, &number) == nil:
		// Only text IDs are remembered, so reading the item would not name a number.
		if !namesItem(key) {
			return ""
		}
		return " \u2014 " + n.unknown
	case json.Unmarshal(value, &ids) == nil:
	case json.Unmarshal(value, &numbers) == nil && len(numbers) > 0 && namesItem(key):
		return " \u2014 " + n.unknown
	default:
		return ""
	}
	var notes, found, missing []string
	for _, id := range ids {
		if id == "" {
			continue
		}
		if name, known := n.names.lookup(id, n.now); known {
			quoted := `"` + name + `"`
			notes, found = append(notes, quoted), append(found, quoted)
			continue
		}
		notes = append(notes, n.unknown)
		if len(id) >= minimumItemIDSize && len(id) <= maximumItemIDSize {
			missing = append(missing, id)
		}
	}
	if len(notes) == 0 || (len(found) == 0 && !namesItem(key)) {
		return ""
	}
	n.found, n.missing = append(n.found, found...), append(n.missing, missing...)
	return " \u2014 " + strings.Join(notes, ", ")
}

// Whether the model should read the items first. It is asked once for each tool and item, since a
// server may never tell some items' names.
func (n *itemNotes) askToRead(tool string) bool {
	n.names.mu.Lock()
	defer n.names.mu.Unlock()
	ask := false
	for _, id := range n.missing {
		key := tool + " " + id
		if !n.names.asked[key] {
			if len(n.names.asked) >= maximumItemNames {
				clear(n.names.asked)
			}
			n.names.asked[key] = true
			ask = true
		}
	}
	return ask
}

func namesItem(key string) bool {
	lowered := strings.ToLower(key)
	if lowered == "id" || lowered == "ids" {
		return true
	}
	return slices.ContainsFunc([]string{"Id", "ID", "Ids", "IDs", "_id", "_ids", "-id", "-ids"}, func(suffix string) bool {
		return strings.HasSuffix(key, suffix)
	})
}

func deletes(remote string, annotated bool) bool {
	return annotated || config.MCPToolDeletes(remote)
}
