package catalog

import (
	"path/filepath"
	"regexp"
	"strings"
)

// Takeout uses parenthesized numbers and Combine imports adds _1, _2, etc.
// Preserve zero-padded camera sequence numbers such as IMG_0001.
var copySuffix = regexp.MustCompile(`( *\([0-9]+\)|_[1-9][0-9]{0,2})+$`)

// duplicateGroups receives sorted, filtered cards. Keep the first occurrence
// of each group in sort order and its other members immediately after it.
func duplicateGroups(items []Item) []Item {
	groups := make(map[string][]int)
	var order []string
	for i, item := range items {
		name := strings.ToLower(item.Name)
		ext := filepath.Ext(name)
		stem := strings.TrimSuffix(name, ext)
		if stem == "" {
			continue
		}
		key := copySuffix.ReplaceAllString(stem, "") + ext
		if _, ok := groups[key]; !ok {
			order = append(order, key)
		}
		groups[key] = append(groups[key], i)
	}
	result := []Item{}
	for _, key := range order {
		group := groups[key]
		if len(group) > 1 {
			for _, i := range group {
				result = append(result, items[i])
			}
		}
	}
	return result
}
