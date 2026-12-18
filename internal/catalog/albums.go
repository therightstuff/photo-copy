package catalog

import (
	"cmp"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var filenameNumber = regexp.MustCompile(`\(([0-9]+)\)$`)

func albumName(folder string) string {
	folder = strings.TrimSpace(folder)
	if base := strings.TrimSpace(albumSuffix.ReplaceAllString(folder, "")); base != "" {
		return base
	}
	return folder
}

type albumPosition struct {
	name   string
	number uint64
}

func compareAlbum(a, b albumPosition) int {
	if c := strings.Compare(a.name, b.name); c != 0 {
		return c
	}
	return cmp.Compare(a.number, b.number)
}

// One card can represent several album paths. Use the first matching album
// in sort order, keeping its filename and source together.
func galleryAlbum(item Item, source, filter string, choices map[string]string) albumPosition {
	var best albumPosition
	hasFolder := false
	consider := func(relative string) {
		dir, file := path.Split(relative)
		if dir == "" {
			return
		}
		hasFolder = true
		label := albumName(path.Base(dir))
		name := strings.ToLower(label)
		if _, ok := choices[name]; !ok {
			choices[name] = label
		}
		if filter != "" && name != filter {
			return
		}
		position := albumPosition{name: name}
		stem := strings.TrimSuffix(file, path.Ext(file))
		if match := filenameNumber.FindStringSubmatch(stem); match != nil {
			if n, err := strconv.ParseUint(match[1], 10, 64); err == nil {
				position.number = n
			}
		}
		if best.name == "" || compareAlbum(position, best) < 0 {
			best = position
		}
	}
	for _, p := range item.Paths {
		if source != "" && !strings.HasPrefix(filepath.ToSlash(p), "sources/"+source+"/") {
			continue
		}
		consider(sourceRelativePath(p))
	}
	// Cloud records may have only the original album/filename title.
	if !hasFolder && source == "" {
		consider(filepath.ToSlash(item.Title))
	}
	return best
}

// duplicateAlbums receives contiguous hash groups. An album is selectable
// only if at least two distinct cards in a group belong to it.
func duplicateAlbums(items []Item, hashes map[string]string, source, filter string, choices map[string]string) []Item {
	result := items[:0]
	seen := make(map[string]bool)
	names := make(map[string]string)
	for len(items) > 0 {
		key := hashes[items[0].ID]
		start := len(result)
		clear(seen)
		for len(items) > 0 && hashes[items[0].ID] == key {
			item := items[0]
			items = items[1:]
			clear(names)
			position := galleryAlbum(item, source, filter, names)
			for name, label := range names {
				if seen[name] {
					choices[name] = label
				}
				seen[name] = true
			}
			if filter == "" || position.name != "" {
				result = append(result, item)
			}
		}
		if len(result)-start == 1 {
			result = result[:start]
		}
	}
	return result
}
