package nas

import (
	"context"
	"io"
	"sort"
	"strings"
	"time"
)

const (
	// Independent of the caller's result limit, so neither a very deep tree nor a very wide one can
	// hold a turn open.
	searchDepth       = 6
	searchEntryBudget = 2000
)

type Root struct {
	Name          string
	Writable      bool
	Shared        bool
	CreateFolders bool
}

type Entry struct {
	Name      string
	Directory bool
	SizeBytes int64
	Modified  time.Time
}

// Open reports false for a principal with no configured roots.
type Store interface {
	Open(ctx context.Context, principalID string) (Session, bool, error)
}

// Deliberately exposes no rename, move, delete, or truncate, so a file already on the NAS cannot be
// changed through the assistant.
type Session interface {
	Roots() []Root
	List(context.Context, Location) ([]Entry, error)
	// The returned size is the whole file's, not the chunk's.
	Read(ctx context.Context, location Location, offset int64, limit int) ([]byte, int64, error)
	// The caller closes the file. Follows no symlink and opens only a regular file.
	Open(context.Context, Location) (io.ReadCloser, int64, error)
	// The parent must already exist.
	MakeDirectory(context.Context, Location) error
	// Fails with ErrorExists when the name is taken.
	Create(ctx context.Context, location Location, data []byte) error
	Close() error
}

type hit struct {
	Location Location
	Entry    Entry
}

// A folder that cannot be opened is skipped, because a partial answer over what the user can see is
// what they asked for.
func searchTree(ctx context.Context, current Session, root Location, query string, limit int) ([]hit, bool, error) {
	needle := strings.ToLower(strings.TrimSpace(query))
	queue := []Location{root}
	var hits []hit
	visited := 0
	truncated := false

	for depth := 0; depth <= searchDepth && len(queue) > 0; depth++ {
		var next []Location
		for _, location := range queue {
			entries, err := current.List(ctx, location)
			if err != nil {
				switch classify(err).Class {
				case ErrorDenied, ErrorNotFound:
					continue
				default:
					return nil, false, err
				}
			}
			for _, found := range entries {
				visited++
				if visited > searchEntryBudget {
					return sortedHits(hits), true, nil
				}
				child := location.Child(found.Name)
				if strings.Contains(strings.ToLower(found.Name), needle) {
					if len(hits) == limit {
						truncated = true
						continue
					}
					hits = append(hits, hit{Location: child, Entry: found})
				}
				if found.Directory && depth < searchDepth {
					next = append(next, child)
				}
			}
		}
		queue = next
	}
	return sortedHits(hits), truncated, nil
}

func sortedHits(hits []hit) []hit {
	sort.SliceStable(hits, func(first, second int) bool {
		return hits[first].Location.String() < hits[second].Location.String()
	})
	return hits
}
