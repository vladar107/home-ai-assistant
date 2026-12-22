package nas

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

const defaultFolderDepth = 3

type folderTree struct {
	Folders    []Location
	Incomplete bool
}

// The storage system names its recycle and metadata folders with @ and #.
func systemFolderName(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "@") || strings.HasPrefix(name, "#")
}

// A wrong starting path is reported, but a deeper folder that cannot be opened is skipped, as in a
// search.
func listFolders(ctx context.Context, current Session, root Location, depth int) (folderTree, error) {
	var tree folderTree
	queue := []Location{root}
	visited := 0

	for level := 1; level <= depth+1 && len(queue) > 0; level++ {
		var next []Location
		for _, location := range queue {
			entries, err := current.List(ctx, location)
			if err != nil {
				if location != root {
					switch classify(err).Class {
					case ErrorDenied, ErrorNotFound:
						continue
					}
				}
				return folderTree{}, err
			}
			for _, found := range entries {
				visited++
				if visited > searchEntryBudget {
					tree.Incomplete = true
					return tree, nil
				}
				if !found.Directory || systemFolderName(found.Name) {
					continue
				}
				if level > depth {
					tree.Incomplete = true
					return tree, nil
				}
				child := location.Child(found.Name)
				tree.Folders = append(tree.Folders, child)
				next = append(next, child)
			}
		}
		queue = next
	}
	return tree, nil
}

// Cut in walk order before sorting, so the byte budget drops the deepest folders rather than the
// last ones alphabetically.
func renderFolders(root Location, depth int, tree folderTree) string {
	levels := "levels"
	if depth == 1 {
		levels = "level"
	}
	header := fmt.Sprintf("Folders under %s, %d %s: %d\n", root, depth, levels, len(tree.Folders))
	const moreFolders = "(more folders not shown; list a subfolder, or raise depth if it is below the maximum)\n"
	size := len(header) + len(moreFolders)
	var lines []string
	for _, folder := range tree.Folders {
		line := "- " + folder.String() + "\n"
		if size+len(line) > maximumListingBytes {
			tree.Incomplete = true
			break
		}
		size += len(line)
		lines = append(lines, line)
	}
	sort.Strings(lines)

	var builder strings.Builder
	builder.WriteString(header)
	if len(tree.Folders) == 0 {
		builder.WriteString("(none)\n")
	}
	for _, line := range lines {
		builder.WriteString(line)
	}
	if tree.Incomplete {
		builder.WriteString(moreFolders)
	}
	return strings.TrimRight(builder.String(), "\n")
}
