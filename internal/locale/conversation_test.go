package locale

import (
	"context"
	"sync"
	"testing"
)

// A turn's language changes for everything that reads it afterwards, the goroutines the turn
// started included, while a context below that sets its own language keeps it and a context
// outside any turn has nothing to change.
func TestATurnsLanguageChangesMidTurn(t *testing.T) {
	turn := WithTurn(context.Background(), Russian)
	if From(turn) != Russian {
		t.Fatalf("turn starts in %v, want Russian", From(turn))
	}
	pinned := With(turn, Russian)
	below, cancel := context.WithCancel(turn)
	defer cancel()

	switched := make(chan struct{})
	var readers sync.WaitGroup
	seen := make([]Language, 4)
	for index := range seen {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for From(below) == Russian {
				select {
				case <-switched:
					seen[index] = From(below)
					return
				default:
				}
			}
			seen[index] = From(below)
		}()
	}
	if !SetTurn(below, English) {
		t.Fatal("SetTurn found no turn")
	}
	close(switched)
	readers.Wait()
	for index, language := range seen {
		if language != English {
			t.Fatalf("reader %d saw %v after the switch, want English", index, language)
		}
	}
	if From(turn) != English || From(below) != English {
		t.Fatalf("after the switch the turn reads %v and its child %v, want English", From(turn), From(below))
	}
	if From(pinned) != Russian {
		t.Fatalf("a context that set its own language reads %v, want Russian", From(pinned))
	}
	if SetTurn(pinned, Russian); From(turn) != Russian {
		t.Fatalf("SetTurn below a pinned language left the turn in %v, want Russian", From(turn))
	}
	if SetTurn(With(context.Background(), Russian), English) {
		t.Fatal("SetTurn changed a context outside a turn")
	}
	if From(WithTurn(context.Background(), English)) != English {
		t.Fatal("a turn started in English does not read English")
	}
}

func TestTagLanguageReadsThePrimarySubtag(t *testing.T) {
	for _, tc := range []struct {
		tag      string
		language Language
		ok       bool
	}{
		{"en", English, true},
		{"ru", Russian, true},
		{"en-GB", English, true},
		{"RU", Russian, true},
		{"nl", English, false},
		{"uk", English, false},
		{"", English, false},
	} {
		if language, ok := TagLanguage(tc.tag); language != tc.language || ok != tc.ok {
			t.Errorf("TagLanguage(%q) = %v %v, want %v %v", tc.tag, language, ok, tc.language, tc.ok)
		}
	}
}
