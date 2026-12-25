package db

// resolveProfileOrder computes the effective order after a subscription refresh.
// providerOrder is the feed order (with the kept active profile at its feed
// position when it is still in the feed). missingKeptID is the kept active
// profile that the provider removed; it survives but must not act as a provider
// predecessor for new entries. Without a manual reorder the provider order wins
// and missingKeptID is appended at the end. After ReorderProfiles, surviving
// profiles keep their relative order and new profiles are placed at their
// provider position: leading entries at the front, middle entries after their
// provider predecessor, trailing entries at the end.
func resolveProfileOrder(oldOrder []int, custom bool, providerOrder []int, missingKeptID int) []int {
	seenProvider := make(map[int]bool, len(providerOrder))
	uniqueProvider := make([]int, 0, len(providerOrder))
	for _, id := range providerOrder {
		if seenProvider[id] {
			continue
		}
		seenProvider[id] = true
		uniqueProvider = append(uniqueProvider, id)
	}

	if !custom {
		out := append([]int(nil), uniqueProvider...)
		if missingKeptID != 0 && !seenProvider[missingKeptID] {
			out = append(out, missingKeptID)
		}
		return out
	}

	known := make(map[int]bool, len(oldOrder))
	knownOrder := make([]int, 0, len(oldOrder))
	seenOld := make(map[int]bool, len(oldOrder))
	for _, id := range oldOrder {
		if seenOld[id] {
			continue
		}
		seenOld[id] = true
		if seenProvider[id] || id == missingKeptID {
			known[id] = true
			knownOrder = append(knownOrder, id)
		}
	}
	if missingKeptID != 0 && !seenOld[missingKeptID] {
		known[missingKeptID] = true
		knownOrder = append(knownOrder, missingKeptID)
	}

	var front []int
	blocks := make(map[int][]int)
	lastKnown := 0
	for _, id := range uniqueProvider {
		if known[id] {
			lastKnown = id
			continue
		}
		if lastKnown == 0 {
			front = append(front, id)
		} else {
			blocks[lastKnown] = append(blocks[lastKnown], id)
		}
	}
	// Anything after the last provider-known profile belongs at the end, not
	// right after that profile (which may be first in the user's order).
	var tail []int
	if lastKnown != 0 {
		tail = blocks[lastKnown]
		delete(blocks, lastKnown)
	}

	out := make([]int, 0, len(uniqueProvider)+1)
	out = append(out, front...)
	for _, id := range knownOrder {
		out = append(out, id)
		out = append(out, blocks[id]...)
	}
	out = append(out, tail...)
	return out
}
